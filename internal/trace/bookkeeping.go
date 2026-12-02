package trace

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

const bookkeepingSchema = `
CREATE TABLE file_generation (id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL);
INSERT INTO file_generation VALUES (1, 0);
CREATE TRIGGER files_insert AFTER INSERT ON files BEGIN UPDATE file_generation SET generation = generation + 1; END;
CREATE TRIGGER files_update AFTER UPDATE ON files BEGIN UPDATE file_generation SET generation = generation + 1; END;
CREATE TRIGGER files_delete AFTER DELETE ON files BEGIN UPDATE file_generation SET generation = generation + 1; END;
CREATE TABLE memory_cursors (watch_key TEXT PRIMARY KEY, cursor TEXT NOT NULL);
CREATE TABLE hearsay_posted (id TEXT PRIMARY KEY, body TEXT NOT NULL);
`

type watchUpdate struct{ key, expected, cursor string }

func (r *Repository) migrateBookkeeping(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, bookkeepingSchema); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT seq, path, body FROM records WHERE schema = 'osmia.trace.document' AND (id LIKE 'watch-%' OR id LIKE 'hearsay-posted-%') ORDER BY seq")
	if err != nil {
		return err
	}
	latest := map[string]Document{}
	var sequences []int64
	for rows.Next() {
		var seq int64
		var path, body string
		if err := rows.Scan(&seq, &path, &body); err != nil {
			rows.Close()
			return err
		}
		v, err := r.decodeRow(body)
		if err != nil {
			rows.Close()
			return err
		}
		d := v.(Document)
		if d.Workstream != "" {
			continue
		}
		if d.Project != r.project || recordPath(d) != path {
			rows.Close()
			return fmt.Errorf("bookkeeping record identity differs")
		}
		var previous Record
		if p, ok := latest[d.ID]; ok {
			previous = p
		}
		if err := revision(previous, d); err != nil {
			rows.Close()
			return err
		}
		if strings.HasPrefix(d.ID, "watch-") {
			if len(strings.TrimPrefix(d.ID, "watch-")) != 64 || d.Path != "memory/"+d.ID+".json" {
				rows.Close()
				return fmt.Errorf("invalid memory cursor identity")
			}
			var cursor memoryCursor
			if err := json.Unmarshal([]byte(d.Content), &cursor); err != nil {
				rows.Close()
				return err
			}
		} else {
			if d.Path != "hearsay/"+d.ID+".json" {
				rows.Close()
				return fmt.Errorf("invalid posted record path")
			}
			if _, err := decodePosted(d.ID, d.Content); err != nil {
				rows.Close()
				return err
			}
		}
		latest[d.ID] = d
		sequences = append(sequences, seq)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for id, d := range latest {
		if key, ok := strings.CutPrefix(id, "watch-"); ok {
			var c memoryCursor
			if err := json.Unmarshal([]byte(d.Content), &c); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO memory_cursors VALUES (?, ?)", key, c.Cursor); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, "INSERT INTO hearsay_posted VALUES (?, ?)", id, d.Content); err != nil {
			return err
		}
	}
	for _, seq := range sequences {
		if _, err := tx.ExecContext(ctx, "DELETE FROM records WHERE seq = ?", seq); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 2"); err != nil {
		return err
	}
	if err := r.boundary(boundaryBeforeCommit); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return r.boundary(boundaryCommitted)
}

func writeBookkeeping(ctx context.Context, tx *sql.Tx, c change) error {
	if c.watch != nil {
		var current string
		err := tx.QueryRowContext(ctx, "SELECT cursor FROM memory_cursors WHERE watch_key = ?", c.watch.key).Scan(&current)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if current != c.watch.expected {
			return ErrConflict
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO memory_cursors VALUES (?, ?) ON CONFLICT(watch_key) DO UPDATE SET cursor = excluded.cursor", c.watch.key, c.watch.cursor); err != nil {
			return err
		}
	}
	for id, entry := range c.posted {
		body, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO hearsay_posted VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET body = excluded.body", id, string(body)); err != nil {
			return err
		}
	}
	return nil
}
