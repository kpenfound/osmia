package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	_ "modernc.org/sqlite"
)

// ErrConflict reports conflicting reuse of a durable identity.
var ErrConflict = errors.New("kitchen identity already has different content")

// ErrNotFound reports an absent kitchen, order, conversation or event.
var ErrNotFound = errors.New("kitchen record not found")

// Store owns the separate server database under Root.Kitchens.
type Store struct {
	db        *sql.DB
	directory string
}

const schema = `
CREATE TABLE IF NOT EXISTS kitchens (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 body BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS orders (
 id TEXT PRIMARY KEY,
 operation TEXT NOT NULL UNIQUE,
 kitchen TEXT NOT NULL REFERENCES kitchens(id),
 intent BLOB NOT NULL,
 body BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS conversations (
 seq INTEGER PRIMARY KEY,
 id TEXT NOT NULL UNIQUE,
 operation TEXT NOT NULL UNIQUE,
 order_id TEXT NOT NULL REFERENCES orders(id),
 intent BLOB NOT NULL,
 body BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS conversations_order ON conversations(order_id, seq);
CREATE TABLE IF NOT EXISTS submissions (
 operation TEXT PRIMARY KEY,
 input BLOB NOT NULL,
 snapshot BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS comparisons (
 id TEXT PRIMARY KEY,
 input BLOB NOT NULL,
 snapshot BLOB NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS comparisons_order ON comparisons(json_extract(snapshot, '$.order'));
CREATE TABLE IF NOT EXISTS comparison_decisions (
 comparison TEXT NOT NULL REFERENCES comparisons(id),
 revision INTEGER NOT NULL,
 operation TEXT NOT NULL,
 body BLOB NOT NULL,
 PRIMARY KEY(comparison, revision),
 UNIQUE(comparison, operation)
);
CREATE TABLE IF NOT EXISTS events (
 id TEXT PRIMARY KEY,
 order_id TEXT NOT NULL REFERENCES orders(id),
 sequence INTEGER NOT NULL,
 accepted_at TEXT NOT NULL,
 body BLOB NOT NULL,
 UNIQUE(order_id, sequence)
);
PRAGMA user_version = 1;
`

const applicationID = 1330858315

