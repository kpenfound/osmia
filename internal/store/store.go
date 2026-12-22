// Package store keeps the factory's state in one SQLite database under the
// Osmia root: current state in ordinary rows, history, large bodies as files,
// and the queue of posts waiting for Hearsay. Initiative feed events are
// history rows trimmed to 500 per initiative. Reads of current state never
// touch history.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE subjects (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  project TEXT NOT NULL DEFAULT '',
  workgroup TEXT NOT NULL DEFAULT '',
  workstream TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  version INTEGER NOT NULL,
  data TEXT NOT NULL DEFAULT '{}',
  wait_until INTEGER NOT NULL DEFAULT 0,
  wait_for TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX subjects_workstream ON subjects (workstream);
CREATE INDEX subjects_workgroup ON subjects (workgroup);
CREATE INDEX subjects_kind ON subjects (kind, state);
CREATE TABLE decisions (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  subject TEXT NOT NULL,
  project TEXT NOT NULL DEFAULT '',
  workgroup TEXT NOT NULL DEFAULT '',
  workstream TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  answerer TEXT NOT NULL,
  body TEXT NOT NULL,
  opened_at INTEGER NOT NULL,
  held_since INTEGER NOT NULL,
  closed_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX decisions_open ON decisions (state, answerer);
CREATE INDEX decisions_subject ON decisions (subject, state);
CREATE INDEX decisions_workstream ON decisions (workstream);
CREATE TABLE turns (
  id TEXT PRIMARY KEY,
  subject TEXT NOT NULL,
  project TEXT NOT NULL DEFAULT '',
  workgroup TEXT NOT NULL DEFAULT '',
  workstream TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL,
  role TEXT NOT NULL,
  thread TEXT NOT NULL,
  state TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  body TEXT NOT NULL DEFAULT '{}',
  queued_at INTEGER NOT NULL,
  started_at INTEGER NOT NULL DEFAULT 0,
  ended_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX turns_state ON turns (state);
CREATE INDEX turns_workstream ON turns (workstream);
CREATE INDEX turns_subject ON turns (subject, state);
CREATE INDEX turns_thread ON turns (thread, queued_at);
CREATE TABLE operations (
  id TEXT PRIMARY KEY,
  subject TEXT NOT NULL,
  project TEXT NOT NULL DEFAULT '',
  workgroup TEXT NOT NULL DEFAULT '',
  workstream TEXT NOT NULL DEFAULT '',
  action TEXT NOT NULL,
  state TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  body TEXT NOT NULL DEFAULT '{}',
  retry_at INTEGER NOT NULL DEFAULT 0,
  started_at INTEGER NOT NULL,
  ended_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX operations_state ON operations (state);
CREATE INDEX operations_workstream ON operations (workstream);
CREATE INDEX operations_subject ON operations (subject, state);
CREATE TABLE documents (
  scope TEXT NOT NULL,
  path TEXT NOT NULL,
  revision INTEGER NOT NULL,
  content TEXT NOT NULL,
  author TEXT NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (scope, path, revision)
);
CREATE TABLE history (
  seq INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  project TEXT NOT NULL DEFAULT '',
  workgroup TEXT NOT NULL DEFAULT '',
  workstream TEXT NOT NULL DEFAULT '',
  subject TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  actor TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  blob TEXT NOT NULL DEFAULT ''
);
CREATE INDEX history_workstream ON history (workstream, seq);
CREATE INDEX history_workgroup ON history (workgroup, seq);
CREATE TABLE publish_queue (
  id INTEGER PRIMARY KEY,
  project TEXT NOT NULL,
  target TEXT NOT NULL,
  payload TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  retry_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
`

const schemaVersion = "1"

const flakeSchema = `
CREATE TABLE IF NOT EXISTS flakes (
  project TEXT NOT NULL,
  at INTEGER NOT NULL,
  workstream TEXT NOT NULL,
  unit TEXT NOT NULL,
  selection TEXT NOT NULL,
  output TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS flakes_project ON flakes (project, at);
CREATE INDEX IF NOT EXISTS flakes_output ON flakes (project, output);
CREATE TABLE IF NOT EXISTS flake_cleanup (
  project TEXT NOT NULL,
  output TEXT NOT NULL,
  PRIMARY KEY (project, output)
);
CREATE TRIGGER IF NOT EXISTS retire_flake_output AFTER DELETE ON flakes
WHEN OLD.output <> '' AND NOT EXISTS (
  SELECT 1 FROM flakes WHERE project = OLD.project AND output = OLD.output
)
BEGIN
  INSERT INTO flake_cleanup VALUES (OLD.project, OLD.output);
END;
CREATE TRIGGER IF NOT EXISTS reuse_flake_output AFTER INSERT ON flakes
WHEN NEW.output <> ''
BEGIN
  DELETE FROM flake_cleanup WHERE project = NEW.project AND output = NEW.output;
END;
`

// ErrConflict is the error of a write whose expected version is not the
// stored one.
var ErrConflict = errors.New("state changed since it was read")

// ErrNotFound is the error of a read of a row that does not exist.
var ErrNotFound = errors.New("not found")

// Store is the open database and its blob directory.
type Store struct {
	dir   string
	write *sql.DB
	read  *sql.DB
	now   func() time.Time

	flakeCleanup atomic.Uint64
	mu           sync.Mutex
	listeners    []func(Change)
}

// Change describes one committed transaction. Scopes holds workstream,
// workgroup and project IDs, and "" for a row outside any of them.
// DirectLandings holds success evidence for landing rows deleted at commit.
type Change struct {
	At             time.Time
	Scopes         []string
	DirectLandings []DirectLanding
}

func dsn(path string, params ...string) string {
	escaped := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	return "file:" + escaped + "?" + strings.Join(params, "&")
}

// Open opens the database in dir, creating it when dir holds none.
func Open(ctx context.Context, dir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "factory.db")
	write, err := sql.Open("sqlite", dsn(path, "_pragma=busy_timeout(5000)", "_pragma=journal_mode(WAL)", "_pragma=synchronous(FULL)", "_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	s := &Store{dir: dir, write: write, now: now}
	if err := s.initialize(ctx); err != nil {
		write.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	read, err := sql.Open("sqlite", dsn(path, "_pragma=busy_timeout(5000)", "_pragma=query_only(1)"))
	if err != nil {
		write.Close()
		return nil, err
	}
	read.SetMaxOpenConns(4)
	s.read = read
	return s, nil
}

func (s *Store) initialize(ctx context.Context) error {
	var tables int
	if err := s.write.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name = 'meta'").Scan(&tables); err != nil {
		return err
	}
	if tables == 0 {
		tx, err := s.write.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO meta (key, value) VALUES ('schema', ?)", schemaVersion); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	var version string
	if err := s.write.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'schema'").Scan(&version); err != nil {
		return err
	}
	if version != schemaVersion {
		return fmt.Errorf("database has schema %s and this build reads schema %s", version, schemaVersion)
	}
	_, err := s.write.ExecContext(ctx, teamSchema+flakeSchema+suggestionSchema+initiativeSchema+backfillWorkgroupProjects)
	return err
}

// Close closes the database.
func (s *Store) Close() error {
	return errors.Join(s.read.Close(), s.write.Close())
}

// Subscribe registers fn to be called after every committed transaction.
func (s *Store) Subscribe(fn func(Change)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

// Tx is one write transaction. Every method of Tx reads and writes inside it.
type Tx struct {
	tx              *sql.Tx
	ctx             context.Context
	dir             string
	at              time.Time
	scopes          map[string]bool
	pendingLandings []DirectLanding
	directLandings  []DirectLanding
}

// Now is the time of the transaction, the time every row it writes carries.
func (t *Tx) Now() time.Time { return t.at }

func (t *Tx) touch(scopes ...string) {
	for _, s := range scopes {
		t.scopes[s] = true
	}
}

// Update runs fn in one transaction and commits when it returns nil.
func (s *Store) Update(ctx context.Context, fn func(*Tx) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := &Tx{tx: tx, ctx: ctx, dir: s.dir, at: s.now().UTC(), scopes: map[string]bool{}}
	if err := fn(t); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(t.scopes) == 0 {
		return nil
	}
	change := Change{At: t.at, DirectLandings: t.directLandings}
	for scope := range t.scopes {
		change.Scopes = append(change.Scopes, scope)
	}
	s.mu.Lock()
	listeners := append([]func(Change){}, s.listeners...)
	s.mu.Unlock()
	for _, fn := range listeners {
		fn(change)
	}
	return nil
}

// View runs fn against the read-only connections. It never waits on a
// writer.
func (s *Store) View(ctx context.Context, fn func(*Reader) error) error {
	return fn(&Reader{q: s.read, ctx: ctx, dir: s.dir, flakeCleanup: &s.flakeCleanup})
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Reader reads committed state.
type Reader struct {
	flakeCleanup *atomic.Uint64
	q            querier
	ctx          context.Context
	dir          string
}

// Reader returns a reader that sees the transaction's own writes.
func (t *Tx) Reader() *Reader { return &Reader{q: t.tx, ctx: t.ctx, dir: t.dir} }

func stamp(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func unstamp(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}
