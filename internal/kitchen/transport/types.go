// Package transport journals kitchen delivery independently of worker leases and chef execution.
package transport

import (
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// Capability is a redacted local tool or preparation result.
type Capability struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Available bool   `json:"available"`
	Repair    string `json:"repair,omitempty"`
}

// Execution is the last externally observed local state, never inferred from connectivity.
type Execution struct {
	Invocation   string               `json:"invocation,omitempty"`
	Order        state.OrderID        `json:"order"`
	Conversation state.ConversationID `json:"conversation"`
	Status       string               `json:"status"`
	ObservedAt   time.Time            `json:"observed_at"`
}

// Inventory enumerates retained executions and durably received command identities.
type Inventory struct {
	Executions []Execution `json:"executions"`
	Receipts   []string    `json:"receipts"`
}

// Hello identifies a persistent client journal and its reported capabilities.
type Hello struct {
	ClientID     string       `json:"client_id"`
	Capacity     int          `json:"capacity"`
	Capabilities []Capability `json:"capabilities"`
	Inventory    Inventory    `json:"inventory"`
}

// Envelope carries an authorized order or an already accepted message, wake or control.
// Receiving it does not authorize execution or establish CLI submission.
type Envelope struct {
	ID      string        `json:"id"`
	Order   state.OrderID `json:"order"`
	Request *state.Order  `json:"request,omitempty"`
	Entry   *state.Entry  `json:"entry,omitempty"`
}

// Upload carries an immutable receipt or external observation buffered on the client.
type Upload struct {
	Order state.OrderID `json:"order"`
	Event state.Event   `json:"event"`
}

// SyncRequest uploads buffered records before asking for further dispatch.
// Reconciled is supplied by local recovery after inspecting existing state.
type SyncRequest struct {
	Capabilities []Capability `json:"capabilities,omitempty"`
	Inventory    Inventory    `json:"inventory"`
	Uploads      []Upload     `json:"uploads"`
	Reconciled   bool         `json:"reconciled"`
}

// SyncResponse acknowledges only persisted uploads and returns unreceived envelopes.
type SyncResponse struct {
	Uploaded        []state.EventID `json:"uploaded"`
	Envelopes       []Envelope      `json:"envelopes"`
	Reconciled      bool            `json:"reconciled"`
	MissingReceipts []string        `json:"missing_receipts,omitempty"`
}

// Delivery separates server acceptance and local persistence from execution evidence.
type Delivery struct {
	Envelope   Envelope   `json:"envelope"`
	AcceptedAt time.Time  `json:"accepted_at"`
	ReceivedAt *time.Time `json:"received_at,omitempty"`
}

// Connection is the durable owner view. Stale contact leaves execution state unknown.
type Connection struct {
	Kitchen      state.KitchenID `json:"kitchen"`
	Node         string          `json:"node"`
	Name         string          `json:"name"`
	Capacity     int             `json:"capacity"`
	Capabilities []Capability    `json:"capabilities"`
	LastContact  time.Time       `json:"last_contact"`
	Stale        bool            `json:"stale"`
	Reconciled   bool            `json:"reconciled"`
	Inventory    Inventory       `json:"inventory"`
	Deliveries   []Delivery      `json:"deliveries"`
}

// ConnectionsResponse lists kitchen connections separately from worker slots.
type ConnectionsResponse struct {
	Kitchens []Connection `json:"kitchens"`
}
