package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestSuppressedFirstMasonTurnIsReplacedUnderTheCurrentSeal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _ := newMasonFixture(t, 1, intakefixture.IndependentPlan)
	base := strings.TrimSpace(fixturekit.DemoGit(t, f.clone, "-C", f.clone, "rev-parse", "HEAD"))
	stream, repo := seedBuild(t, f, "suppressed-mason", intakefixture.IndependentPlan, config.WorkspacesGit, base)
	defer func() { repo.Close() }()
	m := newMasonController(f.s, repo)
	b, found, err := m.read(stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("building workstream missing")
	}
	started, _, err := m.start(ctx, b, "resume")
	fixturekit.Must(t, err)
	if !started {
		t.Fatal("the unit did not start")
	}
	agent := masonAgent("resume")
	first := masonThread(t, repo, stream, agent).Turns[0].Request
	if first.TurnID != execution.MasonTurnID("resume") || first.Task == (admission.Reference{}) {
		t.Fatalf("the first mason turn lost its task: %+v", first)
	}

	recordReseal(t, f, repo, stream)()
	advanceObservation(f)
	unstarted := fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		t.Error("a mason turn without current authority reached the model transport")
		return coreadapter.SessionResult{}, errors.New("unreachable")
	})
	runMasonTurns(t, f, repo, stream, agent, unstarted)
	th := masonThread(t, repo, stream, agent)
	if th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 0 {
		t.Fatalf("the resealed first turn did not settle without a response: %+v", th.Turns[0])
	}

	for range 2 {
		for range 3 {
			fixturekit.Must(t, newMasonController(f.s, repo).Pass(ctx))
		}
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(f.s.cfg.Root, f.s.cfg.Project)
		fixturekit.Must(t, err)
	}
	th = masonThread(t, repo, stream, agent)
	if len(th.Turns) != 2 {
		t.Fatalf("the implementing unit has %d mason turns after its first was suppressed, want the settled turn and one replacement: %+v", len(th.Turns), th.Turns)
	}
	if th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil {
		t.Fatalf("the replacement changed the settled turn: %+v", th.Turns[0])
	}
	next := th.Turns[1].Request
	if next.TurnID == first.TurnID || next.Task == first.Task || next.Task == (admission.Reference{}) || next.ParentTurn != "" {
		t.Fatalf("the replacement %+v reused the settled delivery", next)
	}
	if got := f.s.taskAdmission(repo).Assess(ctx, next.Task); got.Disposition != admission.Actionable {
		t.Fatalf("the replacement is not current: %+v", got)
	}
	if got := f.s.taskAdmission(repo).Assess(ctx, first.Task); got.Disposition != admission.Obsolete {
		t.Fatalf("the settled delivery became current again: %+v", got)
	}

	ran := 0
	model := fixturekit.TurnsFunc(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		ran++
		if p.Task != next.Task {
			t.Errorf("the model started %+v, want the replacement task", p.Task)
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: next.Profile.Backend, ID: "replacement"}, FinalResponse: "Working."}, nil
	})
	runMasonTurns(t, f, repo, stream, agent, model)
	if ran != 1 {
		t.Fatalf("the replacement started %d model sessions, want 1", ran)
	}
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	if state.Value != UnitImplementing {
		t.Fatalf("the unit left implementing: %+v", state)
	}
}

func masonThread(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, agent string) trace.Thread {
	t.Helper()
	th, err := repo.Thread(stream, agent)
	fixturekit.Must(t, err)
	return th
}

func runMasonTurns(t *testing.T, f *shedFixture, repo *trace.Repository, stream config.WorkstreamID, agent string, turns fixturekit.TurnsFunc) {
	t.Helper()
	runner := f.s.threadRunner(f.s.about(repo), repo, turns, f.clock.Now)
	for range 2 {
		_, err := runner.RunNext(context.Background(), stream, agent, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
		var blocked *admission.Blocked
		if err != nil && !errors.As(err, &blocked) && !errors.Is(err, trace.ErrNoTurn) && !errors.Is(err, trace.ErrClaimed) {
			t.Fatal(err)
		}
	}
}
