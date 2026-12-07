package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

// Server retains owner inputs and choices independently of connectivity.
type Server struct {
	Directory string
	Store     *state.Store
	Transport *transport.Server
	Now       func() time.Time
}

func identity(order state.OrderID, operation, suffix string) state.EventID {
	return state.EventID(fmt.Sprintf("recovery:%x:%s", sha256.Sum256([]byte(string(order)+":"+operation)), suffix))
}

func (s Server) append(ctx context.Context, order state.OrderID, event state.Event) (state.Entry, error) {
	entries, err := s.Store.Entries(ctx, order, 0)
	if err != nil {
		return state.Entry{}, err
	}
	for _, e := range entries {
		if e.Event.ID == event.ID {
			event.At = e.Event.At
			if !reflect.DeepEqual(e.Event, event) {
				return state.Entry{}, state.ErrConflict
			}
			return e, nil
		}
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	event.At = now().UTC()
	return s.Store.Append(ctx, order, event)
}

// Accept persists an ordinary input before attempting transport delivery.
func (s Server) Accept(ctx context.Context, id state.OrderID, input Input) (Result, error) {
	if input.Operation == "" || input.Conversation == "" || strings.TrimSpace(input.Text) == "" || (input.Kind != "message" && input.Kind != "wake") {
		return Result{}, ErrValidation
	}
	lock, err := localstate.Open(s.Directory, "owner:"+string(id))
	if err != nil {
		return Result{}, err
	}
	defer lock.Close()
	event := state.Event{ID: identity(id, input.Operation, "input")}
	if input.Kind == "message" {
		event.Message = &state.Message{Conversation: input.Conversation, Author: state.Owner, Text: input.Text}
	} else {
		event.Wake = &state.Wake{Conversation: input.Conversation, Reason: input.Text}
	}
	view, err := s.Store.View(ctx, id)
	if err != nil {
		return Result{}, err
	}
	prior, err := s.Store.Entries(ctx, id, 0)
	if err != nil {
		return Result{}, err
	}
	retry := false
	for _, e := range prior {
		if e.Event.ID == event.ID {
			retry = true
		}
	}
	if !retry && view.Conversations[len(view.Conversations)-1].ID != input.Conversation {
		return Result{}, ErrHeld
	}
	entry, err := s.append(ctx, id, event)
	return Result{Entry: entry}, err
}

// View derives delivery stages from evidence while retaining their individual timestamps.
func (s Server) View(ctx context.Context, id state.OrderID) (Status, error) {
	view, err := s.Store.View(ctx, id)
	if err != nil {
		return Status{}, err
	}
	entries, err := s.Store.Entries(ctx, id, 0)
	if err != nil {
		return Status{}, err
	}
	out := Status{Deliveries: []Delivery{}, ReplacementOffers: []state.Entry{}, LocalState: "retained-or-unknown",
		Notice: "Disconnected activity is unknown. Lost local disk cannot recover native sessions, unpublished work or unuploaded conversation. After removal or irrecoverable machine loss, explicitly create a linked new order; the server retains only uploaded conversation and observed PR facts."}
	positions := map[state.EventID]int{}
	for _, e := range entries {
		event := e.Event
		conversation := state.ConversationID("")
		if event.Message != nil && event.Message.Author == state.Owner {
			conversation = event.Message.Conversation
		}
		if event.Wake != nil {
			conversation = event.Wake.Conversation
		}
		if conversation != "" {
			positions[event.ID] = len(out.Deliveries)
			out.Deliveries = append(out.Deliveries, Delivery{Event: event.ID, Conversation: conversation, AcceptedAt: e.AcceptedAt, Stage: "accepted"})
		}
		if r := event.Receipt; r != nil {
			i, ok := positions[r.Event]
			if !ok {
				continue
			}
			d := &out.Deliveries[i]
			at := event.At
			switch r.Stage {
			case state.ReceivedLocally:
				if d.ReceivedAt == nil {
					d.ReceivedAt = &at
				}
				if d.Stage != "accepted" {
					continue
				}
			case state.Submitted:
				if d.SubmittedAt == nil {
					d.SubmittedAt = &at
				}
			case state.SubmissionUncertain:
				d.UncertainAt = &at
				if d.Stage == string(state.Submitted) || d.Stage == string(state.ResendAuthorized) {
					continue
				}
			}
			if r.Stage != state.ReceivedLocally && r.Stage != state.ResendAuthorized {
				d.DestinationConversation = r.Conversation
			}
			d.Stage, d.Evidence = string(r.Stage), r.Evidence
		}
		if o := event.Observation; o != nil && o.Kind == unavailable {
			replaced := false
			for _, c := range view.Conversations {
				if c.Evidence == event.ID {
					replaced = true
				}
			}
			if !replaced {
				out.ReplacementOffers = append(out.ReplacementOffers, e)
			}
		}
		if event.Retention != nil && event.Retention.LocalState != "" {
			out.LocalState = event.Retention.LocalState
		}
	}
	return out, nil
}

// Choose never treats an owner resend as proof that the original reached the CLI.
func (s Server) Choose(ctx context.Context, id state.OrderID, choice Choice) (Result, error) {
	if choice.Operation == "" || choice.Target == "" || (choice.Action != "resend" && choice.Action != "replace") {
		return Result{}, ErrValidation
	}
	lock, err := localstate.Open(s.Directory, "owner:"+string(id))
	if err != nil {
		return Result{}, err
	}
	defer lock.Close()
	entries, err := s.Store.Entries(ctx, id, 0)
	if err != nil {
		return Result{}, err
	}
	var target state.Entry
	for _, e := range entries {
		if e.Event.ID == choice.Target {
			target = e
		}
	}
	if target.Event.ID == "" {
		return Result{}, state.ErrNotFound
	}
	command := state.Event{ID: identity(id, choice.Operation, "choice"), Control: &state.Control{
		Kind: resend, Stage: "requested", Target: choice.Target,
	}}
	if choice.Action == "replace" {
		command.Control.Kind = replacement
	} else {
		for _, e := range entries {
			if e.Event.Receipt != nil && e.Event.Receipt.Event == choice.Target && e.Event.Receipt.Invocation != "" {
				command.Control.Invocation = e.Event.Receipt.Invocation
			}
		}
	}
	for _, e := range entries {
		if e.Event.ID == command.ID {
			command.At = e.Event.At
			command.Control.Conversation = e.Event.Control.Conversation
			command.Control.Invocation = e.Event.Control.Invocation
			if choice.Action == "replace" && target.Event.Observation != nil {
				command.Control.Invocation = target.Event.Observation.Invocation
			}
			if !reflect.DeepEqual(command, e.Event) {
				return Result{}, state.ErrConflict
			}
			result := Result{Entry: e}
			if choice.Action == "replace" {
				view, err := s.Store.View(ctx, id)
				if err != nil {
					return Result{}, err
				}
				for _, c := range view.Conversations {
					if c.ID == e.Event.Control.Conversation {
						result.Conversation = &c
					}
				}
			}
			if choice.Action == "resend" {
				for _, candidate := range entries {
					if candidate.Event.ID == identity(id, choice.Operation, "resent") {
						result.Entry = candidate
					}
				}
			}
			return result, nil
		}
	}
	input, err := json.Marshal(choice)
	if err != nil {
		return Result{}, err
	}
	pinID := state.OperationID(identity(id, string(choice.Target), "owner-choice"))
	_, err = s.Store.Submission(ctx, pinID, input)
	pinned := err == nil
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return Result{}, err
	}
	if choice.Action == "resend" {
		status, err := s.View(ctx, id)
		if err != nil {
			return Result{}, err
		}
		uncertain := false
		for _, d := range status.Deliveries {
			if d.Event == choice.Target && d.Stage == string(state.SubmissionUncertain) {
				uncertain = true
			}
		}
		if pinned {
			uncertain = true
		}
		if !uncertain {
			return Result{}, ErrHeld
		}
		if err := s.Store.PinSubmission(ctx, pinID, input, input); err != nil {
			return Result{}, err
		}
		original := target.Event
		if original.Message == nil && original.Wake == nil {
			return Result{}, ErrValidation
		}
		entry, err := s.append(ctx, id, state.Event{ID: identity(id, choice.Operation, "resent"), Message: original.Message, Wake: original.Wake})
		if err != nil {
			return Result{}, err
		}
		conversation := state.ConversationID("")
		if original.Message != nil {
			conversation = original.Message.Conversation
		} else {
			conversation = original.Wake.Conversation
		}
		_, err = s.append(ctx, id, state.Event{ID: identity(id, choice.Operation, "resend-authorized"), Receipt: &state.ClientReceipt{
			Event: choice.Target, Conversation: conversation, Stage: state.ResendAuthorized, Evidence: "Owner explicitly authorized a new delivery; original submission remains unresolved",
		}})
		if err != nil {
			return Result{}, err
		}
		command.Control.Conversation = conversation
		_, err = s.append(ctx, id, command)
		if err != nil {
			return Result{}, err
		}
		return Result{Entry: entry}, nil
	}
	obs := target.Event.Observation
	if obs == nil || obs.Kind != unavailable || obs.Invocation == "" {
		return Result{}, ErrHeld
	}
	view, err := s.Store.View(ctx, id)
	if err != nil {
		return Result{}, err
	}
	for _, e := range entries {
		if e.Sequence > target.Sequence && e.Event.Observation != nil && e.Event.Observation.Kind == state.TurnStarted {
			return Result{}, ErrHeld
		}
	}
	latest := view.Conversations[len(view.Conversations)-1]
	if latest.ID != obs.Conversation && (!pinned || latest.Evidence != choice.Target || latest.Replaces != obs.Conversation) {
		return Result{}, ErrHeld
	}
	if err := s.Store.PinSubmission(ctx, pinID, input, input); err != nil {
		return Result{}, err
	}
	c, err := s.Store.ReplaceConversation(ctx, state.OperationID(string(command.ID)), id, obs.Conversation,
		"Owner-chosen replacement conversation using the same directory and prior transcript; native hidden state is not restored", choice.Target)
	if err != nil {
		return Result{}, err
	}
	command.Control.Conversation, command.Control.Invocation = c.ID, obs.Invocation
	entry, err := s.append(ctx, id, command)
	return Result{Entry: entry, Conversation: &c}, err
}

func (s Server) enqueue(ctx context.Context, entry state.Entry) error {
	order, err := s.Store.Order(ctx, entry.Order)
	if err != nil {
		return err
	}
	_, err = s.Transport.Enqueue(ctx, order.Kitchen, transport.Envelope{ID: "event:" + string(entry.Event.ID), Order: entry.Order, Entry: &entry})
	return err
}

// Pump repairs acceptance-to-transport interruptions before synchronization.
func (s Server) Pump(ctx context.Context, kitchen state.KitchenID) error {
	orders, err := s.Store.Orders(ctx, kitchen)
	if err != nil {
		return err
	}
	for _, order := range orders {
		entries, err := s.Store.Entries(ctx, order.ID, 0)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			e := entry.Event
			if (e.Message != nil && e.Message.Author == state.Owner) || e.Wake != nil || (e.Control != nil && (e.Control.Kind == resend || e.Control.Kind == replacement)) {
				if err := s.enqueue(ctx, entry); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
