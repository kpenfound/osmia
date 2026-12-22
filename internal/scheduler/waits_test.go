package scheduler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type waitFixture struct {
	t         *testing.T
	scheduler *Scheduler
	epoch     time.Time
	elapsed   atomic.Int64
}

func newWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	f := &waitFixture{t: t, epoch: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	now := func() time.Time { return f.at(f.elapsed.Load()) }
	st, err := store.Open(t.Context(), t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Default()
	c := core.New(machine.Spine())
	runner := &turns.Runner{Store: st, Core: c, Config: cfg}
	runner.Register(turns.Type{Name: "manage", Role: "manager", Prepare: func(context.Context, store.Turn) (turns.Prepared, error) {
		return turns.Prepared{}, nil
	}})
	f.scheduler = &Scheduler{Store: st, Config: cfg, Core: c, Turns: runner, Flow: &flow.Factory{Store: st, Core: c}, Fleet: fleet.New(nil, 0, "", false, nil), Now: now}
	f.scheduler.Init()
	return f
}

func (f *waitFixture) at(seconds int64) time.Time {
	return f.epoch.Add(time.Duration(seconds) * time.Second)
}

func (f *waitFixture) update(fn func(*store.Tx) error) {
	f.t.Helper()
	if err := f.scheduler.Store.Update(f.t.Context(), fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *waitFixture) pass(ctx context.Context, seconds int64) {
	f.t.Helper()
	f.elapsed.Store(seconds)
	if err := f.scheduler.pass(ctx); err != nil {
		f.t.Fatal(err)
	}
}

func (f *waitFixture) history() []store.Timing {
	f.t.Helper()
	var waits []store.Timing
	if err := f.scheduler.Store.View(f.t.Context(), func(r *store.Reader) error {
		events, err := r.HistoryAfter(0, 500)
		for _, event := range events {
			if timing, ok := event.Timing(); ok && timing.Kind == store.TimingSchedulerWait {
				waits = append(waits, timing)
			}
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return waits
}

func TestCapacityWaitRequiresAnEligibleTurn(t *testing.T) {
	f := newWaitFixture(t)
	s := f.scheduler
	s.Config.Capacity.PerWorkstream = 1
	if _, err := s.Fleet.Connect(fleet.ConnectRequest{Name: "worker", Sandbox: "confined", Slots: 3}); err != nil {
		t.Fatal(err)
	}
	f.update(func(tx *store.Tx) error {
		offline := store.BuilderHost{Worker: "mac", Platform: "darwin/arm64", Environment: "simulator", BuilderID: "installation"}
		if err := tx.AdvertiseBuilder(offline.Worker, offline); err != nil {
			return err
		}
		if _, err := tx.Create(store.Subject{ID: "project", Kind: string(machine.Project)}, flow.ProjectData{
			BuilderHosts: []store.BuilderHost{offline},
		}); err != nil {
			return err
		}
		if _, err := tx.Create(store.Subject{ID: "stream", Kind: string(machine.Workstream), Project: "project"}, flow.WorkstreamData{
			BuilderHosts: map[string]store.BuilderHost{"placement-unavailable": offline},
		}); err != nil {
			return err
		}
		if _, err := tx.Create(store.Subject{ID: "held-project", Kind: string(machine.Project)}, flow.ProjectData{
			Storage: flow.ProjectStorage{State: "needs_repair"},
		}); err != nil {
			return err
		}
		for _, id := range []string{"running", "eligible", "blocked", "lane-busy", "storage-held", "provider-held", "placement-unavailable", "cancelled"} {
			if err := queueWorkstreamTurn(tx, id, f.at(60)); err != nil {
				return err
			}
		}
		_, err := tx.OpenDecision(store.Decision{ID: "decision", Subject: "blocked", Kind: string(machine.WorkStuck), Answerer: "owner"})
		return err
	})
	f.pass(t.Context(), 10)
	f.pass(t.Context(), 20)
	f.elapsed.Store(21)
	f.update(func(tx *store.Tx) error {
		turn, err := tx.Reader().Turn("cancelled")
		if err != nil {
			return err
		}
		turn.State, turn.Ended = store.TurnCancelled, tx.Now()
		return tx.SaveTurn(turn, store.TurnQueued)
	})
	f.pass(t.Context(), 22)
	f.update(func(tx *store.Tx) error {
		return tx.SetSetting(flow.PausedSetting, "true")
	})
	f.pass(t.Context(), 30)
	f.pass(t.Context(), 40)
	waits := f.history()
	if len(waits) != 2 {
		t.Fatalf("waits = %+v, want only the two eligible turns", waits)
	}
	assertCapacityWait(t, waits[0], "cancelled", "workstream-capacity", "cancelled", f.at(10), f.at(20), store.TimingPartial)
	assertCapacityWait(t, waits[1], "eligible", "workstream-capacity", "paused", f.at(10), f.at(22), store.TimingPartial)
}

func newNativeWaitFixture(t *testing.T, fleetNow func() time.Time) (*waitFixture, store.BuilderHost) {
	t.Helper()
	f := newWaitFixture(t)
	s := f.scheduler
	s.Core.Table.Blocks(machine.WorkStuck, "unit")
	s.Fleet = fleet.New(nil, 0, "", false, fleetNow)
	host := store.BuilderHost{Worker: "mac", Platform: "darwin/arm64", Environment: "darwin/ios", BuilderID: "installation"}
	if _, err := s.Fleet.Connect(fleet.ConnectRequest{
		Name: host.Worker, Identity: fleet.Identity{Platform: host.Platform, BuilderID: host.BuilderID},
		Sandbox: config.SandboxSbx, BuilderHost: host.Environment, Slots: 1,
	}); err != nil {
		t.Fatal(err)
	}
	s.Turns.Register(turns.Type{Name: "implement", Role: "builder", Prepare: func(context.Context, store.Turn) (turns.Prepared, error) {
		return turns.Prepared{}, nil
	}})
	f.update(func(tx *store.Tx) error {
		if err := tx.AdvertiseBuilder(host.Worker, host); err != nil {
			return err
		}
		if _, err := tx.Create(store.Subject{ID: "project", Kind: string(machine.Project)}, flow.ProjectData{
			BuilderHosts: []store.BuilderHost{host},
		}); err != nil {
			return err
		}
		if _, err := tx.Create(store.Subject{ID: "stream", Kind: string(machine.Workstream), Project: "project"}, flow.WorkstreamData{
			BuilderHosts: map[string]store.BuilderHost{"unit": host},
		}); err != nil {
			return err
		}
		return queueWorkstreamTurn(tx, "unit", time.Time{})
	})
	occupied, present := s.Fleet.ReserveFor(host.Worker, false, host)
	if occupied == nil || !present {
		t.Fatal("could not occupy the native slot")
	}
	f.pass(t.Context(), 10)
	f.pass(t.Context(), 20)
	occupied.Release()
	return f, host
}

func TestNativeCapacityWaitEndsAtTheCommittedClaim(t *testing.T) {
	for _, outcome := range []string{"dispatched", "paused", "ineligible", "cancelled", "observation-ended"} {
		t.Run(outcome, func(t *testing.T) {
			f, host := newNativeWaitFixture(t, nil)
			s := f.scheduler
			ctx, cancel := context.WithCancel(t.Context())
			defer s.done.Wait()
			defer cancel()
			if outcome == "observation-ended" {
				implement := s.Turns.Types["implement"]
				implement.Started = func(*store.Tx, *store.Turn) error {
					return errors.New("claim failed")
				}
				s.Turns.Register(implement)
			}
			var observations []store.Timing
			f.elapsed.Store(30)
			f.update(func(tx *store.Tx) error {
				queued, err := tx.Reader().Turn("unit")
				if err != nil {
					return err
				}
				observations, err = s.placeTurns(ctx, []store.Turn{queued}, nil, nil,
					map[string]store.BuilderHost{queued.ID: host}, nil, map[string]bool{}, map[string]int{}, 0)
				if err != nil {
					return err
				}
				f.elapsed.Store(40)
				switch outcome {
				case "paused":
					return tx.SetSetting(flow.PausedSetting, "true")
				case "ineligible":
					return tx.AdvertiseBuilder(host.Worker, store.BuilderHost{})
				case "cancelled":
					queued.State, queued.Ended = store.TurnCancelled, tx.Now()
					return tx.SaveTurn(queued, store.TurnQueued)
				}
				return nil
			})
			s.recordWaits(ctx, observations, "ineligible")

			end, coverage, state, attempt := f.at(20), store.TimingPartial, store.TurnQueued, 0
			switch outcome {
			case "dispatched":
				offer := claimWaitWorker(t, ctx, s.Fleet, host.Worker)
				end, coverage, state, attempt = f.at(40), store.TimingComplete, store.TurnRunning, 1
				defer func() {
					if err := s.Fleet.Finish(host.Worker, offer.Turn, fleet.Outcome{}); err != nil {
						t.Error(err)
					}
				}()
			case "cancelled":
				state = store.TurnCancelled
			}
			if outcome != "dispatched" {
				s.done.Wait()
			}
			if err := s.Store.View(ctx, func(r *store.Reader) error {
				turn, err := r.Turn("unit")
				if err == nil && (turn.State != state || turn.Attempt != attempt) {
					t.Errorf("turn state = %s, attempt = %d, want %s on attempt %d", turn.State, turn.Attempt, state, attempt)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			waits := f.history()
			if len(waits) != 1 {
				t.Fatalf("waits = %+v, want one closed observation", waits)
			}
			assertCapacityWait(t, waits[0], "unit", "compatible-slot", outcome, f.at(10), end, coverage)
		})
	}
}

func TestAnExpiringNativeLeaseEndsCapacityEvidence(t *testing.T) {
	epoch := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var reads int
	var expiring bool
	f, _ := newNativeWaitFixture(t, func() time.Time {
		if expiring {
			reads++
			if reads > 1 {
				return epoch.Add(fleet.Lease)
			}
		}
		return epoch
	})
	expiring = true
	f.pass(t.Context(), 30)
	waits := f.history()
	if len(waits) != 1 {
		t.Fatalf("waits = %+v, want one partial observation", waits)
	}
	assertCapacityWait(t, waits[0], "unit", "compatible-slot", "ineligible", f.at(10), f.at(20), store.TimingPartial)
	if err := f.scheduler.Store.View(t.Context(), func(r *store.Reader) error {
		decisions, err := r.OpenDecisionsOn("unit")
		if err == nil && (len(decisions) != 1 || decisions[0].Kind != string(machine.WorkStuck)) {
			t.Errorf("decisions = %+v, want a work-stuck decision for the unavailable placement", decisions)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func assertCapacityWait(t *testing.T, wait store.Timing, turn, cause, outcome string, start, end time.Time, coverage store.TimingCoverage) {
	t.Helper()
	if wait.Turn != turn || !wait.Start.Equal(start) || !wait.End.Equal(end) || wait.Fields["cause"] != cause || wait.Fields["outcome"] != outcome || wait.Coverage != coverage {
		t.Errorf("wait = %+v, want %s %s %s (%s) from %s to %s", wait, turn, cause, outcome, coverage, start, end)
	}
}

func queueWorkstreamTurn(tx *store.Tx, id string, holdUntil time.Time) error {
	turn := store.Turn{ID: id, Subject: id, Thread: id, Project: "project", Workgroup: "group", Workstream: "stream", Type: "implement", Role: "builder"}
	switch id {
	case "lane-busy":
		turn.Thread = "running"
	case "storage-held":
		turn.Project = "held-project"
	case "provider-held":
		turn.NotBefore = holdUntil
	}
	if _, err := tx.Create(store.Subject{ID: id, Kind: "unit", Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream}, nil); err != nil {
		return err
	}
	queued, err := tx.QueueTurn(turn)
	if err != nil || id != "running" {
		return err
	}
	queued.State, queued.Started, queued.Attempt = store.TurnRunning, tx.Now(), 1
	return tx.SaveTurn(queued, store.TurnQueued)
}

func TestAProviderRequeueStartsAFreshCapacityObservation(t *testing.T) {
	f := newWaitFixture(t)
	s := f.scheduler
	worker, err := s.Fleet.Connect(fleet.ConnectRequest{Name: "worker", Sandbox: "confined", Slots: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer s.done.Wait()
	defer cancel()
	f.update(func(tx *store.Tx) error {
		_, err := tx.QueueTurn(store.Turn{ID: "turn", Subject: "subject", Thread: "role-thread", Role: "manager", Type: "manage", Note: "private note"})
		return err
	})
	occupied := s.Fleet.Reserve(worker, false)
	f.pass(ctx, 10)
	occupied.Release()
	f.pass(ctx, 20)
	first := claimWaitWorker(t, ctx, s.Fleet, worker)
	f.elapsed.Store(30)
	if err := s.Fleet.Finish(worker, first.Turn, fleet.Outcome{Limit: &fleet.Limit{Until: f.at(60), Why: "private limit reason"}}); err != nil {
		t.Fatal(err)
	}
	s.done.Wait()
	occupied = s.Fleet.Reserve(worker, false)
	f.pass(ctx, 40)
	f.pass(ctx, 70)
	occupied.Release()
	f.pass(ctx, 80)
	second := claimWaitWorker(t, ctx, s.Fleet, worker)
	if err := s.Fleet.Finish(worker, second.Turn, fleet.Outcome{}); err != nil {
		t.Fatal(err)
	}
	waits := f.history()
	if len(waits) != 2 {
		t.Fatalf("waits = %+v, want one before each dispatch", waits)
	}
	assertCapacityWait(t, waits[0], "turn", "compatible-slot", "dispatched", f.at(10), f.at(20), store.TimingComplete)
	assertCapacityWait(t, waits[1], "turn", "compatible-slot", "dispatched", f.at(70), f.at(80), store.TimingComplete)
}

func TestRecoveryDoesNotExtendAPreviousCapacityObservation(t *testing.T) {
	f := newWaitFixture(t)
	s := f.scheduler
	f.update(func(tx *store.Tx) error {
		_, err := tx.QueueTurn(store.Turn{ID: "turn", Subject: "subject", Thread: "role-thread", Role: "manager", Type: "manage"})
		return err
	})
	f.pass(t.Context(), 10)
	f.pass(t.Context(), 20)
	restarted := &Scheduler{Store: s.Store, Config: s.Config, Turns: s.Turns, Core: s.Core, Flow: s.Flow, Fleet: s.Fleet, Now: s.Now}
	restarted.Init()
	if err := restarted.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.scheduler = restarted
	f.pass(t.Context(), 90)
	f.pass(t.Context(), 100)
	f.update(func(tx *store.Tx) error { return tx.SetSetting(flow.PausedSetting, "true") })
	f.pass(t.Context(), 110)
	waits := f.history()
	if len(waits) != 1 {
		t.Fatalf("waits = %+v, want one observation from the restarted scheduler", waits)
	}
	assertCapacityWait(t, waits[0], "turn", "global-capacity", "paused", f.at(90), f.at(100), store.TimingPartial)
}

func claimWaitWorker(t *testing.T, ctx context.Context, placement *fleet.Fleet, worker string) *fleet.Offer {
	t.Helper()
	offer, err := placement.Claim(ctx, worker, time.Second)
	if err != nil || offer == nil || offer.Attempt != 1 {
		t.Fatalf("worker offer = %v, %v, want a turn on attempt 1", offer, err)
	}
	return offer
}
