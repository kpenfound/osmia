package thread

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

// TurnAction is the runner-boundary operation action that delivers one queued turn.
const TurnAction = "thread-turn"

// TurnInput names an accepted request. The durable queue supplies its content.
type TurnInput struct {
	Workstream config.WorkstreamID `json:"workstream"`
	Agent      string              `json:"agent"`
	Turn       string              `json:"turn"`
}

// TurnOperation builds the outbox intent that asks the reconciler to deliver an
// accepted request. Publish it with the transition that authorizes the turn.
func TurnOperation(project config.ProjectID, event string, input TurnInput) (coreadapter.Operation, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return coreadapter.Operation{}, err
	}
	return coreadapter.Operation{ID: trace.OperationID(project, input.Workstream, event), Boundary: coreadapter.RunnerBoundary, Action: TurnAction, Input: data}, nil
}

// TurnResult is the structured data of a terminal turn operation.
type TurnResult struct {
	Sequence   uint64 `json:"sequence"`
	RequestID  string `json:"request_id"`
	ResponseID string `json:"response_id"`
	Attempts   int    `json:"attempts"`
}

// Dispatcher reconciles turn operations against the durable thread queue, so a
// restarted controller finds unfinished turns by reading the store. Prepare
// supplies per-turn execution resources and outcome policy for Runner.RunNext.
type Dispatcher struct {
	Runner  Runner
	Prepare func(context.Context, TurnInput) (coreadapter.PreparedTurn, error)
	// Relay runs whenever Apply or Inspect observes a completed captured
	// turn, given its thread identity and queued turn. It never starts a
	// new turn. Both methods report its errors as reconciliation failures,
	// so Relay runs again on retry; it must not repeat a side effect it
	// already completed.
	Relay func(context.Context, trace.Thread, trace.QueuedTurn) error
}

var _ coreadapter.Reconciler = Dispatcher{}

// DecodeTurn returns the input of a turn operation, refusing other operations,
// unknown fields, invalid workstream IDs and missing agent or turn IDs.
func DecodeTurn(op coreadapter.Operation) (TurnInput, error) {
	var in TurnInput
	if op.Boundary != coreadapter.RunnerBoundary || op.Action != TurnAction {
		return in, fmt.Errorf("unsupported runner operation %q", op.Action)
	}
	d := json.NewDecoder(bytes.NewReader(op.Input))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return in, fmt.Errorf("invalid turn operation input: %w", err)
	}
	if err := config.CheckWorkstreamIDs(in.Workstream); err != nil {
		return in, err
	}
	if in.Agent == "" || in.Turn == "" {
		return in, errors.New("turn operation requires agent and turn")
	}
	return in, nil
}

func (d Dispatcher) find(in TurnInput) (trace.Thread, trace.QueuedTurn, bool, error) {
	if d.Runner.Store == nil {
		return trace.Thread{}, trace.QueuedTurn{}, false, errors.New("dispatcher requires a thread runner store")
	}
	t, err := d.Runner.Store.Thread(in.Workstream, in.Agent)
	if err != nil {
		return t, trace.QueuedTurn{}, false, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
	}
	ready := true
	for _, q := range t.Turns {
		if q.Request.TurnID == in.Turn {
			return t, q, ready, nil
		}
		ready = ready && (!q.CompletedAt.IsZero() || q.Admission != nil)
	}
	return t, trace.QueuedTurn{}, false, fmt.Errorf("turn %q was not accepted", in.Turn)
}

func turnResult(q trace.QueuedTurn) coreadapter.OperationResult {
	if q.Status() == admission.SuppressedOutcome {
		data, _ := json.Marshal(TurnResult{Sequence: q.Sequence, RequestID: q.Request.ID, Attempts: len(q.Attempts)})
		return coreadapter.OperationResult{Outcome: admission.SuppressedOutcome, Evidence: q.Admission.Assessment.Explanation, Data: data}
	}
	data, _ := json.Marshal(TurnResult{Sequence: q.Sequence, RequestID: q.Request.ID, ResponseID: q.Response.ID, Attempts: len(q.Attempts)})
	return coreadapter.OperationResult{Outcome: q.Status(), Evidence: "owned response " + q.Response.ID, Data: data}
}

