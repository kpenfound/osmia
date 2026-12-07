// Package attention keeps owner reads and alert emission independent of kitchen delivery.
package attention

import (
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// ErrValidation reports an invalid response acknowledgement.
var ErrValidation = errors.New("invalid kitchen read acknowledgement")

// ExecutionRepair is the owner action attached to explicit uncertain execution evidence.
const ExecutionRepair = "Execution outcome uncertain; reconcile retained local state."

// Subscription selects the existing webhook and the optional PR event group.
type Subscription struct {
	Webhook  bool `json:"webhook"`
	PREvents bool `json:"pr_events"`
}

// Mute suppresses future alerts without acknowledging conversation responses.
type Mute struct {
	Muted bool `json:"muted"`
}

// Read acknowledges exactly the chef messages or observed turn ends displayed.
type Read struct {
	Events []state.EventID `json:"events"`
}

// Response identifies supplied chef prose or an observed end, including empty/error ends.
type Response struct {
	Event        state.EventID        `json:"event"`
	Sequence     int64                `json:"sequence"`
	Conversation state.ConversationID `json:"conversation"`
	At           time.Time            `json:"at"`
	Read         bool                 `json:"read"`
}

// Event records an attention occurrence and its independent emission decisions.
type Event struct {
	ID       state.EventID `json:"id"`
	Sequence int64         `json:"sequence,omitempty"`
	Kind     string        `json:"kind" enum:"turn-ended,operational-block,pr-event"`
	At       time.Time     `json:"at"`
	Reason   string        `json:"reason,omitempty"`
	InApp    bool          `json:"in_app"`
	Webhook  string        `json:"webhook" enum:"skipped,pending,attempted,sent,failed,suppressed"`
	Error    string        `json:"error,omitempty"`
}

// View supplies unread access and durable alert history without changing delivery or Activity.
type View struct {
	Order       state.OrderID `json:"order"`
	Muted       bool          `json:"muted"`
	ReadThrough int64         `json:"read_through"`
	Unread      int           `json:"unread"`
	Responses   []Response    `json:"responses"`
	Events      []Event       `json:"events"`
}

// Signal is an explicit operational block supplied by its owning controller.
type Signal struct {
	Key    string
	Reason string
}
