package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func (k *followUpKit) contestWatch(t *testing.T, kind string) {
	t.Helper()
	k.unit(t, "upload", UnitImplementing)
	condition := watchCondition{Kind: kind}
	switch kind {
	case "task_result":
		k.worker(t)
		condition.Agent, condition.Turn = "worker", "implement"
	case "outcome_missing":
		condition.Unit, condition.Expected, condition.Deadline = "upload", UnitMerged, k.at.Add(time.Hour)
	case "blocker_removed":
		k.unit(t, "dependency", UnitMerged)
		condition.Blocker = &watchBlocker{Kind: "unit", ID: "dependency"}
	default:
		t.Fatalf("unsupported fixture condition %s", kind)
	}
	scope := k.turn(t, "input", "Observe this unit decision")
	tool, _ := k.tools(scope)
	k.watch(t, tool, condition, watchDecision{Kind: "resolve_contested", ID: "upload"})
	k.finish(t, "input")
	if kind == "task_result" {
		k.workerResult(t, true)
	}
}

func (k *followUpKit) reopen(t *testing.T) {
	t.Helper()
	fixturekit.Must(t, k.repo.Close())
	repo, err := trace.Open(k.root, k.project)
	fixturekit.Must(t, err)
	k.repo = repo
	t.Cleanup(func() { _ = repo.Close() })
}

func TestWatchRegisteredDuringWorkSettlesItsDeliveredContest(t *testing.T) {
	for _, kind := range []string{"task_result", "outcome_missing", "blocker_removed"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.contestWatch(t, kind)
			k.at = k.at.Add(time.Hour)
			k.unit(t, "upload", UnitContested)
			k.pass(t)
			turns := k.followUpTurns(t)
			if len(turns) != 1 {
				t.Fatalf("got %d deliveries for the outstanding contest", len(turns))
			}
			k.reopen(t)
			recs, err := readFollowUps(k.repo, k.stream)
			fixturekit.Must(t, err)
			x := recs.latest[followUpID(trace.Manager, k.stream)]
			if x.DecisionVersion != 2 {
				t.Fatalf("delivered watch lost its contest binding after restart: %+v", x)
			}
			model := watchModel()
			runner := k.runner(model)
			_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: turns[0].Request.TurnID}})
			fixturekit.Must(t, err)
			k.unit(t, "upload", UnitImplementing)
			k.pass(t)
			recs, err = readFollowUps(k.repo, k.stream)
			fixturekit.Must(t, err)
			x = recs.latest[followUpID(trace.Manager, k.stream)]
			if x.State != followUpObsolete || x.Explanation == "" {
				t.Fatalf("resolved contest retained its watch: %+v", x)
			}
			if x.DecisionVersion != 2 {
				t.Fatalf("watch did not durably bind its contest: %+v", x)
			}
			k.reopen(t)
			k.unit(t, "upload", UnitContested)
			for range 3 {
				k.at = k.at.Add(time.Hour)
				k.pass(t)
			}
			runner = k.runner(model)
			_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "later")})
			if !errors.Is(err, trace.ErrNoTurn) {
				t.Fatalf("later contest left watch work queued: %v", err)
			}
			if len(k.followUpTurns(t)) != 1 || len(model.Calls()) != 1 {
				t.Fatalf("later contest reused the resolved watch: turns=%d models=%d", len(k.followUpTurns(t)), len(model.Calls()))
			}
		})
	}
}

func TestWatchReconcilesContestHistoryAcrossMissedScans(t *testing.T) {
	for _, scan := range []string{"missed", "resolved", "false-condition", "queued"} {
		t.Run(scan, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.unit(t, "upload", UnitContested)
			k.contestWatch(t, "outcome_missing")
			k.unit(t, "upload", UnitChecking)
			k.unit(t, "upload", UnitContested)
			if scan == "queued" {
				k.at = k.at.Add(time.Hour)
			}
			if scan == "false-condition" || scan == "queued" {
				k.pass(t)
				recs, err := readFollowUps(k.repo, k.stream)
				fixturekit.Must(t, err)
				if x := recs.latest[followUpID(trace.Manager, k.stream)]; x.DecisionVersion != 4 {
					t.Fatalf("observed contest was not durably bound: %+v", x)
				}
			}
			wantTurns := 0
			if scan == "queued" {
				wantTurns = 1
			}
			if len(k.followUpTurns(t)) != wantTurns {
				t.Fatalf("got %d turns before resolution, want %d", len(k.followUpTurns(t)), wantTurns)
			}
			k.unit(t, "upload", UnitImplementing)
			if scan != "resolved" {
				k.unit(t, "upload", UnitContested)
			}
			k.reopen(t)
			k.at = k.at.Add(2 * time.Hour)
			model := watchModel()
			if scan == "queued" {
				runner := k.runner(model)
				_, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: k.followUpTurns(t)[0].Request.TurnID}})
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
					t.Fatalf("superseded contest was not suppressed before observation: %v", err)
				}
			}
			for range 3 {
				k.pass(t)
			}
			recs, err := readFollowUps(k.repo, k.stream)
			fixturekit.Must(t, err)
			x := recs.latest[followUpID(trace.Manager, k.stream)]
			if x.State != followUpObsolete || x.DecisionVersion != 4 || x.Explanation == "" {
				t.Fatalf("watch did not settle the first contest after registration: %+v", x)
			}
			runner := k.runner(model)
			_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "later")})
			if !errors.Is(err, trace.ErrNoTurn) {
				t.Fatalf("obsolete watch left work queued: %v", err)
			}
			if len(k.followUpTurns(t)) != wantTurns || len(model.Calls()) != 0 {
				t.Fatalf("superseded contest executed: turns=%d models=%d", len(k.followUpTurns(t)), len(model.Calls()))
			}
		})
	}
}

