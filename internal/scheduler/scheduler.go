// Package scheduler starts work: it runs queued turns and pending operations
// when the readiness check allows, within capacity, starts ready designs from
// the factory queue while fewer workgroups are active than the configured
// minimum, holding the queue at a first ready design whose start is refused,
// and applies the stuck policy on a timer. It is the one place that decides whether work may run
// now.
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/initiative"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// Scheduler runs the factory's work.
type Scheduler struct {
	Store  *store.Store
	Core   *core.Core
	Config *config.Config
	Turns  *turns.Runner
	Flow   *flow.Factory
	Log    *slog.Logger
	Now    func() time.Time
	// Tick is how often the scheduler looks for work when nothing woke it,
	// and Sweep how often it applies the stuck policy and removes the
	// files of deleted work.
	Tick  time.Duration
	Sweep time.Duration
	Fleet *fleet.Fleet

	mu      sync.Mutex
	running map[string]running
	wake    chan struct{}
	done    sync.WaitGroup
	waits   map[string]store.Timing
}

type running struct {
	cancel context.CancelFunc
	lane   string
}

func lane(turn store.Turn) string {
	if turn.Role == "architect" && turn.Workgroup != "" {
		return turn.Workgroup + "/architect"
	}
	if turn.Type == "initiative" {
		return turn.Project + "/advocate"
	}
	return turn.Thread
}

// Init prepares the scheduler before the service starts accepting requests.
func (s *Scheduler) Init() {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Tick <= 0 {
		s.Tick = 2 * time.Second
	}
	if s.Sweep <= 0 {
		s.Sweep = 30 * time.Second
	}
	s.running = map[string]running{}
	s.wake = make(chan struct{}, 1)
}

// Limit is the most sessions the service runs at once: the machines' slots
// together, capped by capacity.turns. A turn past it stays queued.
func (s *Scheduler) Limit() int { return min(s.Fleet.Slots(), s.Config.Capacity.Turns) }

// Wake asks the scheduler to look for work now.
func (s *Scheduler) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Recover returns work a stopped service left running to the queue: a
// running turn is queued again and a running operation is pending again. An
// operation's action finds what its earlier attempt already did.
func (s *Scheduler) Recover(ctx context.Context) error {
	return s.Store.Update(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		active, err := r.ActiveTurns()
		if err != nil {
			return err
		}
		for _, turn := range active {
			if turn.State != store.TurnRunning {
				continue
			}
			turn.State, turn.Started = store.TurnQueued, time.Time{}
			if turn.Attempt > 0 {
				turn.Attempt--
			}
			if err := tx.SaveTurn(turn, store.TurnRunning); err != nil {
				return err
			}
		}
		operations, err := r.ActiveOperations()
		if err != nil {
			return err
		}
		for _, op := range operations {
			if op.State != store.OperationRunning {
				continue
			}
			op.State = store.OperationPending
			if op.Attempts > 0 {
				op.Attempts--
			}
			if err := tx.SaveOperation(op, store.OperationRunning); err != nil {
				return err
			}
		}
		return nil
	})
}

