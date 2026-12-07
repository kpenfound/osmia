// Package retry defines durable provider-rest eligibility without granting execution permission.
package retry

import (
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// Change identifies one retryable owner decision.
type Change struct {
	Operation string `json:"operation"`
	Action    string `json:"action" enum:"wait,cancel,retry-now,restart-schedule"`
}

// Status exposes the bounded episode and its independent owner hold.
type Status struct {
	Episode        string     `json:"episode,omitempty"`
	Attempts       int        `json:"attempts"`
	NextEligibleAt *time.Time `json:"next_eligible_at,omitempty"`
	ProviderReset  *time.Time `json:"provider_reset,omitempty"`
	OwnerHold      string     `json:"owner_hold,omitempty"`
	Schedule       string     `json:"schedule,omitempty"`
	InFlight       string     `json:"in_flight,omitempty"`
}

// Record retains policy state under the admission controller's transaction.
type Record struct {
	Status
	Conversation      state.ConversationID
	LimitedInvocation string
	Manual            string
	Counted           bool
	PreviousDue       *time.Time
	PreviousManual    string
}

// Limit rests the same conversation using fresh provider evidence or bounded waits.
func (r *Record) Limit(id state.EventID, invocation string, conversation state.ConversationID, at, now time.Time, reset *time.Time) {
	r.InFlight = ""
	if r.Episode == "" {
		r.Episode = string(id)
	}
	r.LimitedInvocation, r.Conversation = invocation, conversation
	r.Schedule, r.Manual = string(id), ""
	r.ProviderReset = nil
	if reset != nil && reset.After(now) && reset.Year() <= 9999 {
		t := reset.UTC()
		r.ProviderReset, r.NextEligibleAt = &t, &t
		return
	}
	r.schedule(at)
}

func (r *Record) schedule(at time.Time) {
	waits := [...]time.Duration{5, 10, 20, 40, 60, 60}
	r.NextEligibleAt = nil
	if r.Attempts >= len(waits) {
		if r.OwnerHold == "" {
			r.OwnerHold = "exhausted"
		}
		return
	}
	t := at.Add(waits[r.Attempts] * time.Minute).UTC()
	r.NextEligibleAt = &t
}

// Choose changes only provider retry policy; all other admission holds remain independent.
func (r *Record) Choose(change Change, now time.Time) {
	switch change.Action {
	case "wait", "cancel":
		r.OwnerHold, r.Manual, r.PreviousManual = change.Action, "", ""
	case "retry-now":
		r.Manual = change.Operation
		r.Schedule = "owner:" + change.Operation
		t := now.UTC()
		r.NextEligibleAt = &t
	case "restart-schedule":
		r.Attempts, r.OwnerHold, r.Manual = 0, "", ""
		r.Schedule = "owner:" + change.Operation
		if r.ProviderReset != nil && r.ProviderReset.After(now) {
			r.NextEligibleAt = r.ProviderReset
		} else {
			r.ProviderReset = nil
			r.schedule(now)
		}
	}
}

// Hold reports provider policy only; an empty result still requires current admission.
func (r Record) Hold() string {
	if r.Episode == "" {
		return ""
	}
	if r.InFlight != "" {
		return "Provider retry awaiting reconciled outcome"
	}
	if r.OwnerHold != "" && r.Manual == "" {
		return r.OwnerHold
	}
	if r.NextEligibleAt == nil {
		return "Provider retry requires owner action"
	}
	return ""
}

// Due reports timed eligibility without granting admission.
func (r Record) Due(now time.Time) bool {
	return r.Episode != "" && r.Hold() == "" && !now.Before(*r.NextEligibleAt)
}

// Reserve consumes one eligible attempt only after every admission hold clears.
func (r *Record) Reserve(invocation string) {
	if r.Episode == "" {
		return
	}
	r.InFlight, r.PreviousDue, r.PreviousManual = invocation, r.NextEligibleAt, r.Manual
	r.Counted = r.ProviderReset == nil && r.Manual == ""
	if r.Counted {
		r.Attempts++
	}
	r.Manual, r.NextEligibleAt = "", nil
}

// NotStarted returns eligibility when recovery proves the backend did not run.
func (r *Record) NotStarted(invocation string) {
	if r.InFlight != invocation {
		return
	}
	if r.Counted {
		r.Attempts--
	}
	r.InFlight, r.Counted = "", false
	r.NextEligibleAt, r.Manual = r.PreviousDue, r.PreviousManual
}

// End clears an episode only for a completed turn without provider limitation.
func (r *Record) End(invocation string) {
	if invocation != "" && invocation == r.InFlight && invocation != r.LimitedInvocation {
		*r = Record{}
	}
}
