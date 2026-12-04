package service

import (
	"context"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestConfiguredConversationDispatcherRefreshesOwnerAuthority(t *testing.T) {
	t.Parallel()
	for _, retire := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "retired-during-preparation"}[retire], func(t *testing.T) {
			ctx := context.Background()
			opts, cfg, repo := activityFixture(t)
			t.Cleanup(func() { repo.Close() })
			clock := &fixturekit.DemoClock{At: fixturekit.DemoStart}
			opts.Reconciliation.Now = clock.Now
			stream := fixturekit.Stream
			fixturekit.Must(t, repo.CreateWorkstream(ctx, stream, clock.Now(), ownerActor))
			_, err := repo.EnsureManager(ctx, stream, clock.Now(), ownerActor)
			fixturekit.Must(t, err)
			starts := 0
			opts.Threads = func(r *trace.Repository, _ *config.Config) (coreadapter.Reconciler, error) {
				return thread.Dispatcher{
					Runner: thread.Runner{Jev: fixturekit.UnconfiguredJudge(nil), Store: r, Now: clock.Now,
						Turns: fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
							starts++
							return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "owner"}, FinalResponse: "Owner answered"}, nil
						})},
					Prepare: func(context.Context, thread.TurnInput) (coreadapter.PreparedTurn, error) {
						if retire {
							fixturekit.Must(t, repo.BeginFreshManager(ctx, stream))
						}
						return coreadapter.PreparedTurn{SessionDirectory: t.TempDir()}, nil
					},
				}, nil
			}
			s := &Service{cfg: cfg, options: opts}
			q, err := s.enqueueOwnerTask(ctx, repo, trace.TurnRequest{
				Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, Revision: 1,
					ID: "request_owner", Project: repo.Project(), Workstream: stream, At: clock.Now(), Actor: ownerActor, Cause: "owner-message"},
				AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "owner", Prompt: "Please answer",
				Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"},
			})
			fixturekit.Must(t, err)
			op, err := thread.TurnOperation(repo.Project(), "owner", thread.TurnInput{Workstream: stream, Agent: trace.Manager, Turn: q.Request.TurnID})
			fixturekit.Must(t, err)
			result, err := (sharedConversationAdapter{s: s, repository: repo}).Apply(ctx, op)
			fixturekit.Must(t, err)
			th, err := repo.Thread(stream, trace.Manager)
			fixturekit.Must(t, err)
			last := th.Turns[0]
			if last.Request.Task != q.Request.Task || q.Request.Task == (admission.Reference{}) {
				t.Fatalf("owner delivery identity changed: %+v", last)
			}
			if retire {
				if starts != 0 || result.Outcome != admission.SuppressedOutcome || last.Response != nil || last.CompletedAt.IsZero() {
					t.Fatalf("retired owner task was not suppressed: starts=%d result=%+v turn=%+v", starts, result, last)
				}
			} else if starts != 1 || last.Response == nil || last.Response.Result.FinalResponse != "Owner answered" || last.CompletedAt.IsZero() {
				t.Fatalf("current owner task did not complete: starts=%d result=%+v turn=%+v", starts, result, last)
			}
		})
	}
}
