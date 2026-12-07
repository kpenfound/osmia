package transport

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// ErrSession requires a fresh connection and inventory exchange.
var ErrSession = errors.New("kitchen connection expired; reconnect with local inventory")

// ErrLocalState requires inspection of a changed or missing local journal.
var ErrLocalState = errors.New("local journal identity changed; reconcile missing local state before using this kitchen")

// Server owns durable connection and delivery records, separate from worker leases.
type Server struct {
	db         *sql.DB
	store      *state.Store
	now        func() time.Time
	epoch      string
	staleAfter time.Duration
}

type machine struct {
	Connection Connection
	ClientID   string
	Session    string
	Enumerated bool
}

// NewServer opens transport bookkeeping alongside the server's kitchen store.
func NewServer(dir string, store *state.Store, now func() time.Time, staleAfter time.Duration) (*Server, error) {
	db, err := openDatabase(filepath.Join(dir, "transport.db"))
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	if staleAfter <= 0 {
		staleAfter = 30 * time.Second
	}
	return &Server{db: db, store: store, now: now, epoch: randomID(), staleAfter: staleAfter}, nil
}

// Close releases transport storage.
func (s *Server) Close() error { return s.db.Close() }

func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// KitchenID derives a kitchen identity from the authenticated machine.
func KitchenID(node string) state.KitchenID {
	sum := sha256.Sum256([]byte(node))
	return state.KitchenID(fmt.Sprintf("ki_%x", sum))
}

// Connect persists the inventory before granting a fresh session. It never dispatches.
func (s *Server) Connect(ctx context.Context, node, name string, hello Hello) (Connection, string, error) {
	if node == "" || name == "" || hello.ClientID == "" || hello.Capacity < 1 {
		return Connection{}, "", fmt.Errorf("kitchen connection requires node, client journal identity and positive capacity")
	}
	id := KitchenID(node)
	if _, err := s.store.Register(ctx, id, node); err != nil {
		return Connection{}, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, "", err
	}
	defer tx.Rollback()
	m, err := readRecord[machine](ctx, tx, string(id))
	if err != nil {
		return Connection{}, "", err
	}
	if m.ClientID != "" && m.ClientID != hello.ClientID {
		return Connection{}, "", ErrLocalState
	}
	capacity := m.Connection.Capacity
	if capacity == 0 {
		capacity = hello.Capacity
	}
	m.ClientID, m.Session, m.Enumerated = hello.ClientID, s.epoch+"-"+randomID(), false
	m.Connection = Connection{Kitchen: id, Node: node, Name: name, Capacity: capacity, Capabilities: hello.Capabilities,
		LastContact: s.now().UTC(), Inventory: hello.Inventory, Deliveries: m.Connection.Deliveries}
	if err := writeRecord(ctx, tx, string(id), m); err != nil {
		return Connection{}, "", err
	}
	return m.Connection, m.Session, tx.Commit()
}

// Enqueue persists an authorized command. Reusing its identity requires identical content.
func (s *Server) Enqueue(ctx context.Context, kitchen state.KitchenID, envelope Envelope) (Delivery, error) {
	order, err := s.store.Order(ctx, envelope.Order)
	if err != nil {
		return Delivery{}, err
	}
	if order.Kitchen != kitchen || envelope.ID == "" {
		return Delivery{}, fmt.Errorf("command must belong to the kitchen")
	}
	switch {
	case envelope.Request != nil && envelope.Entry == nil:
		if envelope.ID != "order:"+string(order.ID) {
			return Delivery{}, fmt.Errorf("order envelope must use its logical order identity")
		}
		a, _ := json.Marshal(order)
		b, _ := json.Marshal(envelope.Request)
		if string(a) != string(b) {
			return Delivery{}, fmt.Errorf("order envelope must contain the accepted snapshot")
		}
	case envelope.Entry != nil && envelope.Request == nil:
		e := envelope.Entry
		if envelope.ID != "event:"+string(e.Event.ID) || e.Sequence < 1 {
			return Delivery{}, fmt.Errorf("event envelope must use its logical event identity")
		}
		if e.Order != order.ID || (e.Event.Message == nil && e.Event.Wake == nil && e.Event.Control == nil) {
			return Delivery{}, fmt.Errorf("command requires an accepted message, wake or control")
		}
		entries, err := s.store.Entries(ctx, order.ID, e.Sequence-1)
		if err != nil {
			return Delivery{}, err
		}
		a, _ := json.Marshal(e)
		if len(entries) == 0 {
			return Delivery{}, state.ErrNotFound
		}
		b, _ := json.Marshal(entries[0])
		if string(a) != string(b) {
			return Delivery{}, state.ErrConflict
		}
		if e.Event.Message != nil && e.Event.Message.Author != state.Owner {
			return Delivery{}, fmt.Errorf("only owner messages are dispatched")
		}
	default:
		return Delivery{}, fmt.Errorf("command requires exactly one accepted payload")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Delivery{}, err
	}
	defer tx.Rollback()
	m, err := readRecord[machine](ctx, tx, string(kitchen))
	if err != nil {
		return Delivery{}, err
	}
	if m.ClientID == "" {
		return Delivery{}, state.ErrNotFound
	}
	for _, d := range m.Connection.Deliveries {
		if d.Envelope.ID == envelope.ID {
			a, _ := json.Marshal(d.Envelope)
			b, _ := json.Marshal(envelope)
			if string(a) != string(b) {
				return Delivery{}, state.ErrConflict
			}
			return d, nil
		}
	}
	d := Delivery{Envelope: envelope, AcceptedAt: s.now().UTC()}
	m.Connection.Deliveries = append(m.Connection.Deliveries, d)
	if err := writeRecord(ctx, tx, string(kitchen), m); err != nil {
		return Delivery{}, err
	}
	return d, tx.Commit()
}

