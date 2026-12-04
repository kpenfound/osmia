package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/reconcile"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDeferredClaimReleasesCapacityForLaterValidTurn(t *testing.T) {
	ctx := context.Background()
	f, repo := setup(t, "worker")
	defer repo.Close()
	f.queue(t, repo, "worker", "unknown")
	f.queue(t, repo, "worker", "valid")
	at := f.clock.Now()
	_, err := repo.ClaimTurn(ctx, stream, "worker", "claim", "/owned/session", at)
	must(t, err)
	_, err = repo.SettleTurnAdmission(ctx, stream, "worker", "unknown", "claim", admission.Assessment{Disposition: admission.Unknown, Explanation: "authority unavailable", NextObservation: at.Add(time.Hour)}, at)
	must(t, err)
	calls := 0
	controller := f.controllerWith(t, repo, turnsFunc(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		calls++
		if p.Scope.Turn != "valid" {
			t.Errorf("unexpected turn %s", p.Scope.Turn)
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "live"}}, nil
	}), Options{Capacity: &config.Capacity{Masons: 1, PerWorkstream: 1}})
	must(t, controller.Pass(ctx))
	th, err := repo.Thread(stream, "worker")
	must(t, err)
	if calls != 1 || th.Active != "" || th.Turns[1].CompletedAt.IsZero() || !th.Turns[0].CompletedAt.IsZero() {
		t.Fatalf("deferred work obstructed valid work: %+v calls %d", th, calls)
	}
}

func TestWorkObservationUsesReconcilerFailurePolicyAndDurableBackoff(t *testing.T) {
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	limit := reconcile.NewGiveUpLimit(time.Hour)
	for _, scenario := range []struct {
		name    string
		age     time.Duration
		bounded bool
		retry   time.Time
		want    string
	}{
		{"young bounded failure streak", time.Minute, true, time.Time{}, "pending"},
		{"bounded terminal handling", 2 * time.Hour, true, time.Time{}, "terminal_handling"},
		{"unbounded operation", 2 * time.Hour, false, time.Time{}, "pending"},
		{"durable retry backoff", 2 * time.Hour, true, now.Add(time.Minute), "backoff"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			record := trace.OperationRecord{RetryAt: scenario.retry}
			for range reconcile.GiveUpFailures {
				record.History = append(record.History, trace.OperationAction{Kind: reconcile.RetryAction, At: now.Add(-scenario.age), Failure: "engine unavailable"})
			}
			status := reconcile.AssessOperation(record, now, scenario.bounded, limit)
			if status.State != scenario.want {
				t.Fatalf("reconciler policy: %+v", status)
			}
			observation := AssessWork(WorkObservation{Complete: true, Operations: []ObservedOperation{{Record: record, Bounded: scenario.bounded, Limit: limit}}}, now)
			if observation.Unexplained || observation.Disposition != admission.Pending || !observation.Complete {
				t.Fatalf("known operation handling became a stall: %+v", observation)
			}
		})
	}
	unknown := AssessWork(WorkObservation{Complete: false}, now)
	if unknown.Disposition != admission.Unknown || unknown.Unexplained {
		t.Fatalf("failed observation: %+v", unknown)
	}
}

func TestWorkObservationDoesNotAgeOutQueuedWorkOrReservations(t *testing.T) {
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	for _, observed := range []WorkObservation{
		{Complete: true, Threads: []trace.Thread{{Turns: []trace.QueuedTurn{{Request: trace.TurnRequest{Header: trace.Header{At: now.Add(-24 * time.Hour)}}}}}}},
		{Complete: true, Capacity: true}, {Complete: true, Reserved: true}, {Complete: true, External: true},
		{Complete: true, Owner: true}, {Complete: true, Paused: true}, {Complete: true, Dependency: true},
	} {
		if got := AssessWork(observed, now); got.Unexplained || got.Disposition != admission.Pending {
			t.Fatalf("legitimate wait: %+v", got)
		}
	}
	if got := AssessWork(WorkObservation{Complete: true}, now); !got.Unexplained || !got.Complete {
		t.Fatalf("complete unexplained observation: %+v", got)
	}
}

func TestWorkWaitReadsLiveCapacityAndReservations(t *testing.T) {
	_, repo := setup(t, "worker")
	defer repo.Close()
	pool := &Shared{}
	limits := &config.Capacity{Masons: 1, PerWorkstream: 1}
	if capacity, reserved := pool.WorkWait(project, stream, "mason", limits); capacity || reserved {
		t.Fatalf("idle pool: capacity %v reserved %v", capacity, reserved)
	}
	release, ok, err := pool.TryReserve(repo, stream, "mason", "worker", limits)
	must(t, err)
	if !ok {
		t.Fatal("idle slot was refused")
	}
	if capacity, reserved := pool.WorkWait(project, stream, "mason", limits); !capacity || !reserved {
		t.Fatalf("held slot: capacity %v reserved %v", capacity, reserved)
	}
	release()
	if capacity, reserved := pool.WorkWait(project, stream, "mason", limits); capacity || reserved {
		t.Fatalf("released slot: capacity %v reserved %v", capacity, reserved)
	}
	limits.Masons = 0
	if capacity, _ := pool.WorkWait(project, stream, "mason", limits); !capacity {
		t.Fatal("disabled role has capacity")
	}
}