// Run schedules work until the context ends, then waits for what it started.
func (s *Scheduler) Run(ctx context.Context) error {
	if err := s.Recover(ctx); err != nil {
		return err
	}
	s.Store.Subscribe(func(store.Change) { s.Wake() })
	tick := time.NewTicker(s.Tick)
	defer tick.Stop()
	var swept time.Time
	for {
		if now := s.Now(); now.Sub(swept) >= s.Sweep {
			swept = now
			s.sweep(ctx)
		}
		if err := s.pass(ctx); err != nil && ctx.Err() == nil {
			s.Log.Error("scheduling pass failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			s.mu.Lock()
			for _, job := range s.running {
				job.cancel()
			}
			s.mu.Unlock()
			s.done.Wait()
			s.recordWaits(context.WithoutCancel(ctx), nil, "shutdown")
			return nil
		case <-s.wake:
		case <-tick.C:
		}
	}
}

func (s *Scheduler) sweep(ctx context.Context) {
	err := s.Store.Update(ctx, func(tx *store.Tx) error {
		if err := s.Flow.Drift(tx, s.Now()); err != nil {
			return err
		}
		_, _, err := s.Core.Sweep(tx, s.Now())
		return err
	})
	if err != nil && ctx.Err() == nil {
		s.Log.Error("stuck policy sweep failed", "error", err.Error())
	}
	if err := s.Flow.Sweep(ctx); err != nil && ctx.Err() == nil {
		s.Log.Error("cleanup of deleted work failed", "error", err.Error())
	}
}

func watch(action string) bool { return strings.HasPrefix(action, "watch-") }

func storageHolds(r *store.Reader) (map[string]bool, error) {
	held := map[string]bool{}
	projects, err := r.ByKind(string(machine.Project))
	if err != nil {
		return nil, err
	}
	for _, project := range projects {
		var data flow.ProjectData
		if err := project.Decode(&data); err != nil {
			return nil, err
		}
		if data.Storage.Held() {
			held[project.ID] = true
		}
	}
	if len(held) == 0 {
		return held, nil
	}
	waits := func(id string) bool { return held[id] }
	groups, err := r.ByKind(string(machine.Workgroup))
	if err != nil {
		return nil, err
	}
	for _, s := range groups {
		var group flow.WorkgroupData
		if err := s.Decode(&group); err != nil {
			return nil, err
		}
		held[s.ID] = slices.ContainsFunc(group.References, waits)
	}
	designs, err := r.ByKind(string(machine.Design))
	if err != nil {
		return nil, err
	}
	for _, s := range designs {
		var design flow.DesignData
		if err := s.Decode(&design); err != nil {
			return nil, err
		}
		held[s.ID] = slices.ContainsFunc(design.Projects, waits) || slices.ContainsFunc(design.Opened, waits)
	}
	return held, nil
}

func (s *Scheduler) pass(ctx context.Context) error {
	var observations []store.Timing
	outcome := "observation-ended"
	defer func() {
		if ctx.Err() == nil {
			s.recordWaits(context.WithoutCancel(ctx), observations, outcome)
		}
	}()
	var (
		turnsNow   []store.Turn
		due        []string
		operations []store.Operation
		blocked    = map[string]bool{}
		hosts      = map[string]store.BuilderHost{}
		denied     = map[string]bool{}
		held       map[string]bool
	)
	err := s.Store.View(ctx, func(r *store.Reader) (err error) {
		if turnsNow, err = r.ActiveTurns(); err != nil {
			return err
		}
		if due, err = r.DueInitiatives(s.Now()); err != nil {
			return err
		}
		if operations, err = r.ActiveOperations(); err != nil {
			return err
		}
		if held, err = storageHolds(r); err != nil {
			return err
		}
		for _, turn := range turnsNow {
			if turn.State != store.TurnQueued || turn.Role == "manager" || turn.Role == "designer" || turn.Role == "advocate" {
				continue
			}
			subject, err := r.Subject(turn.Subject)
			if err != nil {
				blocked[turn.ID] = true
				continue
			}
			if subject.Kind == string(machine.Workgroup) && turn.Workstream != "" {
				subject.Workstream, subject.Project = turn.Workstream, turn.Project
			}
			why, err := s.Core.Blocked(r, subject)
			if err != nil {
				return err
			}
			if why != "" {
				blocked[turn.ID] = true
				continue
			}
			host, allowed, err := s.Flow.Placement(r, turn)
			if err != nil {
				return err
			}
			hosts[turn.ID], denied[turn.ID] = host, !allowed
		}
		return nil
	})
	if err != nil {
		return err
	}
	live := map[string]bool{}
	turnsRunning, perWorkstream, threads := 0, map[string]int{}, map[string]bool{}
	for _, turn := range turnsNow {
		live[turn.ID] = true
		if turn.State == store.TurnRunning {
			turnsRunning++
			perWorkstream[turn.Workstream]++
			threads[lane(turn)] = true
		}
	}
	busy := map[string]bool{}
	for _, op := range operations {
		live[op.ID] = true
		if op.State != store.OperationRunning {
			continue
		}
		if !watch(op.Action) {
			busy[op.Workstream] = true
		}
	}
	s.mu.Lock()
	for id, job := range s.running {
		if !live[id] {
			job.cancel()
			if job.lane != "" {
				turnsRunning++
				threads[job.lane] = true
			}
		}
	}
	for _, turn := range turnsNow {
		if _, launched := s.running[turn.ID]; launched && turn.State == store.TurnQueued {
			turnsRunning++
			perWorkstream[turn.Workstream]++
			threads[lane(turn)] = true
		}
	}
	s.mu.Unlock()
	if err := s.Flow.RefreshQueueHolds(ctx); err != nil {
		return err
	}
	var paused string
	if err := s.Store.View(ctx, func(r *store.Reader) (err error) {
		paused, err = r.Setting(flow.PausedSetting)
		return err
	}); err != nil {
		return err
	}
	if paused == "true" {
		outcome = "paused"
		return nil
	}
	if len(due) > 0 {
		var queued []store.Turn
		if err := s.Store.Update(ctx, func(tx *store.Tx) (err error) { queued, err = initiative.Queue(tx, due); return }); err != nil {
			return err
		}
		turnsNow = append(turnsNow, queued...)
	}

	observations, err = s.placeTurns(ctx, turnsNow, held, blocked, hosts, denied, threads, perWorkstream, turnsRunning)
	if err != nil {
		return err
	}
	outcome = "ineligible"
	now := s.Now()
	for _, op := range operations {
		if held[op.Project] || op.Action == "seal" && held[op.Workgroup] {
			continue
		}
		if op.State != store.OperationPending || op.Retry.After(now) {
			continue
		}
		if !watch(op.Action) && busy[op.Workstream] {
			continue
		}
		if !watch(op.Action) {
			busy[op.Workstream] = true
		}
		s.launch(ctx, op.ID, "", func(ctx context.Context) {
			if err := s.operate(ctx, op.ID); err != nil && ctx.Err() == nil {
				s.Log.Error("operation did not run", "operation", op.ID, "action", op.Action, "error", err.Error())
			}
		})
	}
	return s.refill(ctx)
}

func (s *Scheduler) placeTurns(ctx context.Context, queued []store.Turn, held, blocked map[string]bool, hosts map[string]store.BuilderHost, denied, threads map[string]bool, perWorkstream map[string]int, running int) ([]store.Timing, error) {
	var observations []store.Timing
	limit := s.Limit()
	for _, turn := range queued {
		if held[turn.Project] || turn.Type == "design" && held[turn.Subject] || turn.Workstream != "" && held[turn.Workgroup] {
			continue
		}
		now, thread := s.Now(), lane(turn)
		if turn.State != store.TurnQueued || blocked[turn.ID] || threads[thread] || turn.NotBefore.After(now) {
			continue
		}
		var cause string
		switch {
		case running >= limit:
			cause = "global-capacity"
		case turn.Workstream != "" && turn.Role != "manager" && perWorkstream[turn.Workstream] >= s.Config.Capacity.PerWorkstream:
			cause = "workstream-capacity"
		}
		host := hosts[turn.ID]
		available := !denied[turn.ID]
		if available && cause == "" {
			var slot *fleet.Slot
			slot, available = s.Fleet.ReserveFor(turn.Client, s.Turns.Types[turn.Type].UsesGit(), host)
			if slot != nil {
				if s.launchTurn(ctx, turn, thread, slot, host, s.waits[turn.ID]) {
					delete(s.waits, turn.ID)
					running++
					perWorkstream[turn.Workstream]++
					threads[thread] = true
				}
				continue
			}
		} else if available && host.Environment != "" {
			available = s.Fleet.Supports(host)
		}
		if !available {
			if cause != "" {
				continue
			}
			if err := s.Store.Update(ctx, func(tx *store.Tx) error {
				current, err := tx.Reader().Turn(turn.ID)
				if err != nil || current.State != store.TurnQueued {
					return err
				}
				selected, _, err := s.Flow.Placement(tx.Reader(), current)
				if err != nil || selected != host {
					return err
				}
				why := "temporarily unavailable"
				if denied[turn.ID] {
					why = "no longer authorized"
				}
				return s.Flow.Unavailable(tx, current, fmt.Sprintf("Builder environment %s on %s is %s.", host.Environment, host.Worker, why))
			}); err != nil {
				return observations, err
			}
			continue
		}
		if cause == "" {
			cause = "compatible-slot"
		}
		observations = append(observations, store.Timing{
			Kind: store.TimingSchedulerWait, Coverage: store.TimingComplete,
			Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Subject: turn.Subject,
			Turn: turn.ID, Type: turn.Type, Role: turn.Role, Start: now, End: now,
			Fields: map[string]string{"cause": cause},
		})
	}
	return observations, nil
}

func (s *Scheduler) launchTurn(ctx context.Context, turn store.Turn, thread string, slot *fleet.Slot, host store.BuilderHost, wait store.Timing) bool {
	started := s.launch(ctx, turn.ID, thread, func(ctx context.Context) {
		defer slot.Release()
		if err := s.runTurn(ctx, turn.ID, slot, host, wait); err != nil && ctx.Err() == nil {
			s.Log.Error("turn did not run", "turn", turn.ID, "type", turn.Type, "error", err.Error())
		}
	})
	if !started {
		slot.Release()
	}
	return started
}

func (s *Scheduler) refill(ctx context.Context) error {
	minimum := s.Config.Capacity.MinActiveWorkgroups
	for {
		var due string
		err := s.Store.View(ctx, func(r *store.Reader) (err error) {
			due, err = flow.NextRefill(r, minimum)
			return err
		})
		if err != nil || due == "" {
			return err
		}
		var item string
		err = s.Store.Update(ctx, func(tx *store.Tx) (err error) {
			item, err = s.Flow.Refill(tx, minimum)
			return err
		})
		var refused *core.Refused
		switch {
		case errors.As(err, &refused):
			return s.Store.Update(ctx, func(tx *store.Tx) error { return s.Flow.HoldQueue(tx, item) })
		case err != nil || item == "":
			return err
		}
	}
}

func (s *Scheduler) launch(ctx context.Context, id, lane string, run func(context.Context)) bool {
	s.mu.Lock()
	if _, already := s.running[id]; already {
		s.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(ctx)
	s.running[id] = running{cancel, lane}
	s.mu.Unlock()
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
			cancel()
			s.Wake()
		}()
		run(ctx)
	}()
	return true
}

