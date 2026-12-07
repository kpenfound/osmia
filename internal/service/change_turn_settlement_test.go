package service

import (
	"context"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/reconcile"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestAChangeBoundaryAllowsACancelledTurnsOperationToSettle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, repo, clock := hardPauseRepository(t, 1)
	s, adapter := hardPauseService(t, cfg, repo, clock, nil)
	event := trace.Progress("held-change", "turn", "Finish the unit boundary.")
	op, err := thread.TurnOperation(fixturekit.Project, event.ID, thread.TurnInput{Workstream: fixturekit.Stream, Agent: "agent-0", Turn: "t-0"})
	fixturekit.Must(t, err)
	event.Operation = &op
	_, err = repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{
		Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "held-change", Revision: 1, Project: fixturekit.Project, Workstream: fixturekit.Stream, At: clock.Now(), Actor: ownerActor, Cause: "owner-change"},
		Subject: lifecycle.ChangeBoundarySubject, To: "approved-change", Reason: "Apply approved intent at a unit boundary.",
	}, Events: []trace.Event{event}})
	fixturekit.Must(t, err)
	controller, err := reconcile.New(repo, reconcile.Options{Worker: "test-settlement", Now: clock.Now, Hold: s.holding(repo), Adapters: map[coreadapter.OperationBoundary]coreadapter.Reconciler{coreadapter.RunnerBoundary: adapter}})
	fixturekit.Must(t, err)
	fixturekit.Must(t, controller.Pass(ctx))
	records, err := repo.Operations(fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(records) != 1 || records[0].Acknowledged || records[0].Result != nil || len(records[0].History) != 0 {
		t.Fatalf("queued work crossed the change boundary: %+v", records)
	}
	_, err = repo.CancelTurns(ctx, fixturekit.Stream, clock.Now(), abandonActor, cancelReason)
	fixturekit.Must(t, err)
	fixturekit.Must(t, controller.Pass(ctx))
	records, err = repo.Operations(fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(records) != 1 || !records[0].Acknowledged || records[0].Result == nil || records[0].Result.Outcome != "interrupted" {
		t.Fatalf("cancelled turn did not settle behind the change boundary: %+v", records)
	}
	boundary, err := repo.Workflow(fixturekit.Stream, lifecycle.ChangeBoundarySubject)
	fixturekit.Must(t, err)
	if boundary.Value != "approved-change" {
		t.Fatalf("settling the turn released the change boundary: %+v", boundary)
	}
}