// Inspect reconciles a completed turn's idempotent hook before reporting its
// result. A reservation without a captured result is never reported absent.
func (d Dispatcher) Inspect(ctx context.Context, op coreadapter.Operation) (coreadapter.Observation, error) {
	in, err := DecodeTurn(op)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	if d.Runner.Now != nil {
		if err := d.Runner.observeQueued(ctx, in.Workstream, in.Agent, in.Turn); err != nil {
			return coreadapter.Observation{}, err
		}
	}
	t, q, ready, err := d.find(in)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	switch {
	case !q.CompletedAt.IsZero():
		d.release(t, q)
		if d.Relay != nil && q.Admission == nil {
			if err := d.Relay(ctx, t, q); err != nil {
				return coreadapter.Observation{}, err
			}
		}
		result := turnResult(q)
		return coreadapter.Observation{State: coreadapter.EffectCompleted, Evidence: "turn completed", Result: &result}, nil
	case q.Admission != nil && (d.Runner.Now == nil || d.Runner.Now().Before(q.Admission.Assessment.NextObservation)):
		return coreadapter.Observation{}, &admission.Blocked{Assessment: q.Admission.Assessment}
	case q.Admission != nil && ready:
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: "deferred turn is ready for current admission"}, nil
	case q.Response != nil:
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: "captured result awaits completion"}, nil
	case q.Claim != nil:
		return coreadapter.Observation{State: coreadapter.EffectUnknown, Evidence: "turn is reserved without a captured result"}, nil
	case !ready:
		return coreadapter.Observation{State: coreadapter.EffectUnknown, Evidence: "an earlier turn has not completed"}, nil
	}
	return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: "turn is queued and unclaimed"}, nil
}

// Apply completes a captured turn without a backend call, or runs the queued
// turn. A captured execution failure is a terminal result, not a retry.
func (d Dispatcher) Apply(ctx context.Context, op coreadapter.Operation) (coreadapter.OperationResult, error) {
	in, err := DecodeTurn(op)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if d.Runner.Now != nil {
		if err := d.Runner.observeQueued(ctx, in.Workstream, in.Agent, in.Turn); err != nil {
			return coreadapter.OperationResult{}, err
		}
	}
	t, q, ready, err := d.find(in)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	r := d.Runner
	if r.Now == nil {
		return coreadapter.OperationResult{}, errors.New("thread runner requires a clock")
	}
	var runErr error
	if q.CompletedAt.IsZero() {
		switch {
		case q.Admission != nil && r.Now().Before(q.Admission.Assessment.NextObservation):
			return coreadapter.OperationResult{}, &admission.Blocked{Assessment: q.Admission.Assessment}
		case q.Response != nil:
			cleanup := context.WithoutCancel(ctx)
			err := func() error {
				if err := r.costs(cleanup, t.Identity.Role, q); err != nil {
					return err
				}
				return r.Store.CompleteTurn(cleanup, in.Workstream, in.Agent, in.Turn, q.Claim.Token, r.Now())
			}()
			if err != nil {
				return coreadapter.OperationResult{}, err
			}
		case q.Claim != nil && q.Admission == nil || !ready:
			return coreadapter.OperationResult{}, ineligible(t, q)
		default:
			if d.Prepare == nil {
				return coreadapter.OperationResult{}, errors.New("dispatcher requires turn preparation")
			}
			prepared, err := d.Prepare(ctx, in)
			if err != nil {
				d.release(t, q)
				return coreadapter.OperationResult{}, err
			}
			prepared.Scope.Turn = in.Turn
			_, runErr = r.RunNext(ctx, in.Workstream, in.Agent, prepared)
			var blocked *admission.Blocked
			if runErr != nil && !errors.As(runErr, &blocked) {
				d.release(t, q)
			}
		}
		_, q, _, err = d.find(in)
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		if q.CompletedAt.IsZero() {
			return coreadapter.OperationResult{}, errors.Join(runErr, errors.New("turn did not complete"))
		}
	}
	d.release(t, q)
	if d.Relay != nil && q.Admission == nil {
		if err := d.Relay(ctx, t, q); err != nil {
			return coreadapter.OperationResult{}, err
		}
	}
	return turnResult(q), nil
}

func ineligible(t trace.Thread, q trace.QueuedTurn) error {
	if q.Claim != nil {
		return fmt.Errorf("turn %s on %s's thread is not eligible to run: it was claimed at %s without a captured result", q.Request.TurnID, trace.DisplayRole(t.Identity.ID), q.Claim.At.UTC().Format(time.RFC3339))
	}
	for _, earlier := range t.Turns {
		if earlier.Request.TurnID == q.Request.TurnID {
			break
		}
		if earlier.CompletedAt.IsZero() {
			state := "queued and never started"
			if earlier.Claim != nil {
				state = "claimed without a captured result"
			}
			return fmt.Errorf("turn %s on %s's thread is not eligible to run: it waits behind turn %s, %s since %s, and a thread runs its turns in order", q.Request.TurnID, trace.DisplayRole(t.Identity.ID), earlier.Request.TurnID, state, earlier.Request.At.UTC().Format(time.RFC3339))
		}
	}
	return fmt.Errorf("turn %s on %s's thread is not eligible to run", q.Request.TurnID, trace.DisplayRole(t.Identity.ID))
}

func (d Dispatcher) release(t trace.Thread, q trace.QueuedTurn) {
	if d.Runner.ReleaseTurn != nil {
		req := q.Request
		d.Runner.ReleaseTurn(coreadapter.Scope{Project: string(d.Runner.Store.Project()), Workstream: string(req.Workstream), Unit: req.Unit, Thread: req.ThreadID, Turn: req.TurnID, Role: t.Identity.Role})
	}
}
