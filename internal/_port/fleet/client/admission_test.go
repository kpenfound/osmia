package client

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/fleet"
)

func TestClientRefreshesServiceAuthorityAfterPreparation(t *testing.T) {
	t.Parallel()
	for _, disposition := range []admission.Disposition{admission.Obsolete, admission.Unknown} {
		for _, fallback := range []bool{false, true} {
			name := string(disposition)
			if fallback {
				name += "/web-fallback"
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t, fleet.Options{})
				ref := admission.Reference{Project: string(project), Workstream: "stream", Delivery: "opaque-delivery"}
				var state atomic.Value
				state.Store(admission.Actionable)
				var invalidate atomic.Bool
				invalidate.Store(true)
				var invocations, refreshes atomic.Int32
				engine := &adaptertest.Engine{OnRun: func() error { invocations.Add(1); return nil }, PrepareFor: func(grants agent.Grants) error {
					if invalidate.Load() {
						state.Store(disposition)
					}
					if fallback && slices.Contains(grants.Tools, "WebSearch") {
						return agent.ErrNotGranted
					}
					return nil
				}}
				r.srv.reg().SetHooks(fleet.Hooks{Result: r.srv.takeResult, BeforeStart: func(_ context.Context, _ fleet.Client, _ string, req api.ClaimRequest) (api.ClaimResponse, error) {
					refreshes.Add(1)
					if req.Start == nil || *req.Start != ref || req.Token == "" {
						return api.ClaimResponse{}, errors.New("delivery reference or token was lost")
					}
					current := state.Load().(admission.Disposition)
					if current == admission.Actionable {
						return api.ClaimResponse{Answer: api.ClaimTaken}, nil
					}
					observed := admission.Assessment{Disposition: current, Complete: true, Explanation: "service authority changed during preparation"}
					return api.ClaimResponse{Answer: api.ClaimReleased, Admission: &observed}, nil
				}})
				opts := r.options()
				opts.Engine = engine
				c, err := newClient(opts)
				must(t, err)
				ctx, cancel := context.WithCancel(context.Background())
				r.client, r.cancel, r.done = c, cancel, make(chan error, 1)
				go func() { r.done <- c.run(ctx) }()
				r.waitConnected()
				offer := r.offer("blocked", func(o *api.TurnOffer) {
					o.Task, o.FinalAdmission = ref, true
					o.Role, o.ReturnView = "architect", false
					o.Capabilities = coreadapter.Capabilities{Tools: []string{"file_read"}, Web: fallback}
					o.ResumeID = "saved-session"
				})
				if claim := r.give(offer); !claim.Accepted {
					t.Fatal("offer was not accepted")
				}
				result := r.waitResult(offer.Turn)
				if result.Admission == nil || result.Admission.Disposition != disposition || result.Result.Session.ID != "" || result.Result.FinalResponse != "" || invocations.Load() != 0 || refreshes.Load() != 1 || !engine.Released() {
					t.Fatalf("unstarted session: %+v, invocations %d, refreshes %d, released %v", result, invocations.Load(), refreshes.Load(), engine.Released())
				}
				if _, ok := r.srv.uploadedView(offer.Turn); ok {
					t.Fatal("unstarted session returned a view")
				}
				invalidate.Store(false)
				state.Store(admission.Actionable)
				current := r.offer("current", func(o *api.TurnOffer) { o.Task, o.FinalAdmission = ref, true })
				if claim := r.give(current); !claim.Accepted {
					t.Fatal("valid work was not accepted")
				}
				result = r.waitResult(current.Turn)
				if result.Admission != nil || result.Result.Session.ID == "" || invocations.Load() != 1 || refreshes.Load() != 2 || !engine.Released() {
					t.Fatalf("valid session: %+v invocations %d refreshes %d", result, invocations.Load(), refreshes.Load())
				}
			})
		}
	}
}
