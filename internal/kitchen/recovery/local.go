package recovery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

type deliveryRecord struct {
	Items             []item
	Outbox            []state.Event
	QuiescentAttempt  string
	QuiescentEvidence string
}

type item struct {
	Envelope     string
	Event        state.EventID
	Conversation state.ConversationID
	Before       string
	Invocation   string
	Stage        state.DeliveryStage
	InFlight     bool
}

// Local persists the envelope-to-invocation link before consulting admission or invoking a CLI.
type Local struct {
	Directory          string
	Runtime            *kr.Runtime
	Journal            *transport.Journal
	Gateway            control.Gateway
	Readiness          func(context.Context, state.OrderID) (control.Readiness, error)
	ReconcileAdmission func(context.Context, control.Reconciliation) error
	Now                func() time.Time
}

func (l Local) now() time.Time {
	if l.Now != nil {
		return l.Now().UTC()
	}
	return time.Now().UTC()
}

func receipt(r *deliveryRecord, i item, stage state.DeliveryStage, evidence string, at time.Time) {
	name := fmt.Sprintf("%s:%d", i.Envelope, len(r.Outbox))
	r.Outbox = append(r.Outbox, state.Event{ID: state.EventID("submission:" + name), At: at,
		Receipt: &state.ClientReceipt{Invocation: i.Invocation, Event: i.Event, Conversation: i.Conversation, Stage: stage, Evidence: evidence},
	})
}

func settleReplacementInputs(r *deliveryRecord, record kr.Record, at time.Time) {
	for n := range r.Items {
		i := &r.Items[n]
		if i.Stage != state.ProvenNotSubmitted || i.InFlight {
			continue
		}
		for position, original := range record.Originals {
			if !original.PendingInputIncluded || original.Attempt != i.Invocation || original.Conversation != i.Conversation {
				continue
			}
			destination := record.Conversation
			if position+1 < len(record.Originals) {
				destination = record.Originals[position+1].Conversation
			}
			for _, attempt := range append(append([]kr.Attempt{}, record.History...), record.Attempt) {
				if attempt.Mode != "start" || attempt.Conversation != destination || attempt.Submission.Acceptance == kr.NotStarted {
					continue
				}
				i.Invocation, i.Conversation = attempt.ID, destination
				i.Stage = state.SubmissionUncertain
				if attempt.Submission.Acceptance == kr.Accepted {
					i.Stage = state.Submitted
				}
				receipt(r, *i, i.Stage, "Pending owner input included in the owner-chosen replacement launch: "+attempt.Submission.Evidence, at)
				break
			}
		}
	}
}

func availability(r *deliveryRecord, id state.OrderID, status, reason string, at time.Time) {
	previous := ""
	for _, e := range r.Outbox {
		if e.Retention != nil && e.Retention.Kind == "local-state" {
			previous = e.Retention.LocalState
		}
	}
	if previous == status || (previous == "" && status == "retained") {
		return
	}
	event := state.Event{ID: identity(id, "local-state", fmt.Sprintf("%d-%s", len(r.Outbox), status)), At: at, Retention: &state.Retention{Kind: "local-state", LocalState: status, Reason: reason}}
	r.Outbox = append(r.Outbox, event)
}

func (l Local) flush(ctx context.Context, id state.OrderID, r deliveryRecord) error {
	for _, e := range r.Outbox {
		if err := l.Journal.Buffer(ctx, transport.Upload{Order: id, Event: e}); err != nil {
			return err
		}
	}
	return l.Runtime.Flush(ctx, id)
}

func (l Local) received(ctx context.Context, envelope transport.Envelope) error {
	stored, err := l.Journal.Envelope(ctx, envelope.ID)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(stored, envelope) {
		return state.ErrConflict
	}
	return nil
}

