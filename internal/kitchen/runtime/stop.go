package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// RequestStop persists a pending command even while dispatch is still in progress.
// Repetition retains its identity and never claims that receipt or signalling proves a stop.
func (r *Runtime) RequestStop(ctx context.Context, order state.OrderID, id string, backend Backend) (StopResult, error) {
	if id == "" || backend == nil {
		return StopResult{}, errors.New("stop requires a command identity and backend")
	}
	err := r.update(order, func(record *Record) error {
		if record.Order == "" {
			return state.ErrNotFound
		}
		if backend.Name() != record.Backend {
			return errors.New("stop backend differs from the continuing lead")
		}
		for _, stop := range record.Stops {
			if stop.ID == id {
				return nil
			}
		}
		record.Stops = append(record.Stops, Stop{ID: id, Attempt: record.Attempt.ID, At: time.Now().UTC(), Result: StopResult{Stage: "requested", Evidence: "stop requested; no stop confirmation observed"}})
		return nil
	})
	if err != nil {
		return StopResult{}, err
	}
	return r.DeliverStop(ctx, order, id, backend)
}

// DeliverStop attempts an undelivered persisted command once dispatch ownership is available.
// An interruption after attempted delivery requires reconciliation, not blind redelivery.
func (r *Runtime) DeliverStop(ctx context.Context, order state.OrderID, id string, backend Backend) (StopResult, error) {
	if backend == nil {
		return StopResult{}, errors.New("stop backend unavailable")
	}
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return StopResult{Stage: "requested", Evidence: "stop remains pending while dispatch is in progress"}, err
	}
	defer lock.Close()
	record, err := r.Read(order)
	if err != nil {
		return StopResult{}, err
	}
	if backend.Name() != record.Backend {
		return StopResult{}, errors.New("stop backend differs from the continuing lead")
	}
	var pending *Stop
	for i := range record.Stops {
		if record.Stops[i].ID == id {
			pending = &record.Stops[i]
			break
		}
	}
	if pending == nil {
		return StopResult{}, state.ErrNotFound
	}
	if pending.Result.Stage == "confirmed" {
		return pending.Result, nil
	}
	if pending.Attempt == record.Attempt.ID && endedAndAbsent(record) {
		result := StopResult{Stage: "confirmed", Evidence: "Observed native turn end and cessation of every retained lead/helper incarnation; untracked helpers remain outside coverage"}
		return result, r.ConfirmStop(order, id, result)
	}
	if pending.Attempted {
		return pending.Result, nil
	}
	if pending.Attempt != record.Attempt.ID {
		return pending.Result, errors.New("stop target differs from the current invocation; reconcile retained state")
	}
	if err := ctx.Err(); err != nil {
		return pending.Result, err
	}
	deliver := false
	err = r.update(order, func(current *Record) error {
		for i := range current.Stops {
			if current.Stops[i].ID == id {
				if current.Stops[i].Attempted || current.Stops[i].Result.Stage == "confirmed" {
					pending.Result = current.Stops[i].Result
					return nil
				}
				deliver = true
				current.Stops[i].Attempted = true
				current.Stops[i].Result = StopResult{Stage: "uncertain", Evidence: "stop invocation may be accepted; reconcile before redelivery"}
				return nil
			}
		}
		return state.ErrNotFound
	})
	if err != nil || !deliver {
		return pending.Result, err
	}
	result, callErr := backend.Stop(ctx, StopRequest{SessionName: record.Workspace.Lead, NativeSession: record.NativeSession, Processes: record.Processes})
	if (result.Stage != "requested" && result.Stage != "confirmed") || result.Evidence == "" {
		result = StopResult{Stage: "uncertain", Evidence: "stop outcome requires reconciliation"}
	}
	persistErr := r.ConfirmStop(order, id, result)
	return result, errors.Join(callErr, persistErr)
}

// ConfirmStop records reconciliation evidence without resending a possibly accepted signal.
// Confirmed results are terminal and affect only the targeted invocation.
// Confirmed cessation does not resolve an uncertain CLI submission.
func (r *Runtime) ConfirmStop(order state.OrderID, id string, result StopResult) error {
	if result.Evidence == "" || (result.Stage != "requested" && result.Stage != "confirmed" && result.Stage != "uncertain") {
		return errors.New("stop observation requires a stage and evidence")
	}
	return r.update(order, func(record *Record) error {
		for i := range record.Stops {
			if record.Stops[i].ID == id {
				stop := &record.Stops[i]
				if stop.Result.Stage == "confirmed" {
					return nil
				}
				stop.Result = result
				if result.Stage == "confirmed" && stop.Attempt != "" && stop.Attempt == record.Attempt.ID {
					record.Phase = Quiet
				}
				return nil
			}
		}
		return state.ErrNotFound
	})
}

func endedAndAbsent(record Record) bool {
	if record.Phase != Quiet || record.Attempt.Submission.Acceptance != Accepted {
		return false
	}
	ended := false
	for _, event := range record.Events {
		if event.Attempt == record.Attempt.ID && event.Observation.Kind == state.TurnEnded {
			ended = true
		}
	}
	if !ended {
		return false
	}
	lead := false
	for _, process := range record.Processes {
		if process.Kind != "lead" && process.Kind != "helper" {
			continue
		}
		if process.Kind == "lead" {
			lead = true
		}
		status := Inspect(process)
		if status != Gone && status != Reused {
			return false
		}
	}
	return lead
}
