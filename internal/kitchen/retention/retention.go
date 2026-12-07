// Package retention protects continuing kitchen conversations and their local work.
package retention

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// Week is the full workspace retention interval after final conversation work.
const Week = 7 * 24 * time.Hour

// ErrHeld means retention, local inspection or owner permission prevents removal.
var ErrHeld = errors.New("kitchen cleanup is held")

// ErrValidation reports an invalid owner retention action.
var ErrValidation = errors.New("invalid kitchen retention action")

// Status exposes retention eligibility and actionable cleanup evidence.
type Status struct {
	State             string        `json:"state"`
	Reason            string        `json:"reason"`
	EligibleAt        *time.Time    `json:"eligible_at,omitempty"`
	FinalTurn         state.EventID `json:"final_turn,omitempty"`
	Inspection        state.EventID `json:"inspection,omitempty"`
	Unresolved        int           `json:"unresolved"`
	LocalState        string        `json:"local_state"`
	TranscriptThrough int64         `json:"transcript_through"`
	Notice            string        `json:"notice"`
}

// Change is an explicit dismissal, inspection-specific discard permission or repair request.
type Change struct {
	Operation  string        `json:"operation"`
	Action     string        `json:"action"`
	Inspection state.EventID `json:"inspection,omitempty"`
}

// FollowUp is an explicit new linked request, never native recovery.
type FollowUp struct {
	Operation state.OperationID `json:"operation"`
	Kitchen   state.KitchenID   `json:"kitchen"`
	Text      string            `json:"text"`
}

// Cleaner holds local invocation ownership throughout inspection and authorized removal.
type Cleaner interface {
	Cleanup(context.Context, state.OrderID, func(workspace.Inspection, func(bool) error) error) error
}

// Gateway connects the local invocation lock to server retention authorization.
type Gateway interface {
	Cleanup(context.Context, state.OrderID, Cleaner) (Status, error)
}

// Server applies retention policy to durable evidence using an injectable clock.
type Server struct {
	Store *state.Store
	Now   func() time.Time
}

func (s Server) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func eventID(id state.OrderID, op string) state.EventID {
	return state.EventID(fmt.Sprintf("retention:%x", sha256.Sum256([]byte(string(id)+":"+op))))
}

func derive(entries []state.Entry) Status {
	out := Status{State: "retained", Reason: "Orders without PRs remain until dismissed.", LocalState: "retained-or-unknown",
		Notice: "Server conversation and timestamped PR facts remain available. Missing local disk leaves only the uploaded transcript prefix; native sessions, unpublished work and unuploaded conversation are unavailable. A follow-up after removal or loss is an explicit linked new order."}
	pulls := map[string]state.PullRequestFact{}
	var boundary int64
	var anchor time.Time
	var dismissal time.Time
	var dismissalSeq int64
	var finalSeq int64
	var finalAt time.Time
	var pendingSeq int64
	retired := map[state.EventID]bool{}
	retryInputs := map[state.EventID]bool{}
	aliases := map[state.EventID]state.EventID{}
	active := map[string]bool{}
	inputs := map[state.EventID]int64{}
	settled := map[state.EventID]bool{}
	completed := map[string]bool{}
	receipts := map[state.EventID]string{}
	for _, e := range entries {
		event := e.Event
		if event.Message != nil || (event.Observation != nil && event.Observation.Kind == state.TurnEnded) {
			out.TranscriptThrough = e.Sequence
		}
		if event.Wake != nil || (event.Message != nil && event.Message.Author == state.Owner) {
			inputs[event.ID] = e.Sequence
			if event.Wake != nil && event.Wake.Message != "" {
				aliases[event.ID] = event.Wake.Message
			}
			if event.Wake != nil && event.Wake.RetrySchedule != "" {
				retryInputs[event.ID] = true
			}
		}
		if r := event.Receipt; r != nil && (r.Stage == state.ResendAuthorized || r.Stage == state.ProvenNotSubmitted && retryInputs[r.Event]) {
			retired[r.Event] = true
		}
		if r := event.Receipt; r != nil && r.Stage == state.Submitted {
			settled[r.Event] = true
			receipts[r.Event] = r.Invocation
		}
		if ob := event.Observation; ob != nil {
			if ob.Kind == state.TurnStarted {
				active[ob.Invocation] = true
			}
			if ob.Kind == state.TurnEnded {
				delete(active, ob.Invocation)
				completed[ob.Invocation] = true
				finalSeq = e.Sequence
				if event.At.After(finalAt) {
					finalAt = event.At
					out.FinalTurn = event.ID
				}
			}
			if p := ob.PullRequest; p != nil && (ob.Kind == "kitchen-pr-association" || ob.Kind == "kitchen-pr-observed") {
				key := fmt.Sprintf("%s#%d", strings.ToLower(p.Repository), p.Number)
				old, found := pulls[key]
				pulls[key] = *p
				if !found || old.State != p.State || old.Detached != p.Detached || old.Confirmed != p.Confirmed || old.Uncertainty != p.Uncertainty {
					boundary = e.Sequence
					anchor = event.At
				}
			}
		}
		if r := event.Retention; r != nil {
			switch r.Kind {
			case "dismissed":
				dismissal = event.At
				dismissalSeq = e.Sequence
			case "inspection":
				out.Inspection = event.ID
			case "deferred", "permission-required":
				out.State = r.Kind
				out.Reason = r.Reason
			case "repair":
				out.State = "retained"
				out.Reason = "Cleanup inspection requested."
			case "removal-intent", "cleanup-interrupted":
				out.State = "removing"
				out.LocalState = "removal-uncertain"
				out.Reason = "Removal began; reconcile the durable removal intent before retrying."
			case "removed":
				out.State = "removed"
				out.LocalState = "removed"
				out.Reason = "Workspace removed; conversation remains available."
			case "local-state":
				if out.LocalState != "removed" && (r.LocalState == "unavailable" || out.LocalState != "removal-uncertain") {
					out.LocalState = r.LocalState
				}
			}
		}
	}
	count := 0
	for _, p := range pulls {
		if p.Detached {
			continue
		}
		count++
		if !p.Confirmed || p.Uncertainty != "" || (p.State != "closed" && p.State != "merged") {
			out.Unresolved++
		}
	}
	if out.LocalState == "removed" {
		out.State = "removed"
		out.Reason = "Workspace removed; conversation remains available."
		return out
	}
	if out.LocalState == "unavailable" {
		out.State = "unavailable"
		out.Reason = "Local disk or workspace is unavailable. Only the server transcript prefix and observed PR facts remain."
		return out
	}
	if out.Unresolved > 0 {
		out.State = "retained"
		out.Reason = "Every associated PR must resolve with inspectable evidence."
		return out
	}
	if count == 0 {
		if dismissal.IsZero() {
			out.State = "retained"
			return out
		}
		boundary = dismissalSeq
		anchor = dismissal
	} else if finalSeq <= boundary || finalAt.Before(anchor) {
		out.State = "waiting-final-turn"
		out.Reason = "Resolution news and final conversation work must finish before retention."
		return out
	}
	for id, seq := range inputs {
		if retired[id] || aliases[id] != "" && settled[id] && settled[aliases[id]] {
			continue
		}
		if seq > pendingSeq {
			pendingSeq = seq
		}
		if !settled[id] || (receipts[id] != "" && !completed[receipts[id]]) || (receipts[id] == "" && seq >= finalSeq) {
			out.State = "waiting-final-turn"
			out.Reason = "Accepted input still needs its final conversation turn."
			return out
		}
	}
	if len(active) > 0 || pendingSeq >= finalSeq && pendingSeq > boundary {
		out.State = "waiting-final-turn"
		out.Reason = "A wake or running turn retains the same chef until its final turn."
		return out
	}
	if finalSeq > boundary && finalAt.After(anchor) {
		anchor = finalAt
	}
	due := anchor.Add(Week)
	out.EligibleAt = &due
	if out.LocalState == "removal-uncertain" {
		out.State = "removing"
	} else if out.State != "deferred" && out.State != "permission-required" {
		out.State = "retaining"
		out.Reason = "Workspace retained for seven days after final conversation work."
	}
	return out
}