// Deliver queues input during active work and uses native continuation only after fresh reconciliation.
// A wake referencing a message follows that message's receipt instead of submitting the same text twice.
func (l Local) Deliver(ctx context.Context, envelope transport.Envelope, backend kr.Backend) error {
	if envelope.Entry == nil {
		return ErrValidation
	}
	event := envelope.Entry.Event
	var conversation state.ConversationID
	var text string
	if event.Message != nil && event.Message.Author == state.Owner {
		conversation, text = event.Message.Conversation, event.Message.Text
	} else if event.Wake != nil {
		conversation, text = event.Wake.Conversation, event.Wake.Reason
	} else {
		return ErrValidation
	}
	if err := l.received(ctx, envelope); err != nil {
		return err
	}
	f, err := localstate.TryOpen(l.Directory, "delivery:"+string(envelope.Order))
	if err != nil {
		return err
	}
	defer f.Close()
	var r deliveryRecord
	if err := f.Load(&r); err != nil {
		return err
	}
	index := -1
	for n, i := range r.Items {
		if i.Envelope == envelope.ID {
			index = n
		}
	}
	record, err := l.Runtime.Read(envelope.Order)
	if err != nil {
		return err
	}
	settleReplacementInputs(&r, record, l.now())
	if err := f.Save(r); err != nil {
		return err
	}
	if index >= 0 {
		i := r.Items[index]
		if err := l.flush(ctx, envelope.Order, r); err != nil {
			return err
		}
		if i.Stage == state.Submitted || i.Stage == state.ResendAuthorized {
			return l.Journal.MarkHandled(ctx, envelope.ID)
		}
		if i.InFlight || i.Stage == state.SubmissionUncertain {
			return ErrHeld
		}
	}
	if record.Conversation != conversation {
		if index >= 0 && r.Items[index].Stage != "" && r.Items[index].Stage != state.ProvenNotSubmitted {
			return ErrHeld
		}
		for _, original := range record.Originals {
			if original.Conversation == conversation {
				conversation = record.Conversation
				break
			}
		}
	}
	if record.Conversation != conversation || record.Phase != kr.Quiet || record.Attempt.Submission.Acceptance == kr.Unknown {
		return ErrHeld
	}
	if event.Wake != nil && event.Wake.Message != "" {
		for _, i := range r.Items {
			if i.Event == event.Wake.Message && i.Stage == state.Submitted {
				linked := item{Envelope: envelope.ID, Event: event.ID, Conversation: i.Conversation, Stage: state.Submitted}
				r.Items = append(r.Items, linked)
				receipt(&r, linked, state.Submitted, "Referenced message was submitted to this conversation", l.now())
				if err := f.Save(r); err != nil {
					return err
				}
				if err := l.flush(ctx, envelope.Order, r); err != nil {
					return err
				}
				return l.Journal.MarkHandled(ctx, envelope.ID)
			}
		}
		return ErrHeld
	}
	if l.Gateway == nil || l.Readiness == nil {
		return ErrHeld
	}
	if index < 0 {
		index = len(r.Items)
		r.Items = append(r.Items, item{Envelope: envelope.ID, Event: event.ID, Conversation: conversation})
	}
	r.Items[index].Conversation = conversation
	r.Items[index].Before, r.Items[index].InFlight = record.Attempt.ID, true
	r.Items[index].Invocation = ""
	if err := f.Save(r); err != nil {
		return err
	}
	readiness, err := l.Readiness(ctx, envelope.Order)
	if err != nil {
		r.Items[index].InFlight = false
		return errors.Join(err, f.Save(r))
	}
	if !readiness.Reconciled {
		r.Items[index].InFlight = false
		return errors.Join(ErrHeld, f.Save(r))
	}
	retrySchedule := ""
	if event.Wake != nil {
		retrySchedule = event.Wake.RetrySchedule
	}
	obsolete := false
	result, runErr := l.Runtime.ResumeAdmitted(ctx, envelope.Order, text, backend, func(ctx context.Context, order state.OrderID, attempt string) error {
		r.Items[index].Invocation = attempt
		if err := f.Save(r); err != nil {
			return err
		}
		grant, err := l.Gateway.Admit(ctx, control.AdmissionRequest{Order: order, Invocation: attempt, Readiness: readiness, RetrySchedule: retrySchedule})
		if err != nil {
			return err
		}
		if !grant.Allowed {
			obsolete = grant.Obsolete
			return control.ErrHeld
		}
		return nil
	})
	i := &r.Items[index]
	i.InFlight = false
	if obsolete {
		i.Stage = state.ProvenNotSubmitted
		receipt(&r, *i, i.Stage, "Provider retry schedule superseded; no CLI input was submitted", l.now())
		if err := f.Save(r); err != nil {
			return err
		}
		if err := l.flush(ctx, envelope.Order, r); err != nil {
			return err
		}
		return l.Journal.MarkHandled(ctx, envelope.ID)
	}
	switch result.Acceptance {
	case kr.Accepted:
		i.Stage = state.Submitted
	case kr.NotStarted:
		i.Stage = state.ProvenNotSubmitted
	default:
		i.Stage = state.SubmissionUncertain
	}
	evidence := result.Evidence
	if evidence == "" {
		evidence = "CLI submission outcome requires reconciliation"
	}
	receipt(&r, *i, i.Stage, evidence, l.now())
	if result.Acceptance == kr.NotStarted && result.ResumeUnavailable && i.Invocation != "" {
		r.Outbox = append(r.Outbox, state.Event{ID: state.EventID(i.Invocation + ":" + unavailable), At: l.now(), Observation: &state.ExecutionObservation{
			Invocation: i.Invocation, Conversation: conversation, Kind: unavailable, Text: result.Evidence,
			Source: state.Provenance{Source: "local-recovery", ObservedAt: l.now()},
		}})
	}
	if err := f.Save(r); err != nil {
		return err
	}
	if err := l.flush(ctx, envelope.Order, r); err != nil {
		return err
	}
	if i.Invocation != "" {
		current, err := l.Runtime.Read(envelope.Order)
		if err != nil {
			return err
		}
		if current.Attempt.ID != i.Invocation && result.Acceptance == kr.NotStarted && l.ReconcileAdmission != nil {
			if err := l.ReconcileAdmission(ctx, control.Reconciliation{Order: envelope.Order, Invocation: i.Invocation, Acceptance: string(kr.NotStarted), Status: "quiet", Evidence: evidence}); err != nil {
				return err
			}
		}
		if current.Attempt.ID == i.Invocation {
			if err := l.Gateway.Complete(ctx, control.Outcome{Order: envelope.Order, Invocation: i.Invocation, Acceptance: string(result.Acceptance), Evidence: evidence}); err != nil {
				return err
			}
		}
	}
	if i.Stage == state.Submitted {
		return l.Journal.MarkHandled(ctx, envelope.ID)
	}
	return runErr
}