// Open initializes or reopens the kitchen database without migrating factory
// stores. Schema creation and its version marker commit in one transaction.
func Open(ctx context.Context, root config.Root) (*Store, error) {
	dir, err := root.Kitchens()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if _, err := root.Kitchens(); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := filepath.Join(dir, "kitchen.db"+suffix)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: expected a regular file", path)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
			return nil, fmt.Errorf("%s: hardlink aliases are forbidden", path)
		}
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "kitchen.db")}
	db, err := sql.Open("sqlite", u.String()+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, directory: filepath.Join(dir, "order-locks")}
	if err := s.initialize(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initialize(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version, app int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
		return err
	}
	if version > 1 || (app != 0 && app != applicationID) {
		return fmt.Errorf("unsupported kitchen database identity/version: %d/%d", app, version)
	}
	if app == 0 {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'").Scan(&count); err != nil {
			return err
		}
		if count != 0 || version != 0 {
			return fmt.Errorf("refusing to initialize an unidentified nonempty database")
		}
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", applicationID)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close releases the database; accepted records survive reopening.
func (s *Store) Close() error { return s.db.Close() }

// Register retains the first registration for a kitchen identity.
func (s *Store) Register(ctx context.Context, id KitchenID, name string) (Kitchen, error) {
	if !strings.HasPrefix(string(id), "ki_") || len(id) <= 3 || strings.TrimSpace(name) == "" {
		return Kitchen{}, fmt.Errorf("kitchen requires a ki_ identity and name")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Kitchen{}, err
	}
	defer tx.Rollback()
	k, err := readJSON[Kitchen](tx.QueryRowContext(ctx, "SELECT body FROM kitchens WHERE id = ?", id))
	if err == nil {
		if k.Name != name {
			return Kitchen{}, ErrConflict
		}
		return k, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Kitchen{}, err
	}
	k = Kitchen{ID: id, Name: name, CreatedAt: time.Now().UTC()}
	body, err := json.Marshal(k)
	if err != nil {
		return Kitchen{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO kitchens(id, name, body) VALUES(?, ?, ?)", id, name, body); err != nil {
		return Kitchen{}, err
	}
	return k, tx.Commit()
}

func identity(prefix string, operation OperationID) string {
	sum := sha256.Sum256([]byte(operation))
	return fmt.Sprintf("%s%x", prefix, sum)
}

func readJSON[T any](row *sql.Row) (T, error) {
	var value T
	var body []byte
	err := row.Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return value, ErrNotFound
	}
	if err != nil {
		return value, err
	}
	err = json.Unmarshal(body, &value)
	return value, err
}

func sameIntent(tx *sql.Tx, ctx context.Context, query string, id any, intent []byte) error {
	var stored []byte
	if err := tx.QueryRowContext(ctx, query, id).Scan(&stored); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if string(stored) != string(intent) {
		return ErrConflict
	}
	return nil
}

// CreateOrder atomically pins a request and its initial conversation. Retrying
// the same operation and intent returns the original identity and acceptance.
func (s *Store) CreateOrder(ctx context.Context, operation OperationID, kitchen KitchenID, request Request) (Order, error) {
	if operation == "" {
		return Order{}, fmt.Errorf("order operation identity is required")
	}
	if err := validateRequest(request); err != nil {
		return Order{}, err
	}
	intent, err := json.Marshal(struct {
		Kitchen KitchenID
		Request Request
	}{kitchen, request})
	if err != nil {
		return Order{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Order{}, err
	}
	defer tx.Rollback()
	err = sameIntent(tx, ctx, "SELECT intent FROM orders WHERE operation = ?", operation, intent)
	if err == nil {
		return readJSON[Order](tx.QueryRowContext(ctx, "SELECT body FROM orders WHERE operation = ?", operation))
	}
	if !errors.Is(err, ErrNotFound) {
		return Order{}, err
	}
	if _, err := readJSON[Kitchen](tx.QueryRowContext(ctx, "SELECT body FROM kitchens WHERE id = ?", kitchen)); err != nil {
		return Order{}, err
	}
	if request.Parent != nil {
		if _, err := readJSON[Order](tx.QueryRowContext(ctx, "SELECT body FROM orders WHERE id = ?", request.Parent.Order)); err != nil {
			return Order{}, err
		}
	}
	o := Order{
		ID: OrderID(identity("ko_", operation)), Operation: operation, Kitchen: kitchen,
		Request: request, Conversation: ConversationID(identity("kc_", operation)), AcceptedAt: time.Now().UTC(),
	}
	body, err := json.Marshal(o)
	if err != nil {
		return Order{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO orders(id, operation, kitchen, intent, body) VALUES(?, ?, ?, ?, ?)", o.ID, operation, kitchen, intent, body); err != nil {
		return Order{}, err
	}
	c := Conversation{ID: o.Conversation, Order: o.ID, CreatedAt: o.AcceptedAt}
	cb, err := json.Marshal(c)
	if err != nil {
		return Order{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO conversations(id, operation, order_id, intent, body) VALUES(?, ?, ?, ?, ?)", c.ID, operation, o.ID, cb, cb); err != nil {
		return Order{}, err
	}
	return o, tx.Commit()
}

// Order reads the accepted snapshot without consulting design-session state.
func (s *Store) Order(ctx context.Context, id OrderID) (Order, error) {
	return readJSON[Order](s.db.QueryRowContext(ctx, "SELECT body FROM orders WHERE id = ?", id))
}

// OrderByOperation recovers acceptance before consulting mutable intake sources.
func (s *Store) OrderByOperation(ctx context.Context, operation OperationID) (Order, error) {
	return readJSON[Order](s.db.QueryRowContext(ctx, "SELECT body FROM orders WHERE operation = ?", operation))
}

// Kitchen reads the durable registration independently of worker registration.
func (s *Store) Kitchen(ctx context.Context, id KitchenID) (Kitchen, error) {
	return readJSON[Kitchen](s.db.QueryRowContext(ctx, "SELECT body FROM kitchens WHERE id = ?", id))
}

// Orders lists a kitchen's orders in acceptance order, including retained ones.
func (s *Store) Orders(ctx context.Context, id KitchenID) ([]Order, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT body FROM orders WHERE kitchen = ? ORDER BY rowid", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return readRows[Order](rows)
}

func readRows[T any](rows *sql.Rows) ([]T, error) {
	values := []T{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var value T
		if err := json.Unmarshal(body, &value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

// ReplaceConversation records an explicitly authorized replacement and keeps
// the original. The recovery controller must establish no-start evidence.
func (s *Store) ReplaceConversation(ctx context.Context, operation OperationID, order OrderID, replaces ConversationID, reason string, evidence EventID) (Conversation, error) {
	if operation == "" || replaces == "" || strings.TrimSpace(reason) == "" || evidence == "" {
		return Conversation{}, fmt.Errorf("replacement requires operation, original, reason and evidence")
	}
	intent, err := json.Marshal(struct {
		Order    OrderID
		Replaces ConversationID
		Reason   string
		Evidence EventID
	}{order, replaces, reason, evidence})
	if err != nil {
		return Conversation{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Conversation{}, err
	}
	defer tx.Rollback()
	err = sameIntent(tx, ctx, "SELECT intent FROM conversations WHERE operation = ?", operation, intent)
	if err == nil {
		return readJSON[Conversation](tx.QueryRowContext(ctx, "SELECT body FROM conversations WHERE operation = ?", operation))
	}
	if !errors.Is(err, ErrNotFound) {
		return Conversation{}, err
	}
	if err := conversationIn(ctx, tx, order, replaces); err != nil {
		return Conversation{}, err
	}
	if _, err := eventIn(ctx, tx, order, evidence); err != nil {
		return Conversation{}, err
	}
	c := Conversation{
		ID: ConversationID(identity("kc_", operation)), Order: order,
		Replaces: replaces, Reason: reason, Evidence: evidence, CreatedAt: time.Now().UTC(),
	}
	body, err := json.Marshal(c)
	if err != nil {
		return Conversation{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO conversations(id, operation, order_id, intent, body) VALUES(?, ?, ?, ?, ?)", c.ID, operation, order, intent, body); err != nil {
		return Conversation{}, err
	}
	return c, tx.Commit()
}

func conversationIn(ctx context.Context, tx *sql.Tx, order OrderID, conversation ConversationID) error {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM conversations WHERE id = ? AND order_id = ?", conversation, order).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func eventIn(ctx context.Context, tx *sql.Tx, order OrderID, id EventID) (Event, error) {
	return readJSON[Event](tx.QueryRowContext(ctx, "SELECT body FROM events WHERE id = ? AND order_id = ?", id, order))
}

// Append atomically accepts one event. Same-identity retries return the stored
// entry; conflicting content or order reuse cannot overwrite it.
func (s *Store) Append(ctx context.Context, order OrderID, event Event) (Entry, error) {
	var out Entry
	err := s.WithOrder(ctx, order, func(locked *LockedOrder) error {
		var err error
		out, err = locked.Append(event)
		return err
	})
	return out, err
}

func (s *Store) append(ctx context.Context, order OrderID, event Event) (Entry, error) {
	if err := validateEvent(event); err != nil {
		return Entry{}, err
	}
	body, err := json.Marshal(event)
	if err != nil {
		return Entry{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, err
	}
	defer tx.Rollback()
	var existingOrder OrderID
	var sequence int64
	var accepted string
	var stored []byte
	err = tx.QueryRowContext(ctx, "SELECT order_id, sequence, accepted_at, body FROM events WHERE id = ?", event.ID).Scan(&existingOrder, &sequence, &accepted, &stored)
	if err == nil {
		if existingOrder != order || string(stored) != string(body) {
			return Entry{}, ErrConflict
		}
		at, err := time.Parse(time.RFC3339Nano, accepted)
		return Entry{Order: order, Sequence: sequence, AcceptedAt: at, Event: event}, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Entry{}, err
	}
	if _, err := readJSON[Order](tx.QueryRowContext(ctx, "SELECT body FROM orders WHERE id = ?", order)); err != nil {
		return Entry{}, err
	}
	if err := validateReferences(ctx, tx, order, event); err != nil {
		return Entry{}, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(sequence), 0) + 1 FROM events WHERE order_id = ?", order).Scan(&sequence); err != nil {
		return Entry{}, err
	}
	at := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(id, order_id, sequence, accepted_at, body) VALUES(?, ?, ?, ?, ?)", event.ID, order, sequence, at.Format(time.RFC3339Nano), body); err != nil {
		return Entry{}, err
	}
	return Entry{Order: order, Sequence: sequence, AcceptedAt: at, Event: event}, tx.Commit()
}

// Entries reads accepted events after a cursor in stable server order.
func (s *Store) Entries(ctx context.Context, order OrderID, after int64) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT sequence, accepted_at, body FROM events WHERE order_id = ? AND sequence > ? ORDER BY sequence", order, after)
	if err != nil {
		return nil, err
	}
	return readEntries(rows, order)
}

func readEntries(rows *sql.Rows, order OrderID) ([]Entry, error) {
	defer rows.Close()
	entries := []Entry{}
	for rows.Next() {
		e := Entry{Order: order}
		var at string
		var body []byte
		if err := rows.Scan(&e.Sequence, &at, &body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &e.Event); err != nil {
			return nil, err
		}
		parsed, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		e.AcceptedAt = parsed
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// View supplies separate conversation, activity and receipt histories. It does
// not infer readiness, question detection, connectivity or current execution.
func (s *Store) View(ctx context.Context, order OrderID) (OrderView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OrderView{}, err
	}
	defer tx.Rollback()
	o, err := readJSON[Order](tx.QueryRowContext(ctx, "SELECT body FROM orders WHERE id = ?", order))
	if err != nil {
		return OrderView{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT body FROM conversations WHERE order_id = ? ORDER BY seq", order)
	if err != nil {
		return OrderView{}, err
	}
	conversations, err := readRows[Conversation](rows)
	rows.Close()
	if err != nil {
		return OrderView{}, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT sequence, accepted_at, body FROM events WHERE order_id = ? ORDER BY sequence", order)
	if err != nil {
		return OrderView{}, err
	}
	entries, err := readEntries(rows, order)
	if err != nil {
		return OrderView{}, err
	}
	v := OrderView{
		Order: o, Conversations: conversations, Conversation: []Entry{}, Activity: []Entry{},
		Delivery: []Entry{}, Controls: []Entry{}, Retention: []Entry{},
	}
	for _, e := range entries {
		v.Through = e.Sequence
		switch {
		case e.Event.Message != nil || (e.Event.Observation != nil && e.Event.Observation.Kind == TurnEnded):
			v.Conversation = append(v.Conversation, e)
		case e.Event.Receipt != nil:
			v.Delivery = append(v.Delivery, e)
		case e.Event.Control != nil:
			v.Controls = append(v.Controls, e)
		case e.Event.Retention != nil:
			v.Retention = append(v.Retention, e)
		default:
			v.Activity = append(v.Activity, e)
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT id FROM comparisons WHERE json_extract(snapshot, '$.order') = ?", order).Scan(&v.Comparison); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return OrderView{}, err
	}
	return v, tx.Commit()
}

// Costs returns cost observations across all kitchens without counting project membership twice.
func (s *Store) Costs(ctx context.Context) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT order_id, sequence, accepted_at, body FROM events ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var at string
		var body []byte
		if err := rows.Scan(&e.Order, &e.Sequence, &at, &body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &e.Event); err != nil {
			return nil, err
		}
		if e.Event.Observation == nil || e.Event.Observation.Cost == nil {
			continue
		}
		e.AcceptedAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Kitchens lists durable registrations independently of current connections.
func (s *Store) Kitchens(ctx context.Context) ([]Kitchen, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT body FROM kitchens ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return readRows[Kitchen](rows)
}