func TestWatchDecisionBaselineFailureRemainsRetryable(t *testing.T) {
	for _, version := range []string{"", "invalid"} {
		t.Run("baseline="+version, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.contestWatch(t, "outcome_missing")
			recs, err := readFollowUps(k.repo, k.stream)
			fixturekit.Must(t, err)
			x := recs.latest[followUpID(trace.Manager, k.stream)]
			baseline := x.Baseline
			x.Baseline = nil
			if version != "" {
				x.Baseline = []admission.Evidence{{Ref: trace.UnitSubject("upload"), Version: version}}
			}
			fixturekit.Must(t, recordFollowUp(context.Background(), k.repo, k.stream, recs.revision[x.ID]+1, x, followUpActor, x.Turn, k.at))
			k.unit(t, "upload", UnitContested)
			k.at = k.at.Add(time.Hour)
			for range 3 {
				k.pass(t)
			}
			recs, err = readFollowUps(k.repo, k.stream)
			fixturekit.Must(t, err)
			x = recs.latest[x.ID]
			if x.Assessment.Disposition != admission.Unknown || x.Assessment.Explanation == "" || !x.Due.After(k.at) {
				t.Fatalf("unsafe baseline did not defer observation with a diagnostic: %+v", x)
			}
			model := watchModel()
			runner := k.runner(model)
			_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "unknown")})
			if !errors.Is(err, trace.ErrNoTurn) || len(k.followUpTurns(t)) != 0 || len(model.Calls()) != 0 {
				t.Fatalf("unknown decision created work: %v turns=%d models=%d", err, len(k.followUpTurns(t)), len(model.Calls()))
			}
			x.Baseline = baseline
			fixturekit.Must(t, recordFollowUp(context.Background(), k.repo, k.stream, recs.revision[x.ID]+1, x, followUpActor, x.Turn, k.at))
			k.at = x.Due
			k.pass(t)
			turns := k.followUpTurns(t)
			if len(turns) != 1 {
				t.Fatalf("restored authority did not resume observation: turns=%d", len(turns))
			}
			_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: turns[0].Request.TurnID}})
			fixturekit.Must(t, err)
			if len(model.Calls()) != 1 {
				t.Fatalf("restored watch made %d model calls", len(model.Calls()))
			}
		})
	}
}

func TestWatchOfARemovedUnitSettlesWithoutATurn(t *testing.T) {
	for _, kind := range []string{"outcome_missing", "blocker_removed"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.unit(t, "upload", UnitPlanned)
			k.unit(t, "dependency", UnitMerged)
			condition := watchCondition{Kind: kind}
			if kind == "outcome_missing" {
				condition.Unit, condition.Expected, condition.Deadline = "upload", UnitMerged, k.at.Add(time.Hour)
			} else {
				condition.Blocker = &watchBlocker{Kind: "unit", ID: "dependency"}
			}
			scope := k.turn(t, "input", "Observe this unit decision")
			tool, _ := k.tools(scope)
			k.watch(t, tool, condition, watchDecision{Kind: "resolve_contested", ID: "upload"})
			k.unit(t, "upload", UnitRemoved)
			refused := intakefixture.Handle(t, tool, `{"condition":{"kind":"blocker_removed","blocker":{"kind":"unit","id":"dependency"}},"decision":{"kind":"resolve_contested","id":"upload"}}`)
			if !strings.Contains(refused, `"recorded":false`) || !strings.Contains(refused, "removed from the plan") || !strings.Contains(refused, "Supported conditions") {
				t.Fatalf("watch of a removed unit: %s", refused)
			}
			k.finish(t, "input")
			k.at = k.at.Add(2 * time.Hour)
			k.pass(t)
			recs, err := readFollowUps(k.repo, k.stream)
			fixturekit.Must(t, err)
			for _, x := range recs.latest {
				if x.State != followUpObsolete || !strings.Contains(x.Explanation, "removed from the plan") {
					t.Fatalf("watch of a removed unit: %+v", x)
				}
			}
			if len(recs.latest) != 1 || len(k.followUpTurns(t)) != 0 {
				t.Fatalf("watches=%d turns=%d", len(recs.latest), len(k.followUpTurns(t)))
			}
		})
	}
}

func TestRemovedBlockerUnitWakesForOutstandingContest(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitPlanned)
	scope := k.turn(t, "input", "Observe this unit decision")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	k.pass(t)
	if len(k.followUpTurns(t)) != 0 {
		t.Fatal("a planned blocker queued a turn")
	}
	k.unit(t, "dependency", UnitRemoved)
	k.at = k.at.Add(time.Minute)
	k.pass(t)
	k.pass(t)
	turns := k.followUpTurns(t)
	if len(turns) != 1 || !strings.Contains(turns[0].Request.Prompt, "blocker unit dependency is removed") {
		t.Fatalf("turns after the blocker left the plan: %+v", turns)
	}
}
