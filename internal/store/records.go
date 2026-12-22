package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Document is one revision of a document: a charter, brief, spec, plan or
// report. Scope is the ID of the project, workgroup or workstream it belongs
// to.
type Document struct {
	Scope    string    `json:"scope"`
	Path     string    `json:"path"`
	Revision int       `json:"revision"`
	Content  string    `json:"content"`
	Author   string    `json:"author"`
	At       time.Time `json:"at"`
}

// PutDocument writes the next revision of a document. Expected is the
// revision the writer saw, 0 for a document that does not exist; a negative
// value writes whatever the current revision is.
func (t *Tx) PutDocument(scope, path, content, author string, expected int) (Document, error) {
	var current int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT coalesce(max(revision), 0) FROM documents WHERE scope = ? AND path = ?`, scope, path).Scan(&current); err != nil {
		return Document{}, err
	}
	if expected >= 0 && expected != current {
		return Document{}, fmt.Errorf("document %s is at revision %d, not %d: %w", path, current, expected, ErrConflict)
	}
	d := Document{Scope: scope, Path: path, Revision: current + 1, Content: content, Author: author, At: t.at}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO documents (scope, path, revision, content, author, at) VALUES (?, ?, ?, ?, ?, ?)`, scope, path, d.Revision, content, author, stamp(t.at)); err != nil {
		return Document{}, err
	}
	t.touch(scope)
	return d, nil
}

// Document reads a revision of a document; revision 0 reads the latest.
func (r *Reader) Document(scope, path string, revision int) (Document, error) {
	d := Document{Scope: scope, Path: path}
	var at int64
	query := `SELECT revision, content, author, at FROM documents WHERE scope = ? AND path = ? ORDER BY revision DESC LIMIT 1`
	args := []any{scope, path}
	if revision > 0 {
		query = `SELECT revision, content, author, at FROM documents WHERE scope = ? AND path = ? AND revision = ?`
		args = append(args, revision)
	}
	err := r.q.QueryRowContext(r.ctx, query, args...).Scan(&d.Revision, &d.Content, &d.Author, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("document %s: %w", path, ErrNotFound)
	}
	d.At = unstamp(at)
	return d, err
}

// DocumentIndex lists the latest revision of every document of a scope,
// without content.
func (r *Reader) DocumentIndex(scope string) ([]Document, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT path, max(revision), author, at FROM documents WHERE scope = ? GROUP BY path ORDER BY path`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Document
	for rows.Next() {
		d := Document{Scope: scope}
		var at int64
		if err := rows.Scan(&d.Path, &d.Revision, &d.Author, &at); err != nil {
			return nil, err
		}
		d.At = unstamp(at)
		out = append(out, d)
	}
	return out, rows.Err()
}

// Event is one row of history.
type Event struct {
	Seq        int64           `json:"seq"`
	At         time.Time       `json:"at"`
	Project    string          `json:"project,omitempty"`
	Workgroup  string          `json:"workgroup,omitempty"`
	Workstream string          `json:"workstream,omitempty"`
	Subject    string          `json:"subject,omitempty"`
	Kind       string          `json:"kind"`
	Actor      string          `json:"actor,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Body       json.RawMessage `json:"body,omitempty"`
	// Blob references a large body kept as a file.
	Blob string `json:"blob,omitempty"`
}

const lastSeqKey = "history:last-seq"

// LastSeq is the number of the newest history row ever written. It never
// goes down: deleting a workstream's history leaves it where it was.
func (r *Reader) LastSeq() (int64, error) {
	var recorded sql.NullInt64
	if err := r.q.QueryRowContext(r.ctx, `SELECT CAST(value AS INTEGER) FROM meta WHERE key = ?`, lastSeqKey).Scan(&recorded); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var held int64
	if err := r.q.QueryRowContext(r.ctx, `SELECT COALESCE(MAX(seq), 0) FROM history`).Scan(&held); err != nil {
		return 0, err
	}
	return max(recorded.Int64, held), nil
}

// SkipSeq makes the next history row's number greater than to.
func (t *Tx) SkipSeq(to int64) error {
	last, err := t.Reader().LastSeq()
	if err != nil || last >= to {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, lastSeqKey, strconv.FormatInt(to, 10))
	return err
}

