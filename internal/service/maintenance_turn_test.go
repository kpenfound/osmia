package service

import (
	"context"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestQueuedMaintenanceTurnSettlesWithoutRunningAfterOwnMerge(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, reviewerRole, "committee"} {
		t.Run(role, func(t *testing.T) {
			ctx := context.Background()
			cfg, repo, clock := hardPauseRepository(t, 0)
			backend := &adaptertest.Turns{}
			s, a := hardPauseService(t, cfg, repo, clock, backend)
			s.cfg = cfg
			s.setSole(runtimeFor(repo))
			h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "delivered", Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream, At: clock.Now(), Actor: ownerActor, Cause: "fixture"}
			_, err := repo.SetFeatureState(ctx, h, DeliveredState, "fixture delivery")
			fixturekit.Must(t, err)
			publication := DeliveryPublication{Operation: "fixture-publication", Status: delivery.PublicationOpened, Upstream: "owner/repo", Fork: "owner/fork", Branch: "feature", Commit: "published", PullRequest: 7}
			fixturekit.Must(t, (&delivery.Publisher{S: s.delivery(), Repository: repo}).RecordPublication(ctx, fixturekit.Stream, publication))
			s.options.PullRequests = &fixturekit.FakePulls{Prs: []pulls.PullRequest{{Number: 7, State: "closed", Merged: true, MergeCommit: "merge", HeadRepository: "owner/fork", Head: "feature", HeadCommit: "uncovered"}}}
			identity := trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: "queued-reader", Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream, At: clock.Now(), Actor: ownerActor, Cause: "fixture"}, Role: role, ThreadID: "queued-reader"}
			fixturekit.Must(t, repo.CreateThread(ctx, identity))
			turn := "queued-work"
			if role == "committee" {
				turn = "final-1-agent_committee_1-1"
			}
			req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "queued-request", Revision: 1, Unit: "dependency-update", Project: repo.Project(), Workstream: fixturekit.Stream, At: clock.Now(), Actor: ownerActor, Cause: "fixture"}, AgentID: identity.ID, ThreadID: identity.ID, TurnID: turn, Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, Prompt: "Maintain the delivery"}
			_, err = repo.EnqueueTurn(ctx, req)
			fixturekit.Must(t, err)
			op, err := thread.TurnOperation(repo.Project(), "queued-event", thread.TurnInput{Workstream: fixturekit.Stream, Agent: identity.ID, Turn: turn})
			fixturekit.Must(t, err)
			for range 2 {
				result, err := a.Apply(ctx, op)
				fixturekit.Must(t, err)
				if result.Outcome != "interrupted" {
					t.Errorf("obsolete turn: %+v", result)
				}
			}
			if len(backend.Calls()) != 0 {
				t.Errorf("obsolete maintenance ran %d sessions", len(backend.Calls()))
			}
			saved, err := repo.Thread(fixturekit.Stream, identity.ID)
			fixturekit.Must(t, err)
			if saved.Turns[0].CompletedAt.IsZero() || saved.Turns[0].Response == nil || !saved.Turns[0].Response.Result.Cancelled || !strings.Contains(saved.Turns[0].Response.Failure, "maintenance is obsolete") {
				t.Fatalf("obsolete turn was not durably settled: %+v", saved.Turns[0])
			}
			outcome, rev, err := delivery.OwnPullRequestOutcomeAt(repo, fixturekit.Stream)
			fixturekit.Must(t, err)
			if rev != 1 || outcome.MergeCommit != "merge" {
				t.Errorf("live merge evidence: %+v revision %d", outcome, rev)
			}
		})
	}
}
