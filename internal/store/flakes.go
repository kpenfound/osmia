package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// Flakes returns the project's flaky runs starting at or after since, oldest first.
func (r *Reader) Flakes(project string, since time.Time) ([]Flake, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT at, workstream, unit, selection, output FROM flakes WHERE project = ? AND at >= ? ORDER BY at, rowid`, project, stamp(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Flake
	for rows.Next() {
		var run Flake
		var at int64
		var name string
		if err := rows.Scan(&at, &run.Workstream, &run.Unit, &run.Selection, &name); err != nil {
			return nil, err
		}
		run.At = unstamp(at)
		if name != "" {
			body, err := os.ReadFile(filepath.Join(blobDir(r.dir, project), name))
			if err != nil {
				return nil, err
			}
			run.Output = string(body)
		}
		out = append(out, run)
	}
	return out, rows.Err()
}
