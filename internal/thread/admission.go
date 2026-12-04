package thread

import (
	"context"
	"errors"
	"fmt"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

func (r Runner) assessment(ctx context.Context, req trace.TurnRequest) admission.Assessment {
	if r.AdmitRole != nil {
		t, err := r.Store.Thread(req.Workstream, req.AgentID)
		if err != nil {
			return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(r.Now())
		}
		if !r.AdmitRole(t.Identity.Role) {
			return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: fmt.Sprintf("provider usage limit pauses role %s", trace.DisplayRole(t.Identity.Role))}.Normalize(r.Now())
		}
	}
	if err := r.Store.CheckTurnAdmission(ctx, req.Workstream); err != nil {
		state := admission.Unknown
		if errors.Is(err, trace.ErrConflict) {
			state = admission.Obsolete
		}
		return admission.Assessment{Disposition: state, Complete: state == admission.Obsolete, Explanation: err.Error()}.Normalize(r.Now())
	}
	if r.Assess != nil {
		return r.Assess(ctx, req).Normalize(r.Now())
	}
	if req.Task != (admission.Reference{}) {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: "task observer is unavailable"}.Normalize(r.Now())
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: []admission.Evidence{{Ref: req.ID, Version: "1"}}, Explanation: "accepted request"}
}

func (r Runner) refresh(ctx context.Context, req trace.TurnRequest) error {
	return r.assessment(ctx, req).Check(r.Now())
}

// StartRefresh supplies service admission for a persisted request after transport recovery.
func (r Runner) StartRefresh(req trace.TurnRequest) admission.Refresh {
	return func(ctx context.Context, ref admission.Reference) error {
		if ref != req.Task {
			return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "logical delivery reference differs from the request"}.Normalize(r.Now())}
		}
		return r.refresh(ctx, req)
	}
}

func (r Runner) settleAdmission(ctx context.Context, q trace.QueuedTurn, observed admission.Assessment) (trace.QueuedTurn, error) {
	token := ""
	if q.Claim != nil {
		token = q.Claim.Token
	}
	cleanup := context.WithoutCancel(ctx)
	settle := r.Store.SettleTurnAdmission
	if n := len(q.Attempts); n > 0 && q.Attempts[n-1].Admission != nil {
		settle = r.Store.SettleUnstartedTurnAdmission
	}
	settled, err := settle(cleanup, q.Request.Workstream, q.Request.AgentID, q.Request.TurnID, token, observed, r.Now())
	if err != nil {
		return q, err
	}
	t, err := r.Store.Thread(q.Request.Workstream, q.Request.AgentID)
	if err != nil {
		return settled, err
	}
	if err := r.costs(cleanup, t.Identity.Role, settled); err != nil {
		return settled, err
	}
	return settled, &admission.Blocked{Assessment: observed.Normalize(r.Now())}
}

func (r Runner) observeQueued(ctx context.Context, stream config.WorkstreamID, agent, turn string) error {
	t, err := r.Store.Thread(stream, agent)
	if err != nil {
		return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(r.Now())}
	}
	for _, q := range t.Turns {
		if !q.CompletedAt.IsZero() || q.Response != nil {
			continue
		}
		if q.Claim != nil && q.Admission == nil {
			break
		}
		if turn == "" {
			turn = q.Request.TurnID
		}
		if q.Admission != nil && r.Now().Before(q.Admission.Assessment.NextObservation) {
			continue
		}
		observationCtx := ctx
		if q.Request.TurnID != turn {
			observationCtx = trace.WithoutTurnAdmission(ctx)
		}
		observed := r.assessment(observationCtx, q.Request)
		if observed.Disposition == admission.Actionable {
			break
		}
		_, err := r.Store.SettleTurnAdmission(ctx, stream, agent, q.Request.TurnID, "", observed, r.Now())
		if err != nil && !errors.Is(err, trace.ErrClaim) {
			return err
		}
	}
	return nil
}