// ApplyChoice consumes explicit server-authorized resend or replacement decisions without launching work.
func (l Local) ApplyChoice(ctx context.Context, envelope transport.Envelope) error {
	if envelope.Entry == nil || envelope.Entry.Event.Control == nil {
		return ErrValidation
	}
	if err := l.received(ctx, envelope); err != nil {
		return err
	}
	command := envelope.Entry.Event.Control
	if command.Stage != "requested" || (command.Kind != resend && command.Kind != replacement) {
		return ErrValidation
	}
	f, err := localstate.TryOpen(l.Directory, "delivery:"+string(envelope.Order))
	if err != nil {
		return err
	}
	defer f.Close()
	var r deliveryRecord
	if err := f.Load(&r); err != nil {
		return err
	}
	if command.Kind == replacement {
		if err := l.Runtime.SelectReplacement(envelope.Order, command.Invocation, command.Conversation, command.Target); err != nil {
			return err
		}
	} else {
		found := false
		for n := range r.Items {
			if r.Items[n].Event == command.Target {
				found = true
				current, err := l.Runtime.Read(envelope.Order)
				if err != nil {
					return err
				}
				if r.Items[n].Stage == state.ResendAuthorized {
					continue
				}
				authorized := false
				for _, a := range current.Resends {
					if a.Attempt == r.Items[n].Invocation && a.Choice == envelope.Entry.Event.ID {
						authorized = true
					}
				}
				if current.Attempt.Submission.Acceptance == kr.Unknown {
					if r.QuiescentAttempt != current.Attempt.ID || r.QuiescentEvidence == "" || current.Attempt.ID != r.Items[n].Invocation || command.Invocation != current.Attempt.ID {
						return ErrHeld
					}
					if err := l.Runtime.AuthorizeResend(envelope.Order, current.Attempt.ID, envelope.Entry.Event.ID); err != nil {
						return err
					}
					authorized = true
				}
				if authorized {
					if l.ReconcileAdmission == nil {
						return ErrHeld
					}
					evidence := "Owner explicitly chose resend after local session, process and side-effect reconciliation; original acceptance remains unknown"
					if err := l.ReconcileAdmission(ctx, control.Reconciliation{Order: envelope.Order, Invocation: r.Items[n].Invocation, Acceptance: string(kr.Unknown), Status: "quiet", Evidence: evidence, OwnerChoice: envelope.Entry.Event.ID}); err != nil {
						return err
					}
				}
				r.Items[n].Stage, r.Items[n].InFlight = state.ResendAuthorized, false
				if err := l.Journal.MarkHandled(ctx, r.Items[n].Envelope); err != nil {
					return err
				}
			}
		}
		if !found {
			return ErrHeld
		}
	}
	if err := f.Save(r); err != nil {
		return err
	}
	return l.Journal.MarkHandled(ctx, envelope.ID)
}