func (s *Scheduler) runTurn(ctx context.Context, id string, slot *fleet.Slot, host store.BuilderHost, wait store.Timing) error {
	var turn store.Turn
	outcome := "ineligible"
	err := s.Store.Update(ctx, func(tx *store.Tx) error {
		paused, err := tx.Reader().Setting(flow.PausedSetting)
		if err != nil {
			return err
		}
		if paused == "true" {
			outcome = "paused"
			return nil
		}
		queued, err := tx.Reader().Turn(id)
		if err != nil || queued.State != store.TurnQueued {
			return err
		}
		selected, allowed, err := s.Flow.Placement(tx.Reader(), queued)
		if err != nil || !allowed || selected != host {
			return err
		}
		turn = queued
		if turn.Workstream != "" && turn.Outcome == "" {
			ws, err := tx.Reader().Subject(turn.Workstream)
			if err != nil {
				return err
			}
			data, err := flow.Workstream(ws)
			if err != nil {
				return err
			}
			turn.IntentRevision = data.IntentRevision
		}
		if host.Environment != "" {
			if err := tx.Append(store.Event{Subject: turn.Subject, Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Actor: "scheduler", Kind: "builder-dispatch", Summary: fmt.Sprintf("Assigned %s to %s on %s under host confinement", turn.ID, host.Environment, host.Worker)}); err != nil {
				return err
			}
		}
		return s.Turns.Claim(tx, &turn)
	})
	claimed := err == nil && turn.State == store.TurnRunning
	if wait.Turn != "" {
		switch {
		case claimed:
			wait.End = turn.Started
			outcome = "dispatched"
		case err != nil:
			outcome = "observation-ended"
		}
		if !claimed {
			wait.Coverage = store.TimingPartial
		}
		wait.Fields["outcome"] = outcome
		s.storeWaits(context.WithoutCancel(ctx), []store.Timing{wait})
	}
	if !claimed {
		return err
	}
	return s.Turns.Run(ctx, turn, slot)
}

