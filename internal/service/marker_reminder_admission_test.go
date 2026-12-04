package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestMarkerRemindersFollowTheCompletedRecoveryOnItsOriginalDelivery(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"resolve", "exhaust_and_reset"} {
		t.Run(scenario, func(t *testing.T) {
			markerReminderJourney(t, scenario == "exhaust_and_reset")
		})
	}
}

func markerReminderJourney(t *testing.T, reset bool) {
	t.Helper()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "marker-recovery")
	defer func() { repo.Close() }()
	cfg := f.s.about(repo)
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "dedupe", UnitMerged)
	onto := moveFeature(t, f, stream, map[string]string{fixturekit.MasonWrote: "package trace\n\n// landed\n"})
	m := execution.NewMasons(f.s.execution(), cfg, repo)
	lands := execution.NewForeman(m)
	fixturekit.Must(t, lands.RequestRebase(ctx, stream, "resume", onto))
	ops := intakefixture.UnitOperations(t, repo, stream, "resume", func(op coreadapter.Operation) (string, error) {
		in, err := execution.DecodeRebase(op)
		return in.Unit, err
	})
	if len(ops) != 1 {
		t.Fatalf("rebase operations=%d, want 1", len(ops))
	}
	result := settleOperation(t, f.s, repo, stream, ops[0].Operation, execution.NewRebaser(lands))
	if result.Outcome != "succeeded" {
		t.Fatalf("conflicted rebase: %+v", result)
	}
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	_, err = lands.Resolve(ctx, stream, "resume", state)
	fixturekit.Must(t, err)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	root := th.Turns[len(th.Turns)-1].Request
	if root.TurnID != execution.ResolveTurnID("resume", 1) || root.Task == (admission.Reference{}) {
		t.Fatalf("resolution root lacks supported rebase authority: %+v", root)
	}
	w, _, found, err := execution.NewUnitWorkspaces(cfg, repo).Find(ctx, stream, "resume")
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("resolution workspace is missing")
	}
	content, err := os.ReadFile(filepath.Join(w.Path, fixturekit.MasonWrote))
	fixturekit.Must(t, err)
	if !strings.Contains(string(content), "<<<<<<< ") {
		t.Fatalf("real rebase did not leave markers: %s", content)
	}
	_, err = repo.ClaimTurn(ctx, stream, root.AgentID, "interrupted-resolution", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.AbandonTurn(ctx, stream, root.AgentID, root.TurnID, f.clock.Now()))
	fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
	th, err = repo.Thread(stream, root.AgentID)
	fixturekit.Must(t, err)
	recovery := th.Turns[len(th.Turns)-1].Request
	if recovery.ParentTurn != root.TurnID || recovery.Task != root.Task || recovery.ID == root.ID {
		t.Fatalf("recovery lost original authority or distinct ancestry: %+v", recovery)
	}
	delivery, err := repo.TaskDelivery(root.Task)
	fixturekit.Must(t, err)
	reservations, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	starts := 0
	run := func(req trace.TurnRequest, resolve bool) trace.QueuedTurn {
		t.Helper()
		turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			if p.Task != req.Task {
				t.Fatalf("model received a different delivery: %+v", p.Task)
			}
			if err := p.BeforeStart(ctx, p.Task); err != nil {
				return coreadapter.SessionResult{}, err
			}
			starts++
			if resolve {
				fixturekit.Must(t, os.WriteFile(filepath.Join(w.Path, fixturekit.MasonWrote), []byte("package trace\n\n// resolved\n"), 0600))
			}
			return coreadapter.SessionResult{
				Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: req.TurnID},
				StartedAt: f.clock.Now(), FinalResponse: "Reported", ToolCounts: map[string]int{"file_write": 1, "done": 1},
				Outcome: &coreadapter.Outcome{Status: "done", Report: `{"outcome":"Resolved the unit"}`},
			}, nil
		})
		runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
		q, err := runner.RunNext(ctx, stream, root.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
		fixturekit.Must(t, err)
		if q.Request.ID != req.ID || q.Response == nil || q.CompletedAt.IsZero() || len(q.Attempts) != 1 {
			t.Fatalf("wrong or incomplete model execution: %+v", q)
		}
		attempt := q.Attempts[0]
		if attempt.FailureClass != "" || attempt.Retry != nil && (attempt.Retry.Retry || attempt.Retry.Kind != "") {
			t.Fatalf("successful continuation consumed an infrastructure retry: %+v", attempt)
		}
		_, err = runner.RunNext(ctx, stream, root.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
		if !errors.Is(err, trace.ErrNoTurn) {
			t.Fatalf("completed continuation remained executable: %v", err)
		}
		return q
	}
	parent := run(recovery, false)
	completed := []trace.QueuedTurn{parent}
	mismatched := parent.Request
	mismatched.ID, mismatched.TurnID, mismatched.Cause = "request_mismatched-reminder", "mismatched-reminder", parent.Response.ID
	for range 2 {
		requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).EnqueueTurn(ctx, mismatched), admission.Unknown)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := execution.NewMasons(f.s.execution(), cfg, repo).Pass(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("genuine pass error was swallowed: %v", err)
	}
	reminders := 2
	if reset {
		reminders = cfg.Mason.MaxCleanTurns
	}
	for n := 1; n <= reminders; n++ {
		for range 2 {
			fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
		}
		th, err = repo.Thread(stream, root.AgentID)
		fixturekit.Must(t, err)
		reminder := th.Turns[len(th.Turns)-1].Request
		if reminder.TurnID != fmt.Sprintf("%s-markers-%d", root.AgentID, parent.Sequence) ||
			reminder.Cause != parent.Response.ID || reminder.ParentTurn != parent.Request.TurnID ||
			reminder.Task != root.Task || reminder.ID == parent.Request.ID {
			t.Fatalf("marker reminder lost completed-parent ancestry or original delivery: %+v", reminder)
		}
		for _, done := range completed {
			if !reflect.DeepEqual(th.Turns[done.Sequence-1], done) {
				t.Fatalf("reminder changed completed effects of %s", done.Request.TurnID)
			}
		}
		current, err := repo.TaskDelivery(root.Task)
		fixturekit.Must(t, err)
		if !reflect.DeepEqual(current.Task, delivery.Task) || len(current.Continuations) != 1+n {
			t.Fatalf("reminder changed authority or duplicated a reservation: %+v", current)
		}
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
		fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
		if n == 1 {
			store, _, err := runtime.Open(runtime.Inputs{Config: cfg})
			fixturekit.Must(t, err)
			fixturekit.Must(t, store.SetPause(runtime.Pause{Target: factoryTarget, Mode: "soft", Source: "owner", Reason: "Hold queued reminder during restart"}))
			fixturekit.Must(t, store.Close())
			fixturekit.Must(t, repo.Close())
			f.start(t)
			f.stop(t)
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			store, _, err = runtime.Open(runtime.Inputs{Config: cfg})
			fixturekit.Must(t, err)
			fixturekit.Must(t, store.ClearPause(factoryTarget, "owner"))
			f.s.store = store
			t.Cleanup(func() { store.Close() })
			fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
		}
		parent = run(reminder, !reset && n == reminders)
		completed = append(completed, parent)
	}
	extra := 0
	if reset {
		for range 2 {
			fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
		}
		state, err = repo.Workflow(stream, trace.UnitSubject("resume"))
		fixturekit.Must(t, err)
		th, err = repo.Thread(stream, root.AgentID)
		fixturekit.Must(t, err)
		if state.Value != UnitContested || len(th.Turns) != int(parent.Sequence) || starts != 1+reminders {
			t.Fatalf("marker exhaustion changed the bound: state=%s turns=%d starts=%d", state.Value, len(th.Turns), starts)
		}
		ruling, api := f.s.execution().RecordContestedRuling(ctx, repo, stream, "resume", execution.ContestedRulingRequest{Decision: "revise", Note: "Resolve the remaining conflict in the existing workspace"}, ownerActor)
		if api != nil || ruling.Ruling.ResetTurn != parent.Sequence {
			t.Fatalf("recorded owner reset: %+v %v", ruling, api)
		}
		fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
		th, err = repo.Thread(stream, root.AgentID)
		fixturekit.Must(t, err)
		owner := th.Turns[len(th.Turns)-1].Request
		if owner.TurnID != fmt.Sprintf("%s-owner-revise-%d", root.AgentID, ruling.Ruling.ResetTurn) || owner.Task == root.Task || owner.Actor != ownerActor {
			t.Fatalf("owner revision lacks its recorded authority: %+v", owner)
		}
		parent = run(owner, false)
		completed = append(completed, parent)
		fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
		th, err = repo.Thread(stream, root.AgentID)
		fixturekit.Must(t, err)
		reminder := th.Turns[len(th.Turns)-1].Request
		if reminder.ParentTurn != owner.TurnID || reminder.Cause != parent.Response.ID || reminder.Task != owner.Task || reminder.ID == owner.ID {
			t.Fatalf("marker reset lost the new owner's delivery or ancestry: %+v", reminder)
		}
		parent = run(reminder, true)
		completed = append(completed, parent)
		renewed, err := repo.TaskDelivery(owner.Task)
		fixturekit.Must(t, err)
		if len(renewed.Continuations) != 1 || renewed.Continuations[0].ID != reminder.ID {
			t.Fatalf("owner reset duplicated a reminder reservation: %+v", renewed)
		}
		extra = 2
	}
	for range 2 {
		fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx))
	}
	state, err = repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	if state.Value != UnitChecking || starts != 1+reminders+extra {
		t.Fatalf("resolved reminder progress: state=%s model starts=%d, want checking and %d", state.Value, starts, 1+reminders+extra)
	}
	th, err = repo.Thread(stream, root.AgentID)
	fixturekit.Must(t, err)
	if len(th.Turns) != int(completed[0].Sequence)+reminders+extra {
		t.Fatalf("reminder requests/enqueues duplicated: %+v", th)
	}
	for _, done := range completed {
		if !reflect.DeepEqual(th.Turns[done.Sequence-1], done) {
			t.Fatalf("report collection changed completed effects of %s", done.Request.TurnID)
		}
	}
	after, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	current, err := repo.TaskDelivery(root.Task)
	fixturekit.Must(t, err)
	if len(after) != len(reservations)+extra/2 || len(current.Continuations) != 1+reminders || !reflect.DeepEqual(current.Task, delivery.Task) {
		t.Fatalf("reconciliation reset identity or duplicated reservations: deliveries=%d/%d task=%+v", len(after), len(reservations), current)
	}
	stale := parent.Request
	stale.ID, stale.TurnID = "request_stale-reminder", "stale-reminder"
	stale.Cause, stale.ParentTurn = parent.Response.ID, parent.Request.TurnID
	for range 2 {
		requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).EnqueueTurn(ctx, stale), admission.Obsolete)
	}
	still, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	if !reflect.DeepEqual(still, after) {
		t.Fatal("stale reminder reserved a request or changed original effects")
	}
	unchanged, err := repo.Thread(stream, root.AgentID)
	fixturekit.Must(t, err)
	if !reflect.DeepEqual(unchanged.Turns, th.Turns) {
		t.Fatal("stale reminder enqueued, started or consumed a retry")
	}
	transitions, err := trace.Read[trace.Transition](repo, stream)
	fixturekit.Must(t, err)
	reports := 0
	for _, tr := range transitions {
		if tr.Subject == trace.UnitSubject("resume") && tr.From == UnitImplementing && tr.To == UnitChecking && tr.Cause == parent.Response.ID {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("accepted resolved-report effects=%d, want 1", reports)
	}
	f.engine.Mu.Lock()
	defer f.engine.Mu.Unlock()
	for _, id := range f.engine.Runs {
		if id == root.TurnID || id == recovery.TurnID || strings.HasPrefix(id, root.AgentID+"-markers-") {
			t.Errorf("service restart duplicated a model start: %s", id)
		}
	}
}
