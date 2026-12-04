package clientturns

import (
	"context"
	"errors"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/filetransport"
	"github.com/kpenfound/osmia/internal/fleet"
)

func (d *Dispatcher) beforeStart(ctx context.Context, client fleet.Client, turn string, req api.ClaimRequest) (api.ClaimResponse, error) {
	st := d.liveState(turn)
	if st == nil {
		return api.ClaimResponse{Answer: api.ClaimGone}, nil
	}
	st.mu.Lock()
	if st.finished || st.rec.Node != client.Identity.ID || req.Start == nil || *req.Start != st.rec.Task || req.Token == "" || filetransport.TokenSum(req.Token) != st.rec.TokenSum || st.rec.Invoked || st.resultTaken {
		st.mu.Unlock()
		return api.ClaimResponse{Answer: api.ClaimGone}, nil
	}
	err := d.refreshClaim(ctx, st)
	if err == nil && st.refresh != nil {
		err = st.refresh(ctx, st.rec.Task)
	} else if err == nil && st.rec.Task != (admission.Reference{}) {
		err = &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "final-start observer is unavailable"}}
	}
	var blocked *admission.Blocked
	if err != nil && !errors.As(err, &blocked) {
		blocked = &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
	}
	if blocked != nil {
		observed := blocked.Assessment.Normalize(d.Now())
		res := api.TurnResult{Admission: &observed, Token: req.Token}
		if err := d.saveResult(st.rec, res); err != nil {
			st.mu.Unlock()
			return api.ClaimResponse{}, err
		}
		st.result, st.resultTaken = &res, true
		close(st.resultReady)
		st.mu.Unlock()
		d.maybeFinish(context.WithoutCancel(ctx), st)
		return api.ClaimResponse{Answer: api.ClaimReleased, Admission: &observed}, nil
	}
	st.rec.Invoked = true
	if err := d.saveRecord(st.rec); err != nil {
		st.rec.Invoked = false
		st.mu.Unlock()
		return api.ClaimResponse{}, err
	}
	st.mu.Unlock()
	return api.ClaimResponse{Answer: api.ClaimTaken}, nil
}

func (d *Dispatcher) refreshClaim(ctx context.Context, st *turnState) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, ok := d.binding(config.ProjectID(st.rec.Project))
	if !ok || b.Repository == nil {
		return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "turn authority is unavailable"}}
	}
	th, err := b.Repository.Thread(config.WorkstreamID(st.rec.Workstream), st.rec.Agent)
	if err != nil {
		return err
	}
	for _, q := range th.Turns {
		if q.Request.TurnID != st.rec.Turn {
			continue
		}
		if q.Request.Task != st.rec.Task || q.Claim == nil || q.Claim.Token != st.rec.ClaimToken || q.Response != nil || !q.CompletedAt.IsZero() {
			break
		}
		if n := len(q.Attempts); n > 0 && q.Attempts[n-1].Result != nil {
			break
		}
		return nil
	}
	return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "turn claim or captured result requires reconciliation"}}
}