// Report contains externally established session facts and reconciled git/PR observations.
type Report struct {
	At          time.Time
	Submission  kr.Submission
	Phase       kr.Phase
	SideEffects []state.Event
	Evidence    string
}

// Inspector must inspect retained process/session and git/PR evidence without executing new work.
type Inspector func(context.Context, kr.Record) (Report, error)

// Reconcile flushes local evidence and settles interrupted delivery before enabling later admission.
// A missing or uncertain report preserves the hold; silence never proves cessation.
func (l Local) Reconcile(ctx context.Context, id state.OrderID, inspect Inspector) error {
	if inspect == nil || l.ReconcileAdmission == nil {
		return ErrHeld
	}
	f, err := localstate.TryOpen(l.Directory, "delivery:"+string(id))
	if err != nil {
		return err
	}
	defer f.Close()
	var r deliveryRecord
	if err := f.Load(&r); err != nil {
		return err
	}
	if err := l.Runtime.RecoverAdmission(id); err != nil && !errors.Is(err, state.ErrNotFound) {
		return err
	}
	record, err := l.Runtime.Read(id)
	if errors.Is(err, state.ErrNotFound) {
		executions, readErr := l.Journal.Executions(ctx)
		if readErr != nil {
			return readErr
		}
		for _, e := range executions {
			if e.Execution.Order == id {
				availability(&r, id, "unavailable", "Retained execution bookkeeping is missing; local state cannot be resumed from server conversation alone", l.now())
				if saveErr := f.Save(r); saveErr != nil {
					return saveErr
				}
				return errors.Join(ErrLocalUnavailable, l.flush(ctx, id, r))
			}
		}
	}
	if err != nil {
		return err
	}
	settleReplacementInputs(&r, record, l.now())
	if err := f.Save(r); err != nil {
		return err
	}
	if err := l.flush(ctx, id, r); err != nil {
		return err
	}
	report, err := inspect(ctx, record)
	if errors.Is(err, ErrLocalUnavailable) {
		availability(&r, id, "unavailable", "Retained directory is unavailable. Native sessions, unpublished work and unuploaded transcript cannot be reconstructed from server history; choose a linked new order after confirming irrecoverable loss.", l.now())
		if saveErr := f.Save(r); saveErr != nil {
			return saveErr
		}
		return errors.Join(err, l.flush(ctx, id, r))
	}
	if err != nil {
		return err
	}
	availability(&r, id, "retained", "Local directory and clone inspection succeeded; submission and process certainty remain separate", l.now())
	if report.At.IsZero() || report.Evidence == "" {
		return ErrHeld
	}
	for _, e := range report.SideEffects {
		if err := l.Journal.Buffer(ctx, transport.Upload{Order: id, Event: e}); err != nil {
			return err
		}
	}
	orphan := false
	if a := record.UnsubmittedAdmission; a != nil {
		if err := l.ReconcileAdmission(ctx, control.Reconciliation{Order: id, Invocation: a.ID, Status: "quiet", Acceptance: string(kr.NotStarted), Evidence: a.Submission.Evidence}); err != nil {
			return err
		}
		orphan = a.At.After(record.Attempt.At)
	}
	for _, i := range r.Items {
		if i.InFlight && i.Invocation != "" && i.Invocation != record.Attempt.ID && record.Attempt.ID == i.Before {
			if err := l.ReconcileAdmission(ctx, control.Reconciliation{Order: id, Invocation: i.Invocation, Status: "quiet", Acceptance: string(kr.NotStarted), Evidence: "Dispatch did not pass its durable pre-invocation boundary"}); err != nil {
				return err
			}
			orphan = true
		}
	}
	if report.Phase == kr.Quiet {
		r.QuiescentAttempt, r.QuiescentEvidence = record.Attempt.ID, report.Evidence
	} else {
		r.QuiescentAttempt, r.QuiescentEvidence = "", ""
	}
	if err := f.Save(r); err != nil {
		return err
	}
	if record.Attempt.ID != "" {
		if err := l.Runtime.Reconcile(id, record.Attempt.ID, report.Submission, report.Phase, report.At); err != nil {
			return err
		}
		status := "uncertain"
		if report.Phase == kr.Running {
			status = "active"
		}
		if report.Phase == kr.Quiet || report.Phase == kr.Prepared {
			status = "quiet"
		}
		if !orphan {
			if err := l.ReconcileAdmission(ctx, control.Reconciliation{Order: id, Invocation: record.Attempt.ID, Status: status, Acceptance: string(report.Submission.Acceptance), Evidence: report.Evidence}); err != nil {
				return err
			}
		}
	}
	held := report.Submission.Acceptance == kr.Unknown || report.Phase == kr.Uncertain
	for n := range r.Items {
		i := &r.Items[n]
		if !i.InFlight && i.Stage != state.SubmissionUncertain {
			continue
		}
		stage, evidence := state.SubmissionUncertain, "Submission cannot be proven; owner chooses whether to resend"
		if i.Invocation != "" && i.Invocation == record.Attempt.ID {
			switch report.Submission.Acceptance {
			case kr.Accepted:
				stage, evidence = state.Submitted, report.Submission.Evidence
			case kr.NotStarted:
				stage, evidence = state.ProvenNotSubmitted, report.Submission.Evidence
			}
		} else if i.InFlight && record.Attempt.ID == i.Before {
			stage, evidence = state.ProvenNotSubmitted, "Dispatch did not pass its durable pre-invocation boundary"
			if i.Invocation != "" {
				if err := l.ReconcileAdmission(ctx, control.Reconciliation{Order: id, Invocation: i.Invocation, Status: "quiet", Acceptance: string(kr.NotStarted), Evidence: evidence}); err != nil {
					return err
				}
			}
		}
		changed := i.InFlight || i.Stage != stage
		i.InFlight, i.Stage = false, stage
		if changed {
			receipt(&r, *i, stage, evidence, report.At)
		}
		if stage == state.SubmissionUncertain {
			held = true
		}
	}
	if err := f.Save(r); err != nil {
		return err
	}
	if err := l.flush(ctx, id, r); err != nil {
		return err
	}
	if held {
		return fmt.Errorf("%w: submission or process state remains uncertain", ErrHeld)
	}
	return nil
}

// SessionInspector connects native output recovery to durable runtime observation without uploading session files.
func (l Local) SessionInspector(backend kr.Recoverer) func(context.Context, kr.Record) (kr.Submission, kr.Phase, error) {
	return func(ctx context.Context, record kr.Record) (kr.Submission, kr.Phase, error) {
		return backend.Recover(ctx, record, func(o kr.Observation) error { return l.Runtime.Observe(record.Order, record.Attempt.ID, o) })
	}
}
