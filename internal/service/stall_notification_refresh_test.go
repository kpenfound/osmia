package service

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestStallNotificationRefreshKeepsTheOtherConfirmedTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStallFixture(t, "", nil)
	f.clock.QuietFor(46 * time.Minute)
	exits := f.confirm(t, f.watch("45m"))
	unit, stream := exits[execution.TriggerStalled], exits[intake.TriggerStalled]
	if unit.Task == nil || stream.Task == nil || unit.Task.Identity() == stream.Task.Identity() {
		t.Fatalf("separate confirmed targets: unit=%+v workstream=%+v", unit, stream)
	}
	_, err := f.s.RouteExit(ctx, unit)
	fixturekit.Must(t, err)
	manager, err := f.repo.EnsureManager(ctx, fixturekit.Stream, f.clock.Now(), stallActor)
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "unit-stall-notification", Revision: 1, Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.clock.Now(), Actor: trace.Actor{Kind: "service", ID: "events"}, Cause: unit.Task.Identity()}
	req := trace.TurnRequest{Header: h, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "unit-stall-notification", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Resolve the confirmed unit stall"}
	port := f.s.taskAdmission(f.repo)
	delivery, err := port.Reserve(ctx, *unit.Task, req)
	fixturekit.Must(t, err)
	queued, err := port.Enqueue(ctx, delivery.Reference)
	fixturekit.Must(t, err)
	manager, err = f.repo.ManagerThread(fixturekit.Stream)
	fixturekit.Must(t, err)
	err = scheduler.Dispatch(ctx, f.repo, scheduler.Candidate{Project: f.repo.Project(), Workstream: fixturekit.Stream, Thread: manager, Turn: queued}, f.clock.Now())
	fixturekit.Must(t, err)
	w := f.watch("45m")
	observed, err := w.snapshot(ctx)
	fixturekit.Must(t, err)
	if observed.observations[stallKey(f.repo.Project(), fixturekit.Stream, "")].assessment.Disposition == admission.Actionable ||
		observed.observations[stallKey(f.repo.Project(), fixturekit.Stream, stallUnit)].assessment.Disposition != admission.Actionable {
		t.Fatalf("queued manager work must explain only the workstream: %+v", observed.observations)
	}
	for range 3 {
		if got := f.s.resolveTask(ctx, *stream.Task); got.Disposition != admission.Obsolete || !got.Complete {
			t.Fatalf("workstream's explained stall: %+v", got)
		}
		if !f.s.stalls.contains(*unit.Task) {
			t.Fatal("refreshing the obsolete workstream stall cleared the unchanged unit's two complete scans")
		}
		fixturekit.Must(t, port.Refresh(ctx, delivery.Reference))
	}
	models := &fixturekit.ManagerTurns{}
	advice := 0
	runner := thread.Runner{Store: f.repo, Now: f.clock.Now, Assess: f.s.assessTurn(f.repo), Turns: models,
		Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" },
	}
	_, err = runner.RunNext(ctx, fixturekit.Stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	fixturekit.Must(t, err)
	manager, err = f.repo.ManagerThread(fixturekit.Stream)
	fixturekit.Must(t, err)
	reservations, err := f.repo.TaskDeliveries(fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(reservations) != 1 || reservations[0].Reference != delivery.Reference || len(manager.Turns) != 1 ||
		manager.Turns[0].Request.Task != delivery.Reference || manager.Turns[0].Response == nil || manager.Turns[0].CompletedAt.IsZero() || len(manager.Turns[0].Attempts) != 1 || advice != 1 || len(models.Calls()) != 1 {
		t.Fatalf("original decision delivery: reservations=%+v turns=%+v advice=%d models=%d", reservations, manager.Turns, advice, len(models.Calls()))
	}
}

func TestStallNotificationOfAWorkstreamIsNotExplainedByItsOwnTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStallFixture(t, "", nil)
	f.clock.QuietFor(46 * time.Minute)
	stream := f.confirm(t, f.watch("45m"))[intake.TriggerStalled]
	_, err := f.s.RouteExit(ctx, stream)
	fixturekit.Must(t, err)
	manager, err := f.repo.EnsureManager(ctx, fixturekit.Stream, f.clock.Now(), stallActor)
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "workstream-stall-notification", Revision: 1, Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.clock.Now(), Actor: trace.Actor{Kind: "service", ID: "events"}, Cause: stream.Task.Identity()}
	req := trace.TurnRequest{Header: h, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "workstream-stall-notification", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Resolve the confirmed workstream stall"}
	port := f.s.taskAdmission(f.repo)
	delivery, err := port.Reserve(ctx, *stream.Task, req)
	fixturekit.Must(t, err)
	queued, err := port.Enqueue(ctx, delivery.Reference)
	fixturekit.Must(t, err)
	manager, err = f.repo.ManagerThread(fixturekit.Stream)
	fixturekit.Must(t, err)
	fixturekit.Must(t, scheduler.Dispatch(ctx, f.repo, scheduler.Candidate{Project: f.repo.Project(), Workstream: fixturekit.Stream, Thread: manager, Turn: queued}, f.clock.Now()))
	w := f.watch("45m")
	for range 3 {
		if got := f.s.resolveTask(ctx, *stream.Task); got.Disposition != admission.Actionable || !got.Complete || !f.s.stalls.contains(*stream.Task) {
			t.Fatalf("the stall's own delivery explained it: %+v", got)
		}
		f.pass(t, w)
	}
	models := &fixturekit.ManagerTurns{}
	advice := 0
	runner := thread.Runner{Store: f.repo, Now: f.clock.Now, Assess: f.s.assessTurn(f.repo), Turns: models,
		Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" },
	}
	_, err = runner.RunNext(ctx, fixturekit.Stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	fixturekit.Must(t, err)
	manager, err = f.repo.ManagerThread(fixturekit.Stream)
	fixturekit.Must(t, err)
	reservations, err := f.repo.TaskDeliveries(fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(reservations) != 1 || reservations[0].Reference != delivery.Reference || len(manager.Turns) != 1 || manager.Turns[0].Request.Task != delivery.Reference ||
		manager.Turns[0].Response == nil || manager.Turns[0].Admission != nil || len(manager.Turns[0].Attempts) != 1 || advice != 1 || len(models.Calls()) != 1 {
		t.Fatalf("workstream decision delivery: reservations=%+v turns=%+v advice=%d models=%d", reservations, manager.Turns, advice, len(models.Calls()))
	}
}
