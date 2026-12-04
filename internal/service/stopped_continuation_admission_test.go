package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestHardPauseContinuationKeepsItsTaskAndStartsOnlyWhileCurrent(t *testing.T) {
	t.Parallel()
	for _, resealed := range []bool{false, true} {
		name := "current"
		if resealed {
			name = "resealed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f, _ := newMasonFixture(t, 1, intakefixture.IndependentPlan)
			base := strings.TrimSpace(fixturekit.DemoGit(t, f.clone, "-C", f.clone, "rev-parse", "HEAD"))
			stream, repo := seedBuild(t, f, "stopped-"+name, intakefixture.IndependentPlan, config.WorkspacesGit, base)
			defer func() { repo.Close() }()
			m := newMasonController(f.s, repo)
			b, found, err := m.read(stream)
			fixturekit.Must(t, err)
			if !found {
				t.Fatal("building workstream missing")
			}
			if started, _, err := m.start(ctx, b, "resume"); err != nil || !started {
				t.Fatalf("the unit did not start: %v", err)
			}
			agent := masonAgent("resume")
			runMasonTurns(t, f, repo, stream, agent, fixturekit.TurnsFunc(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "paused"}, FinalResponse: "stopped", Cancelled: true}, nil
			}))
			stopped := masonThread(t, repo, stream, agent).Turns[0]
			if stopped.Response == nil || !stopped.Response.Result.Cancelled || stopped.Request.Task == (admission.Reference{}) {
				t.Fatalf("the first turn was not stopped under its task: %+v", stopped)
			}
			if resealed {
				recordReseal(t, f, repo, stream)()
				advanceObservation(f)
			}

			cfg := f.s.about(repo)
			var refused error
			for range 3 {
				_, err := f.s.continueStopped(ctx, repo, cfg, masonRole, stopped)
				var blocked *admission.Blocked
				switch {
				case err == nil:
				case resealed && errors.As(err, &blocked) && blocked.Assessment.Disposition == admission.Obsolete:
					refused = err
				default:
					t.Fatalf("continuing the stopped turn: %v", err)
				}
			}
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(f.s.cfg.Root, f.s.cfg.Project)
			fixturekit.Must(t, err)
			if _, err := f.s.continueStopped(ctx, repo, cfg, masonRole, stopped); err != nil && !resealed {
				t.Fatalf("continuing the stopped turn after reopen: %v", err)
			}

			ran := 0
			runMasonTurns(t, f, repo, stream, agent, fixturekit.TurnsFunc(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				ran++
				if p.Task != stopped.Request.Task {
					t.Errorf("the continuation started %+v, want the stopped turn's task", p.Task)
				}
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "paused"}, FinalResponse: "Working."}, nil
			}))
			th := masonThread(t, repo, stream, agent)
			if !resealed {
				if len(th.Turns) != 2 || ran != 1 {
					t.Fatalf("a current stopped turn has %d turns and %d model starts, want one continuation started once: %+v", len(th.Turns), ran, th.Turns)
				}
				next := th.Turns[1]
				if next.Request.Task != stopped.Request.Task || next.Request.Cause != stopped.Response.ID || next.Response == nil || next.Response.Result.Cancelled {
					t.Fatalf("the continuation left its task or did not complete: %+v", next)
				}
				return
			}
			if ran != 0 {
				t.Fatalf("a continuation of an obsolete task started %d model sessions", ran)
			}
			for _, q := range th.Turns[1:] {
				if q.Status() != admission.SuppressedOutcome || q.Response != nil || len(q.Attempts) != 0 {
					t.Fatalf("a continuation of an obsolete task did not settle unstarted: %+v", q)
				}
			}
			if refused == nil && len(th.Turns) == 1 {
				t.Fatal("the obsolete continuation was neither refused nor settled")
			}
		})
	}
}
