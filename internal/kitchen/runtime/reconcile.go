package runtime

import (
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// Reconcile records the recovery controller's externally established submission and liveness facts.
// It never launches, replays input, chooses a replacement or derives quiet from mere silence.
func (r *Runtime) Reconcile(order state.OrderID, attempt string, submission Submission, phase Phase, at time.Time) error {
	if at.IsZero() || submission.Evidence == "" {
		return errors.New("reconciliation requires timestamped external evidence")
	}
	submission = normalize(submission)
	if (phase != Running && phase != Quiet && phase != Prepared && phase != Uncertain) ||
		(submission.Acceptance == Unknown && phase != Uncertain && phase != Quiet) ||
		(submission.Acceptance == NotStarted && phase != Prepared && phase != Quiet) ||
		(submission.Acceptance == Accepted && phase == Prepared) {
		return errors.New("reconciliation facts conflict")
	}
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.update(order, func(record *Record) error {
		if record.Attempt.ID != attempt || attempt == "" {
			return state.ErrConflict
		}
		if submission.Acceptance == NotStarted {
			if (record.Begun && phase != Quiet) || (!record.Begun && phase != Prepared) {
				return errors.New("no-start reconciliation must retain the existing lead state")
			}
			for _, event := range record.Events {
				if event.Attempt == attempt && (event.Observation.Kind == state.TurnStarted || event.Observation.Kind == state.TurnEnded || event.Observation.Kind == Narration) {
					return errors.New("observed agent work prevents a no-start claim")
				}
			}
		}
		record.Attempt.Submission = submission
		record.Phase = phase
		if submission.Acceptance == Accepted {
			record.Begun = true
		}
		if submission.Acceptance != NotStarted && submission.NativeSession != "" {
			record.NativeSession = submission.NativeSession
		}
		if submission.Process != nil {
			rememberProcess(record, *submission.Process)
		}
		name, err := localstate.Name()
		if err != nil {
			return err
		}
		o := Observation{ID: "reconciliation-" + name, At: at, Kind: "execution-reconciled", Text: submission.Evidence}
		upload := state.Event{ID: state.EventID(attempt + ":" + o.ID), At: at, Observation: &state.ExecutionObservation{
			Conversation: record.Conversation, Kind: o.Kind, Text: o.Text, Source: state.Provenance{Source: "local-recovery", ObservedAt: at},
		}}
		record.Events = append(record.Events, Event{Attempt: attempt, Observation: o, Upload: upload})
		return nil
	})
}
