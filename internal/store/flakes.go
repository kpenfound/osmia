package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Flake is a project's record of a check run that passed its rerun. At is
// the start of the run. Output holds failure evidence or, for older records,
// logs from both attempts.
type Flake struct {
	At         time.Time `json:"at"`
	Workstream string    `json:"workstream"`
	Unit       string    `json:"unit"`
	Selection  string    `json:"selection"`
	Output     string    `json:"output"`
}

// RecordFlake keeps a run and its output blob under the project so deleting
// the workstream leaves both available.
func (t *Tx) RecordFlake(ws Subject, unit, selection, output string, started time.Time) error {
	var name string
	if output != "" {
		scope, hash, ok := strings.Cut(output, "/")
		if !ok || scope != ws.ID || hash == "" || strings.ContainsAny(hash, `/\.`) {
			return fmt.Errorf("invalid check output reference %q", output)
		}
		dir := blobDir(t.dir, ws.Project)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if err := os.Link(filepath.Join(blobDir(t.dir, scope), hash), filepath.Join(dir, hash)); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		name = hash
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO flakes (project, at, workstream, unit, selection, output) VALUES (?, ?, ?, ?, ?, ?)`, ws.Project, stamp(started), ws.Name, unit, selection, name)
	t.touch(ws.Project)
	return err
}

// FlakePage holds the oldest matching runs and a cursor when more follow.
type FlakePage struct {
	Flakes []Flake `json:"flakes" openapi:"nonnull"`
	Next   string  `json:"next,omitempty"`
}

// FlakeCursor identifies the last run returned, including its position among ties.
type FlakeCursor struct {
	at, row int64
}

// ParseFlakeCursor decodes a FlakePage's next cursor.
func ParseFlakeCursor(value string) (FlakeCursor, error) {
	start, id, _ := strings.Cut(value, ".")
	at, err := strconv.ParseInt(start, 10, 64)
	row, rowErr := strconv.ParseInt(id, 10, 64)
	if err != nil || rowErr != nil || row < 1 {
		return FlakeCursor{}, errors.New("invalid flake cursor")
	}
	return FlakeCursor{at, row}, nil
}

func flakeCutoff(t time.Time) (nanos int64, beyond bool) {
	if t.Before(time.Unix(0, math.MinInt64)) {
		return math.MinInt64, false
	}
	if t.After(time.Unix(0, math.MaxInt64)) {
		return math.MaxInt64, true
	}
	return t.UnixNano(), false
}

// Flakes returns the project's flaky runs starting at or after since, oldest first.
func (r *Reader) Flakes(project string, since time.Time) ([]Flake, error) {
	page, err := r.FlakePage(project, since, FlakeCursor{}, 0)
	return page.Flakes, err
}

// FlakePage reads runs starting at or after since, strictly after the cursor.
// The zero cursor starts at the beginning. A zero limit reads all matches.
func (r *Reader) FlakePage(project string, since time.Time, after FlakeCursor, limit int) (FlakePage, error) {
	if r.flakeCleanup == nil {
		return r.flakePage(project, since, after, limit)
	}
	for {
		generation := r.flakeCleanup.Load()
		page, err := r.flakePage(project, since, after, limit)
		if !errors.Is(err, os.ErrNotExist) || r.flakeCleanup.Load() == generation {
			return page, err
		}
	}
}

func (r *Reader) flakePage(project string, since time.Time, after FlakeCursor, limit int) (FlakePage, error) {
	page := FlakePage{Flakes: []Flake{}}
	start, beyond := flakeCutoff(since)
	if beyond {
		return page, nil
	}
	if after.row == 0 || after.at < start {
		after = FlakeCursor{at: start}
	}
	count := -1
	if limit > 0 {
		count = limit + 1
	}
	rows, err := r.q.QueryContext(r.ctx, `SELECT at, rowid, workstream, unit, selection, output
		FROM flakes WHERE project = ? AND (at, rowid) > (?, ?) ORDER BY at, rowid LIMIT ?`, project, after.at, after.row, count)
	if err != nil {
		return FlakePage{}, err
	}
	defer rows.Close()
	var at, row int64
	for rows.Next() {
		if limit > 0 && len(page.Flakes) == limit {
			page.Next = fmt.Sprintf("%d.%d", at, row)
			break
		}
		var run Flake
		var name string
		if err := rows.Scan(&at, &row, &run.Workstream, &run.Unit, &run.Selection, &name); err != nil {
			return FlakePage{}, err
		}
		run.At = time.Unix(0, at).UTC()
		if name != "" {
			body, err := os.ReadFile(filepath.Join(blobDir(r.dir, project), name))
			if err != nil {
				return FlakePage{}, err
			}
			run.Output = string(body)
		}
		page.Flakes = append(page.Flakes, run)
	}
	return page, rows.Err()
}

// DeleteFlakes removes runs starting strictly before the cutoff and queues
// their unreferenced outputs for cleanup after commit.
func (t *Tx) DeleteFlakes(project string, before time.Time) (int64, error) {
	end, beyond := flakeCutoff(before)
	query := "DELETE FROM flakes WHERE project = ? AND at < ?"
	if beyond {
		query = "DELETE FROM flakes WHERE project = ? AND at <= ?"
	}
	result, err := t.tx.ExecContext(t.ctx, query, project, end)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

const flakeBatchSize = 100

// CleanFlakeOutputs removes retired project links in batches. An empty
// project resumes interrupted cleanup for every project at startup.
func (s *Store) CleanFlakeOutputs(ctx context.Context, project string) error {
	for {
		n, err := s.cleanFlakeBatch(ctx, project)
		if err != nil || n < flakeBatchSize {
			return err
		}
	}
}

func (s *Store) cleanFlakeBatch(ctx context.Context, project string) (int, error) {
	conn, err := s.write.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `DELETE FROM flake_cleanup WHERE rowid IN
		(SELECT rowid FROM flake_cleanup WHERE ?1 = '' OR project = ?1 LIMIT ?2)
		RETURNING project, output`, project, flakeBatchSize)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int
	for rows.Next() {
		var scope, name string
		if err := rows.Scan(&scope, &name); err != nil {
			return 0, err
		}
		if n == 0 {
			s.flakeCleanup.Add(1)
		}
		if err := os.Remove(filepath.Join(blobDir(s.dir, scope), name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
