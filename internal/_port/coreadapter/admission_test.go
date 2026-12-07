package coreadapter_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	a "github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
)

func TestFinalStartRefreshesAfterEnginePreparation(t *testing.T) {
	t.Parallel()
	for _, state := range []admission.Disposition{admission.Obsolete, admission.Unknown} {
		for _, fallback := range []bool{false, true} {
			for _, resume := range []bool{false, true} {
				name := string(state)
				if fallback {
					name += "/web-fallback"
				}
				if resume {
					name += "/resume"
				}
				t.Run(name, func(t *testing.T) {
					turn := webTurn(t, "claude")
					if resume {
						turn.Resume = &a.BackendSession{Backend: "claude", ID: "saved"}
					}
					turn.Task = admission.Reference{Project: "project", Workstream: "stream", Delivery: "delivery"}
					current, preparations, refreshes := admission.Actionable, 0, 0
					engine := &adaptertest.Engine{PrepareFor: func(g agent.Grants) error {
						preparations++
						if fallback && hasWebTool(g.Tools) {
							return agent.ErrNotGranted
						}
						current = state
						return nil
					}}
					turn.BeforeStart = func(_ context.Context, ref admission.Reference) error {
						refreshes++
						if ref != turn.Task {
							t.Fatalf("changed delivery: %+v", ref)
						}
						return &admission.Blocked{Assessment: admission.Assessment{Disposition: current, Complete: true, Explanation: "authority changed during preparation"}}
					}
					result, err := runWebTurn(turn, engine)
					var blocked *admission.Blocked
					if !errors.As(err, &blocked) || blocked.Assessment.Disposition != state || len(engine.Requests) != 0 || result.Session.ID != "" || result.FinalResponse != "" || result.Outcome != nil || !engine.Released() || refreshes != 1 {
						t.Fatalf("unstarted invocation: result %+v, error %v, requests %d, refreshes %d, released %v", result, err, len(engine.Requests), refreshes, engine.Released())
					}
					want := 1
					if fallback {
						want = 2
					}
					if preparations != want {
						t.Fatalf("preparations %d, want %d", preparations, want)
					}
				})
			}
		}
	}
}

func TestFinalStartRequiresAnObserverForTaskReferences(t *testing.T) {
	t.Parallel()
	turn := boundaryTurn(t, "container")
	turn.Task = admission.Reference{Project: "project", Workstream: "stream", Delivery: "delivery"}
	engine := &adaptertest.Engine{}
	_, err := (&a.TurnRunner{Executor: a.CoreExecutor{Required: turn.Sandbox.Verified, Runner: engine}}).Run(context.Background(), turn)
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown || len(engine.Requests) != 0 || !engine.Released() {
		t.Fatalf("missing observer: %v, requests %d, released %v", err, len(engine.Requests), engine.Released())
	}
}