// View keeps retained conversation accessible independently of cleanup state.
func (s Server) View(ctx context.Context, id state.OrderID) (Status, error) {
	if _, err := s.Store.Order(ctx, id); err != nil {
		return Status{}, err
	}
	entries, err := s.Store.Entries(ctx, id, 0)
	if err != nil {
		return Status{}, err
	}
	return derive(entries), nil
}

// Change records owner intent without bypassing clone or process inspection.
func (s Server) Change(ctx context.Context, id state.OrderID, change Change) (Status, error) {
	if strings.TrimSpace(change.Operation) == "" {
		return Status{}, ErrValidation
	}
	switch change.Action {
	case "dismiss", "allow-unpublished", "repair":
	default:
		return Status{}, ErrValidation
	}
	err := s.Store.WithOrder(ctx, id, func(l *state.LockedOrder) error {
		entries, err := l.Entries()
		if err != nil {
			return err
		}
		event := state.Event{ID: eventID(id, change.Operation)}
		for _, e := range entries {
			if e.Event.ID == event.ID {
				if e.Event.Retention == nil || e.Event.Retention.Reason != change.Action || e.Event.Retention.Target != change.Inspection {
					return state.ErrConflict
				}
				return nil
			}
		}
		r := &state.Retention{Reason: change.Action, Target: change.Inspection}
		switch change.Action {
		case "dismiss":
			r.Kind = "dismissed"
		case "repair":
			r.Kind = "repair"
		case "allow-unpublished":
			r.Kind = "unpublished-permission"
			found := false
			for _, e := range entries {
				if e.Event.ID == change.Inspection && e.Event.Retention != nil && e.Event.Retention.Kind == "inspection" {
					r.Inspection = e.Event.Retention.Inspection
					found = true
				}
			}
			if !found {
				return ErrValidation
			}
		}
		event.At = s.now()
		event.Retention = r
		_, err = l.Append(event)
		return err
	})
	if err != nil {
		return Status{}, err
	}
	return s.View(ctx, id)
}

// FollowUp creates a retryable explicit linked order after removal or local loss.
func (s Server) FollowUp(ctx context.Context, id state.OrderID, input FollowUp) (state.Order, error) {
	old, err := s.Store.Order(ctx, id)
	if err != nil {
		return state.Order{}, err
	}
	status, err := s.View(ctx, id)
	if err != nil {
		return state.Order{}, err
	}
	reason := state.FollowUp
	if status.LocalState == "unavailable" {
		reason = state.LostMachine
	} else if status.LocalState != "removed" {
		return state.Order{}, ErrHeld
	}
	request := state.Request{Text: input.Text, Projects: old.Request.Projects, Parent: &state.OrderLink{Order: id, Reason: reason}}
	return s.Store.CreateOrder(ctx, input.Operation, input.Kitchen, request)
}
