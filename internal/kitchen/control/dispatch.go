package control

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	kruntime "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// Gateway checks fresh server and local prerequisites and retains submission evidence.
type Gateway interface {
	Admit(context.Context, AdmissionRequest) (Admission, error)
	Complete(context.Context, Outcome) error
}

// Reconciler settles retained admission after local process, session and side-effect inspection.
type Reconciler interface {
	Reconcile(context.Context, Reconciliation) error
}

// Dispatcher connects current admission to the local runtime and selected backend.
// Active execution is independent of this request's connectivity and cancellation.
type Dispatcher struct {
	Runtime   *kruntime.Runtime
	Gateway   Gateway
	Readiness func(context.Context, state.OrderID) (Readiness, error)
}

// Start prepares approved skills, then requests admission for exactly one new chef.
func (d Dispatcher) Start(ctx context.Context, id state.OrderID, request skills.Request, backend kruntime.Backend) (kruntime.Submission, error) {
	return d.invoke(ctx, id, func(authorize kruntime.Authorizer) (kruntime.Submission, error) {
		return d.Runtime.StartAdmitted(ctx, id, request, backend, authorize)
	})
}

// Resume sends ordinary input to the retained native conversation under current holds.
func (d Dispatcher) Resume(ctx context.Context, id state.OrderID, message string, backend kruntime.Backend) (kruntime.Submission, error) {
	return d.invoke(ctx, id, func(authorize kruntime.Authorizer) (kruntime.Submission, error) {
		return d.Runtime.ResumeAdmitted(ctx, id, message, backend, authorize)
	})
}

func (d Dispatcher) invoke(ctx context.Context, id state.OrderID, run func(kruntime.Authorizer) (kruntime.Submission, error)) (kruntime.Submission, error) {
	if d.Runtime == nil || d.Gateway == nil || d.Readiness == nil {
		return kruntime.Submission{Acceptance: kruntime.NotStarted, Evidence: "admission unavailable"}, errors.New("admission unavailable")
	}
	invocation := ""
	result, err := run(func(ctx context.Context, order state.OrderID, attempt string) error {
		readiness, err := d.Readiness(ctx, order)
		if err != nil {
			return err
		}
		grant, err := d.Gateway.Admit(ctx, AdmissionRequest{Order: order, Invocation: attempt, Readiness: readiness})
		if err != nil {
			return err
		}
		if !grant.Allowed {
			return fmt.Errorf("%w: %v", ErrHeld, grant.Holds)
		}
		invocation = attempt
		return nil
	})
	if invocation != "" {
		outcome := Outcome{Order: id, Invocation: invocation, Acceptance: string(result.Acceptance), Evidence: result.Evidence}
		if outcome.Acceptance == "" {
			outcome.Acceptance = string(kruntime.Unknown)
			outcome.Evidence = "Backend outcome unavailable; reconciliation required"
		}
		err = errors.Join(err, d.Gateway.Complete(ctx, outcome))
	}
	return result, err
}

// DeliverStop invokes only a server-authorized command targeting the current invocation.
// Its upload reports runtime evidence and never turns receipt into confirmation.
func DeliverStop(ctx context.Context, r *kruntime.Runtime, id state.OrderID, command state.Event, backend kruntime.Backend) (state.Event, error) {
	ctl := command.Control
	if ctl == nil || ctl.Stage != "requested" || ctl.Command != "" || ctl.Invocation == "" ||
		(ctl.Kind != "hard-pause" && ctl.Kind != "interrupt" && ctl.Kind != "order-cap") {
		return state.Event{}, errors.New("stop requires an authorized invocation-specific command")
	}
	record, err := r.Read(id)
	if err != nil {
		return state.Event{}, err
	}
	if record.Attempt.ID != ctl.Invocation {
		return state.Event{}, errors.New("stop target requires reconciliation")
	}
	result, err := r.RequestStop(ctx, id, string(command.ID), backend)
	if result.Stage == "" {
		return state.Event{}, err
	}
	stage := result.Stage
	if stage == "requested" {
		stage = "delivered"
	}
	identity := fmt.Sprintf("%s:local-%s-%x", command.ID, stage, sha256.Sum256([]byte(result.Evidence)))
	return state.Event{ID: state.EventID(identity), At: command.At,
		Control: &state.Control{Kind: ctl.Kind, Command: command.ID, Invocation: ctl.Invocation, Stage: stage, Reason: result.Evidence}}, err
}
