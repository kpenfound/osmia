// Package control owns kitchen admission, capacity and resumable stop authorization.
package control

import (
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// ErrHeld means current controls refuse a new turn without affecting active work.
var ErrHeld = errors.New("kitchen admission held")

// ErrValidation reports an invalid owner control.
var ErrValidation = errors.New("invalid kitchen control")

// CapNotice explains the limits of external cost and stop observations.
const CapNotice = "The cap requests a resumable stop when observed spend reaches it. Costs can be delayed or approximate; helper and auxiliary costs may be partial or unavailable. This is not an exact dollar ceiling."

// Settings holds owner-selected capacity and pause independently of worker slots.
type Settings struct {
	ActiveSlots int    `json:"active_slots"`
	Pause       string `json:"pause" enum:"none,soft,hard"`
	Reason      string `json:"reason,omitempty"`
}

// SettingsChange applies one retryable owner decision; absent fields retain their values.
type SettingsChange struct {
	Operation   string `json:"operation"`
	ActiveSlots *int   `json:"active_slots,omitempty"`
	Pause       string `json:"pause,omitempty" enum:"none,soft,hard"`
	Reason      string `json:"reason,omitempty"`
}

// OrderChange interrupts, clears an owner interruption, or changes the optional cap.
type OrderChange struct {
	Operation string   `json:"operation"`
	Action    string   `json:"action" enum:"interrupt,resume,cap"`
	CapUSD    *float64 `json:"cap_usd,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// Stop is a durable request targeted at one invocation; receipt is not cessation.
type Stop struct {
	Evidence   string        `json:"evidence,omitempty"`
	RecordedAt *time.Time    `json:"recorded_at,omitempty"`
	ID         state.EventID `json:"id"`
	Invocation string        `json:"invocation"`
	Kind       string        `json:"kind"`
	Stage      string        `json:"stage"`
	Reason     string        `json:"reason"`
	At         time.Time     `json:"at"`
}

// Reservation retains an admitted invocation until execution evidence settles it.
type Reservation struct {
	Invocation string `json:"invocation"`
	Status     string `json:"status"`
	Acceptance string `json:"acceptance"`
	Evidence   string `json:"evidence"`
}

// OrderStatus exposes independent holds, cost coverage and stop evidence.
type OrderStatus struct {
	Retry          retry.Status  `json:"retry"`
	Order          state.OrderID `json:"order"`
	Interrupted    bool          `json:"interrupted"`
	CapUSD         *float64      `json:"cap_usd,omitempty"`
	CapNotice      string        `json:"cap_notice"`
	RetryHold      string        `json:"retry_hold,omitempty"`
	NextEligibleAt *time.Time    `json:"next_eligible_at,omitempty"`
	Reservation    *Reservation  `json:"reservation,omitempty"`
	Stops          []Stop        `json:"stops"`
	Spend          Spend         `json:"spend"`
	Costs          []CostEntry   `json:"costs"`
}

// KitchenStatus reports capacity without evicting orders when the limit falls.
type KitchenStatus struct {
	Kitchen      state.KitchenID `json:"kitchen"`
	Settings     Settings        `json:"settings"`
	ActiveOrders int             `json:"active_orders"`
	Orders       []OrderStatus   `json:"orders"`
}

// Readiness is fresh local evidence supplied immediately before a backend invocation.
type Readiness struct {
	Authenticated bool `json:"authenticated"`
	Prepared      bool `json:"prepared"`
	Reconciled    bool `json:"reconciled"`
}

// AdmissionRequest identifies one invocation, never permission to replay it.
type AdmissionRequest struct {
	RetrySchedule string        `json:"retry_schedule,omitempty"`
	Order         state.OrderID `json:"order"`
	Invocation    string        `json:"invocation"`
	Readiness     Readiness     `json:"readiness"`
}

// Admission records all applicable holds. A grant reserves an active order slot.
type Admission struct {
	Obsolete bool     `json:"obsolete,omitempty"`
	Allowed  bool     `json:"allowed"`
	Holds    []string `json:"holds"`
}

// Conditions supplies current server connection, shared pause and daily budget evidence.
type Conditions struct {
	Online          bool
	Reconciled      bool
	Pause           string
	BudgetExhausted bool
}

// Outcome records CLI submission certainty, not an inferred process end.
type Outcome struct {
	Order      state.OrderID `json:"order"`
	Invocation string        `json:"invocation"`
	Acceptance string        `json:"acceptance" enum:"accepted,not-started,unknown"`
	Evidence   string        `json:"evidence"`
}

// Reconciliation supplies proof about a specific admitted invocation.
type Reconciliation struct {
	OwnerChoice state.EventID `json:"owner_choice,omitempty"`
	Order       state.OrderID `json:"order"`
	Invocation  string        `json:"invocation"`
	Status      string        `json:"status"`
	Acceptance  string        `json:"acceptance"`
	Evidence    string        `json:"evidence"`
}