// Append writes one history row. A row's number is greater than that of
// every row written before it, including rows that have since been deleted,
// so a reader that remembers the last number it saw never misses a row.
func (t *Tx) Append(e Event) error {
	last, err := t.Reader().LastSeq()
	if err != nil {
		return err
	}
	if err := t.SkipSeq(last + 1); err != nil {
		return err
	}
	body := string(e.Body)
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO history (seq, at, project, workgroup, workstream, subject, kind, actor, summary, body, blob) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		last+1, stamp(t.at), e.Project, e.Workgroup, e.Workstream, e.Subject, e.Kind, e.Actor, e.Summary, body, e.Blob)
	if err == nil && e.Kind == "operation" {
		e.Seq, e.At = last+1, t.at
		t.captureDirectLanding(e)
	}
	t.touch(e.Workstream, e.Workgroup, e.Project)
	return err
}

// History reads up to limit history rows of a workstream, a workgroup or one
// subject, such as a design session, after the row numbered after, oldest
// first.
func (r *Reader) History(scope string, after int64, limit int) ([]Event, error) {
	return r.HistoryOf(scope, "", after, limit)
}

// HistoryOf reads like History and keeps only rows of one kind. An empty
// kind keeps every row.
func (r *Reader) HistoryOf(scope, kind string, after int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	rows, err := r.q.QueryContext(r.ctx, `SELECT seq, at, project, workgroup, workstream, subject, kind, actor, summary, body, blob FROM history WHERE (workstream = ? OR workgroup = ? OR subject = ?) AND (? = '' OR kind = ?) AND seq > ? ORDER BY seq LIMIT ?`, scope, scope, scope, kind, kind, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at int64
		var body string
		if err := rows.Scan(&e.Seq, &at, &e.Project, &e.Workgroup, &e.Workstream, &e.Subject, &e.Kind, &e.Actor, &e.Summary, &body, &e.Blob); err != nil {
			return nil, err
		}
		e.At, e.Body = unstamp(at), json.RawMessage(body)
		out = append(out, e)
	}
	return out, rows.Err()
}

func blobDir(dir, scope string) string { return filepath.Join(dir, "blobs", scope) }

// PutBlob stores a large body as a file of a workstream, workgroup, design
// session or initiative and returns its reference. Storing the same bytes twice keeps one
// file.
func (s *Store) PutBlob(scope string, data []byte) (string, error) {
	if scope == "" || strings.ContainsAny(scope, `/\.`) {
		return "", fmt.Errorf("invalid blob scope %q", scope)
	}
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:])
	dir := blobDir(s.dir, scope)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return scope + "/" + name, nil
	}
	temp, err := os.CreateTemp(dir, "blob-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return "", err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return "", err
	}
	if err := temp.Close(); err != nil {
		return "", err
	}
	return scope + "/" + name, os.Rename(temp.Name(), path)
}