func (s *Scheduler) operate(ctx context.Context, id string) error {
	var op store.Operation
	err := s.Store.Update(ctx, func(tx *store.Tx) (err error) {
		if op, err = tx.Reader().Operation(id); err != nil {
			return err
		}
		op.State, op.Attempts = store.OperationRunning, op.Attempts+1
		return tx.SaveOperation(op, store.OperationPending)
	})
	if err != nil {
		return err
	}
	action, ok := s.Flow.Action(op.Action)
	var result any
	var runErr error
	began := s.Now()
	if !ok {
		runErr = fmt.Errorf("no action implements %s", op.Action)
	} else {
		result, runErr = action(ctx, op)
	}
	if ctx.Err() != nil {
		return nil
	}
	return s.Store.Update(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		current, err := tx.Reader().Operation(id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.State != store.OperationRunning {
			return nil
		}
		if !watch(current.Action) {
			if err := s.Flow.Ran(tx, current.Workstream, s.Now().Sub(began)); err != nil {
				return err
			}
		}
		var later *flow.Later
		switch {
		case errors.As(runErr, &later):
			current.State, current.Attempts, current.Retry, current.Error = store.OperationPending, current.Attempts-1, tx.Now().Add(later.After), later.Why
			return tx.SaveOperation(current, store.OperationRunning)
		case runErr == nil:
			data, err := json.Marshal(result)
			if err != nil {
				return err
			}
			current.State, current.Result, current.Error, current.Ended = store.OperationSucceeded, data, "", tx.Now()
			if err := s.Flow.FinishOperation(tx, current, store.OperationRunning, "succeeded"); err != nil {
				return err
			}
			if err := tx.Append(store.Event{Project: current.Project, Workgroup: current.Workgroup, Workstream: current.Workstream, Subject: current.Subject, Kind: "operation", Actor: "service", Summary: current.Action + " succeeded", Body: facts(current, "succeeded")}); err != nil {
				return err
			}
			return s.Flow.OperationEnded(tx, current)
		}
		current.Error = runErr.Error()
		summary := fmt.Sprintf("%s failed (attempt %d): %s", current.Action, current.Attempts, current.Error)
		if current.Attempts <= s.Config.Budget.Retries {
			current.State, current.Retry = store.OperationPending, tx.Now().Add(time.Duration(current.Attempts)*5*time.Second)
			if err := tx.SaveOperation(current, store.OperationRunning); err != nil {
				return err
			}
			return tx.Append(store.Event{Project: current.Project, Workgroup: current.Workgroup, Workstream: current.Workstream, Subject: current.Subject, Kind: "operation-retry", Actor: "service", Summary: summary, Body: facts(current, "retry")})
		}
		current.State, current.Ended = store.OperationFailed, tx.Now()
		if err := s.Flow.FinishOperation(tx, current, store.OperationRunning, "failed"); err != nil {
			return err
		}
		if err := tx.Append(store.Event{Project: current.Project, Workgroup: current.Workgroup, Workstream: current.Workstream, Subject: current.Subject, Kind: "operation-failed", Actor: "service", Summary: summary, Body: facts(current, "failed")}); err != nil {
			return err
		}
		_, err = s.Core.Open(tx, core.Ask{Kind: machine.WorkStuck, Subject: current.Subject,
			Question: fmt.Sprintf("The %s operation failed %d times and will not run again by itself.", current.Action, current.Attempts), Detail: current.Error})
		return err
	})
}

func facts(op store.Operation, outcome string) json.RawMessage {
	data, _ := json.Marshal(map[string]any{"operation": op.ID, "action": op.Action, "attempt": op.Attempts, "outcome": outcome, "started": op.Started})
	return data
}
