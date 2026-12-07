package transport

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// LocalExecution retains native session and clone references outside chef context.
type LocalExecution struct {
	Execution   Execution `json:"execution"`
	Session     string    `json:"session,omitempty"`
	Directories []string  `json:"directories,omitempty"`
}

type localRecord struct {
	ClientID   string
	Inbox      []Envelope
	Handled    []string
	Uploads    []Upload
	Uploaded   []state.EventID
	Executions []LocalExecution
}

// Journal persists local receipts, unsent observations and execution references.
type Journal struct{ db *sql.DB }

const uploadBatchBytes = 8 << 20

// OpenJournal reopens transport state in a client bookkeeping directory.
func OpenJournal(dir string) (*Journal, error) {
	db, err := openDatabase(filepath.Join(dir, "journal.db"))
	if err != nil {
		return nil, err
	}
	j := &Journal{db: db}
	err = j.update(context.Background(), func(r *localRecord) error {
		if r.ClientID == "" {
			r.ClientID = randomID()
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return j, nil
}

// Close releases local storage without stopping executions.
func (j *Journal) Close() error { return j.db.Close() }

func (j *Journal) update(ctx context.Context, change func(*localRecord) error) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := readRecord[localRecord](ctx, tx, "local")
	if err != nil {
		return err
	}
	if err := change(&r); err != nil {
		return err
	}
	if err := writeRecord(ctx, tx, "local", r); err != nil {
		return err
	}
	return tx.Commit()
}

func (j *Journal) read(ctx context.Context) (localRecord, error) {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return localRecord{}, err
	}
	defer tx.Rollback()
	return readRecord[localRecord](ctx, tx, "local")
}

// Hello enumerates durable local state, including receipts from lost responses.
func (j *Journal) Hello(ctx context.Context, capacity int, capabilities []Capability) (Hello, error) {
	r, err := j.read(ctx)
	return Hello{ClientID: r.ClientID, Capacity: capacity, Capabilities: capabilities, Inventory: inventory(r)}, err
}

func inventory(r localRecord) Inventory {
	out := Inventory{Receipts: []string{}, Executions: []Execution{}}
	for _, e := range r.Inbox {
		out.Receipts = append(out.Receipts, e.ID)
	}
	for _, e := range r.Executions {
		out.Executions = append(out.Executions, e.Execution)
	}
	return out
}

// Request includes buffered uploads, retaining them until a durable server acknowledgement.
func (j *Journal) Request(ctx context.Context, reconciled bool) (SyncRequest, error) {
	r, err := j.read(ctx)
	req := SyncRequest{Inventory: inventory(r), Reconciled: reconciled, Uploads: []Upload{}}
	remaining := uploadBatchBytes
	for _, u := range r.Uploads {
		if !slices.Contains(r.Uploaded, u.Event.ID) {
			body, err := json.Marshal(u)
			if err != nil {
				return SyncRequest{}, err
			}
			if len(req.Uploads) >= 128 || len(body) > remaining {
				req.Reconciled = false
				break
			}
			req.Uploads = append(req.Uploads, u)
			remaining -= len(body)
		}
	}
	return req, err
}

func buffer(r *localRecord, u Upload) error {
	if u.Order == "" || u.Event.ID == "" || u.Event.At.IsZero() {
		return fmt.Errorf("upload requires stable identity and producer time")
	}
	body, err := json.Marshal(u)
	if err != nil {
		return err
	}
	if len(body) > uploadBatchBytes {
		return fmt.Errorf("observation exceeds upload batch size; split its supplied text before buffering")
	}
	for _, existing := range r.Uploads {
		if existing.Event.ID == u.Event.ID {
			a, _ := json.Marshal(existing)
			b, _ := json.Marshal(u)
			if string(a) != string(b) {
				return state.ErrConflict
			}
			return nil
		}
	}
	r.Uploads = append(r.Uploads, u)
	return nil
}

// Buffer records evidence before any upload attempt; transport never invents submission evidence.
func (j *Journal) Buffer(ctx context.Context, u Upload) error {
	return j.update(ctx, func(r *localRecord) error { return buffer(r, u) })
}

// Receive atomically records a batch and local receipts before acknowledging it.
func (j *Journal) Receive(ctx context.Context, envelopes []Envelope, at time.Time) error {
	return j.update(ctx, func(r *localRecord) error {
		for _, e := range envelopes {
			if e.ID == "" || e.Order == "" {
				return fmt.Errorf("envelope requires stable command and order identities")
			}
			found := false
			for _, old := range r.Inbox {
				if old.ID != e.ID {
					continue
				}
				a, _ := json.Marshal(old)
				b, _ := json.Marshal(e)
				if string(a) != string(b) {
					return state.ErrConflict
				}
				found = true
			}
			if found {
				continue
			}
			r.Inbox = append(r.Inbox, e)
			if e.Entry == nil {
				continue
			}
			event := e.Entry.Event
			var conversation state.ConversationID
			if event.Message != nil {
				conversation = event.Message.Conversation
			}
			if event.Wake != nil {
				conversation = event.Wake.Conversation
			}
			if conversation != "" {
				receipt := state.Event{ID: state.EventID("local-receipt:" + e.ID), At: at,
					Receipt: &state.ClientReceipt{Event: event.ID, Conversation: conversation, Stage: state.ReceivedLocally, Evidence: "persisted in local transport journal"}}
				if err := buffer(r, Upload{Order: e.Order, Event: receipt}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Acknowledge removes only server-confirmed uploads from the pending set.
func (j *Journal) Acknowledge(ctx context.Context, ids []state.EventID) error {
	return j.update(ctx, func(r *localRecord) error {
		for _, id := range ids {
			found := false
			for _, u := range r.Uploads {
				if u.Event.ID == id {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("server acknowledged an unknown upload")
			}
			if !slices.Contains(r.Uploaded, id) {
				r.Uploaded = append(r.Uploaded, id)
			}
		}
		return nil
	})
}

// Pending returns locally received envelopes that the execution controller has not settled.
func (j *Journal) Pending(ctx context.Context) ([]Envelope, error) {
	r, err := j.read(ctx)
	out := []Envelope{}
	for _, e := range r.Inbox {
		if !slices.Contains(r.Handled, e.ID) {
			out = append(out, e)
		}
	}
	return out, err
}

// MarkHandled settles local consumption without implying any execution result.
func (j *Journal) MarkHandled(ctx context.Context, id string) error {
	return j.update(ctx, func(r *localRecord) error {
		for _, e := range r.Inbox {
			if e.ID == id {
				if !slices.Contains(r.Handled, id) {
					r.Handled = append(r.Handled, id)
				}
				return nil
			}
		}
		return state.ErrNotFound
	})
}

// PutExecution records externally observed native execution references for reconciliation.
func (j *Journal) PutExecution(ctx context.Context, e LocalExecution) error {
	if e.Execution.Order == "" || e.Execution.Conversation == "" || e.Execution.Status == "" || e.Execution.ObservedAt.IsZero() {
		return fmt.Errorf("execution inventory requires order, conversation, observed status and time")
	}
	return j.update(ctx, func(r *localRecord) error {
		for i, existing := range r.Executions {
			if existing.Execution.Order == e.Execution.Order && existing.Execution.Conversation == e.Execution.Conversation {
				r.Executions[i] = e
				return nil
			}
		}
		r.Executions = append(r.Executions, e)
		return nil
	})
}

// Executions supplies retained native state to local recovery, never to the chef.
func (j *Journal) Executions(ctx context.Context) ([]LocalExecution, error) {
	r, err := j.read(ctx)
	return r.Executions, err
}

// Envelope returns a durably received immutable command, including settled commands.
func (j *Journal) Envelope(ctx context.Context, id string) (Envelope, error) {
	r, err := j.read(ctx)
	if err != nil {
		return Envelope{}, err
	}
	for _, e := range r.Inbox {
		if e.ID == id {
			return e, nil
		}
	}
	return Envelope{}, state.ErrNotFound
}
