package trace

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/config"
)

type turnAdmissionKey struct{}

type turnAdmission struct {
	stream         config.WorkstreamID
	subject, state string
}

// WithTurnAdmission requires new turn enqueues and claims in stream to observe
// subject in state. The check shares the repository lock with workflow writes,
// so a transition that ends the work prevents subsequent turn admission.
// Replaying an accepted request or claim and finishing a claimed turn remain
// possible. The condition follows the operation's context through dispatch,
// including continuations; callers restore it when replaying the operation.
func WithTurnAdmission(ctx context.Context, stream config.WorkstreamID, subject, state string) context.Context {
	return context.WithValue(ctx, turnAdmissionKey{}, turnAdmission{stream, subject, state})
}

// WithoutTurnAdmission preserves ctx without its operation-specific workflow gate.
// Queue observers use it when resolving requests owned by other operations.
func WithoutTurnAdmission(ctx context.Context) context.Context {
	return context.WithValue(ctx, turnAdmissionKey{}, turnAdmission{})
}

func admitTurn(ctx context.Context, stream config.WorkstreamID, view *workflowView) error {
	condition, ok := ctx.Value(turnAdmissionKey{}).(turnAdmission)
	if !ok || condition.stream != stream {
		return nil
	}
	if got := view.states[condition.subject].Value; got != condition.state {
		return fmt.Errorf("%w: turn admission requires %s to be %s, now %s", ErrConflict, condition.subject, condition.state, got)
	}
	return nil
}

// CheckTurnAdmission refreshes the workflow gate carried by ctx without
// claiming work or changing workflow state. Execution boundaries call it after waits.
func (r *Repository) CheckTurnAdmission(ctx context.Context, stream config.WorkstreamID) error {
	condition, ok := ctx.Value(turnAdmissionKey{}).(turnAdmission)
	if !ok || condition.stream != stream {
		return nil
	}
	r, err := r.scoped(stream)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, view, err := r.loadWorkflow(stream)
	if err != nil {
		return err
	}
	return admitTurn(ctx, stream, view)
}