// Blob reads a stored body by its reference. A body is read only while the
// subject or initiative it belongs to is held: once deleted, its bodies
// are not found, before RemoveBlobs or the sweep deletes their files.
func (s *Store) Blob(ref string) ([]byte, error) {
	scope, name, ok := strings.Cut(ref, "/")
	if !ok || scope == "" || strings.ContainsAny(scope, `/\.`) || strings.ContainsAny(name, `/\.`) {
		return nil, fmt.Errorf("invalid blob reference %q", ref)
	}
	var held int
	if err := s.read.QueryRow(`SELECT (EXISTS(SELECT 1 FROM subjects WHERE id=?1) OR EXISTS(SELECT 1 FROM initiatives WHERE id=?1))
		AND NOT EXISTS(SELECT 1 FROM flake_cleanup WHERE project=?1 AND output=?2)`, scope, name).Scan(&held); err != nil {
		return nil, err
	}
	if held == 0 {
		return nil, fmt.Errorf("blob %s: %w", ref, ErrNotFound)
	}
	data, err := os.ReadFile(filepath.Join(blobDir(s.dir, scope), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("blob %s: %w", ref, ErrNotFound)
	}
	return data, err
}

// Post is one record waiting to be accepted by Hearsay. It carries its full
// content, so it needs no other row to be sent.
type Post struct {
	ID       int64           `json:"id"`
	Project  string          `json:"project"`
	Target   string          `json:"target"`
	Payload  json.RawMessage `json:"payload"`
	Attempts int             `json:"attempts"`
	Retry    time.Time       `json:"retry,omitzero"`
	Created  time.Time       `json:"created"`
}

// Enqueue adds a post to a project's publish queue.
func (t *Tx) Enqueue(project, target string, payload any) error {
	body, err := encode(payload)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO publish_queue (project, target, payload, created_at) VALUES (?, ?, ?, ?)`, project, target, body, stamp(t.at))
	return err
}

// DuePosts lists up to limit queued posts whose retry time has come, oldest
// first.
func (r *Reader) DuePosts(now time.Time, limit int) ([]Post, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT id, project, target, payload, attempts, retry_at, created_at FROM publish_queue WHERE retry_at <= ? ORDER BY id LIMIT ?`, stamp(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Post
	for rows.Next() {
		var p Post
		var payload string
		var retry, created int64
		if err := rows.Scan(&p.ID, &p.Project, &p.Target, &payload, &p.Attempts, &retry, &created); err != nil {
			return nil, err
		}
		p.Payload, p.Retry, p.Created = json.RawMessage(payload), unstamp(retry), unstamp(created)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Posted removes an accepted post from the queue.
func (t *Tx) Posted(id int64) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM publish_queue WHERE id = ?`, id)
	return err
}

// Postpone records a failed attempt to send a post and when to try again.
func (t *Tx) Postpone(id int64, retry time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE publish_queue SET attempts = attempts + 1, retry_at = ? WHERE id = ?`, stamp(retry), id)
	return err
}

// Forget deletes every row that belongs to a scope: a workstream, a workgroup
// or a design session. It removes subjects, decisions, turns, operations,
// documents and history. Queued posts are kept. The scope's blobs can no
// longer be read once the transaction commits, and their files are removed by
// RemoveBlobs or the sweep.
func (t *Tx) Forget(scope string) error {
	if scope == "" {
		return errors.New("forget needs a scope")
	}
	var workgroup, project string
	err := t.tx.QueryRowContext(t.ctx, `SELECT workgroup, project FROM subjects WHERE id = ?`, scope).Scan(&workgroup, &project)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, statement := range []string{
		`DELETE FROM decisions WHERE workstream = ?1 OR subject = ?1 OR (workgroup = ?1 AND workstream = '')`,
		`DELETE FROM turns WHERE workstream = ?1 OR subject = ?1 OR (workgroup = ?1 AND workstream = '')`,
		`DELETE FROM operations WHERE workstream = ?1 OR subject = ?1 OR (workgroup = ?1 AND workstream = '')`,
		`DELETE FROM history WHERE workstream = ?1 OR subject = ?1 OR (workgroup = ?1 AND workstream = '')`,
		`DELETE FROM documents WHERE scope = ?1`,
		`DELETE FROM team_messages WHERE workgroup = ?1`,
		`DELETE FROM subjects WHERE workstream = ?1 OR id = ?1`,
	} {
		if _, err := t.tx.ExecContext(t.ctx, statement, scope); err != nil {
			return err
		}
	}
	t.pendingLandings = slices.DeleteFunc(t.pendingLandings, func(landing DirectLanding) bool {
		if landing.Workstream != scope && landing.Subject != scope {
			return false
		}
		t.directLandings = append(t.directLandings, landing)
		return true
	})
	t.touch(scope, workgroup, project)
	return nil
}

// RemoveBlobs deletes the stored bodies of a scope.
func (s *Store) RemoveBlobs(scope string) error {
	if scope == "" || strings.ContainsAny(scope, `/\.`) {
		return fmt.Errorf("invalid blob scope %q", scope)
	}
	return os.RemoveAll(blobDir(s.dir, scope))
}

// SetSetting stores a named runtime setting, such as the factory's pause.
func (t *Tx) SetSetting(key, value string) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, "setting:"+key, value)
	t.touch("")
	return err
}

// Setting reads a named runtime setting; a setting never stored is empty.
func (r *Reader) Setting(key string) (string, error) {
	var value string
	err := r.q.QueryRowContext(r.ctx, `SELECT value FROM meta WHERE key = ?`, "setting:"+key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// HistoryAfter reads up to limit history rows of every scope after the row
// numbered after, oldest first.
func (r *Reader) HistoryAfter(after int64, limit int) ([]Event, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT seq, at, project, workgroup, workstream, subject, kind, actor, summary, body, blob FROM history WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at int64
		var body string
		if err := rows.Scan(&e.Seq, &at, &e.Project, &e.Workgroup, &e.Workstream, &e.Subject, &e.Kind, &e.Actor, &e.Summary, &body, &e.Blob); err != nil {
			return nil, err
		}
		e.At, e.Body = unstamp(at), json.RawMessage(body)
		out = append(out, e)
	}
	return out, rows.Err()
}