// Sync accepts idempotent uploads and receipt inventories before returning dispatch.
// The first exchange in every session only enumerates existing local state.
func (s *Server) Sync(ctx context.Context, node, session string, req SyncRequest) (SyncResponse, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SyncResponse{}, err
	}
	defer tx.Rollback()
	m, err := readRecord[machine](ctx, tx, string(KitchenID(node)))
	if err != nil {
		return SyncResponse{}, err
	}
	if m.Session != session || len(session) < len(s.epoch) || session[:len(s.epoch)] != s.epoch {
		return SyncResponse{}, ErrSession
	}
	out := SyncResponse{Uploaded: []state.EventID{}, Envelopes: []Envelope{}}
	for _, upload := range req.Uploads {
		order, err := s.store.Order(ctx, upload.Order)
		if err != nil {
			return SyncResponse{}, err
		}
		if order.Kitchen != m.Connection.Kitchen {
			return SyncResponse{}, fmt.Errorf("upload belongs to another kitchen")
		}
		e := upload.Event
		if e.Observation != nil && strings.HasPrefix(string(e.Observation.Kind), "kitchen-pr-") {
			return SyncResponse{}, fmt.Errorf("PR authorization and association decisions belong to the server")
		}
		if e.Receipt != nil && e.Receipt.Stage == state.ResendAuthorized {
			return SyncResponse{}, fmt.Errorf("only the owner may authorize a resend")
		}
		if e.Retention != nil {
			r := e.Retention
			if r.Kind != "local-state" || (r.LocalState != "unavailable" && r.LocalState != "retained") || r.Reason == "" || r.EligibleAt != nil || r.FinalTurn != "" || r.UnpublishedPermission != "" || r.Inspection != "" || r.Target != "" {
				return SyncResponse{}, fmt.Errorf("client availability evidence cannot authorize retention or cleanup")
			}
		}
		if e.Observation == nil && e.Receipt == nil && e.Control == nil && e.Retention == nil && (e.Message == nil || e.Message.Author != state.Chef) {
			return SyncResponse{}, fmt.Errorf("client upload requires a receipt or external observation")
		}
		if e.Control != nil && (e.Control.Command == "" || e.Control.Stage == "requested") {
			return SyncResponse{}, fmt.Errorf("client control evidence must reference an accepted command")
		}
		if _, err := s.store.Append(ctx, upload.Order, e); err != nil {
			return SyncResponse{}, err
		}
		out.Uploaded = append(out.Uploaded, e.ID)
	}
	now := s.now().UTC()
	for _, id := range req.Inventory.Receipts {
		found := false
		for i := range m.Connection.Deliveries {
			d := &m.Connection.Deliveries[i]
			if d.Envelope.ID != id {
				continue
			}
			found = true
			if d.ReceivedAt == nil {
				d.ReceivedAt = &now
			}
		}
		if !found {
			out.MissingReceipts = append(out.MissingReceipts, id)
		}
	}
	if req.Capabilities != nil {
		m.Connection.Capabilities = req.Capabilities
	}
	m.Connection.LastContact, m.Connection.Inventory = now, req.Inventory
	enumerated := m.Enumerated
	m.Connection.Reconciled = m.Enumerated && req.Reconciled && len(out.MissingReceipts) == 0
	m.Enumerated = true
	out.Reconciled = m.Connection.Reconciled
	if enumerated && len(out.MissingReceipts) == 0 {
		for _, d := range m.Connection.Deliveries {
			controlOnly := d.Envelope.Entry != nil && d.Envelope.Entry.Event.Control != nil
			if d.ReceivedAt == nil && (out.Reconciled || controlOnly) {
				out.Envelopes = append(out.Envelopes, d.Envelope)
			}
		}
	}
	if err := writeRecord(ctx, tx, string(KitchenID(node)), m); err != nil {
		return SyncResponse{}, err
	}
	return out, tx.Commit()
}

// Connections reports durable last contact and receipts without declaring any chef stopped.
func (s *Server) Connections(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT body FROM records ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var m machine
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
		c := m.Connection
		c.Stale = s.now().Sub(c.LastContact) >= s.staleAfter || len(m.Session) < len(s.epoch) || m.Session[:len(s.epoch)] != s.epoch
		if c.Stale {
			c.Reconciled = false
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AuthorizeSession verifies current authenticated contact before admission or outcome recording.
func (s *Server) AuthorizeSession(ctx context.Context, node, session string) (Connection, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, err
	}
	defer tx.Rollback()
	m, err := readRecord[machine](ctx, tx, string(KitchenID(node)))
	if err != nil {
		return Connection{}, err
	}
	if m.Session != session || len(session) < len(s.epoch) || session[:len(s.epoch)] != s.epoch || s.now().Sub(m.Connection.LastContact) >= s.staleAfter {
		return Connection{}, ErrSession
	}
	return m.Connection, nil
}
