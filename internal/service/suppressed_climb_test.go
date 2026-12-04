package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	kindregistry "github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

type climbAttemptFixture struct {
	t      *testing.T
	f      *shedFixture
	repo   *trace.Repository
	cfg    *config.Config
	role   string
	stream config.WorkstreamID
	agent  string
	j      climb.Journal
	first  trace.QueuedTurn
}

func newClimbAttemptFixture(t *testing.T, role string) *climbAttemptFixture {
	t.Helper()
	f, _, repo := newReviewFixture(t, "suppressed-climb")
	ctx := context.Background()
	cfg := f.s.about(repo)
	stream := seedSealedClimb(t, f, repo)
	unit := climb.AttemptUnit(1)
	agent, turn, phase := execution.ClimbMasonAgent, "climb-mason-1-1", climb.PhaseStarted
	if role == reviewerRole {
		agent, turn, phase = reviewerAgent(unit), reviewerAgent(unit)+"-review-1", climb.PhaseMeasured
	}
	j := climb.Journal{Number: 1, Unit: unit, Parent: "parent", Candidate: "candidate", SpecRevision: 1, Epoch: 1, Phase: phase}
	if role == reviewerRole {
		j.Decision = &climb.Decision{Keep: true}
	}
	data, err := json.Marshal(j)
	fixturekit.Must(t, err)
	approval, _ := json.Marshal(climb.ApprovalRecord{Commit: "parent", SpecRevision: 1, Epoch: 1, ApprovedBy: "owner"})
	doc := func(id, path, content string, by trace.Actor, cause string) trace.Document {
		return trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: by, Cause: cause}, Path: path, Content: content}
	}
	transition := func(id, subject, to string, by trace.Actor, cause string) trace.Transaction {
		return trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: by, Cause: cause}, Subject: subject, To: to, Reason: "approved attempt"}}
	}
	_, err = repo.RecordDocumentsWith(ctx, []trace.Document{doc(trace.ClimbApprovalID, "climb/approval.json", string(approval), ownerActor, "owner-approval")}, transition("climb-approved", climb.InnerSubject, climb.InnerClimbing, ownerActor, "owner-approval"))
	fixturekit.Must(t, err)
	_, err = repo.RecordDocumentsWith(ctx, []trace.Document{doc(trace.ClimbJournalID(1), trace.ClimbJournalPath(1), string(data), foremanActor, "climb")}, transition("attempt-started", trace.ClimbAttemptSubject(1), string(phase), foremanActor, "climb"))
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: agent, Revision: 1, Project: repo.Project(), Workstream: stream, Unit: unit, At: f.clock.Now(), Actor: foremanActor, Cause: "climb"}, Role: role, ThreadID: agent}))
	if role == masonRole {
		_, _, err := newUnitWorkspaces(cfg, repo).open(ctx, stream, unit)
		fixturekit.Must(t, err)
	}
	profile, _, err := f.s.roleExecution(cfg, role)
	fixturekit.Must(t, err)
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + turn, Revision: 1, Project: repo.Project(), Workstream: stream, Unit: unit, At: f.clock.Now(), Actor: foremanActor, Cause: trace.ClimbJournalID(1), Depth: 1}, AgentID: agent, ThreadID: agent, TurnID: turn, Profile: profile, Prompt: "perform the approved attempt"}
	first, err := f.s.enqueueExecution(ctx, repo, req)
	fixturekit.Must(t, err)
	a := &climbAttemptFixture{t: t, f: f, repo: repo, cfg: cfg, role: role, stream: stream, agent: agent, j: j, first: first}
	t.Cleanup(func() { a.repo.Close() })
	return a
}

func (a *climbAttemptFixture) reconcile() (bool, string) {
	a.t.Helper()
	ctx := context.Background()
	host, err := a.f.s.execution().ClimbHost(a.repo, a.stream)
	fixturekit.Must(a.t, err)
	if a.role == masonRole {
		result, err := host.Mason(ctx, climb.MasonRequest{Stream: a.stream, Journal: a.j})
		fixturekit.Must(a.t, err)
		if result.Report != nil {
			a.t.Fatalf("the attempt took a report no turn recorded: %+v", result)
		}
		return result.Pending, result.NoCandidate
	}
	result, err := host.Review(ctx, climb.ReviewRequest{Journal: a.j})
	fixturekit.Must(a.t, err)
	if result.Review.Approved {
		a.t.Fatalf("the candidate was approved without a verdict: %+v", result)
	}
	return result.Pending, result.Review.Notes
}

func (a *climbAttemptFixture) reopen() {
	a.t.Helper()
	fixturekit.Must(a.t, a.repo.Close())
	repo, err := trace.Open(a.cfg.Root, a.cfg.Project)
	fixturekit.Must(a.t, err)
	a.repo = repo
}

func (a *climbAttemptFixture) thread() trace.Thread {
	a.t.Helper()
	return masonThread(a.t, a.repo, a.stream, a.agent)
}

func (a *climbAttemptFixture) interrupt(n int) trace.QueuedTurn {
	a.t.Helper()
	ctx := context.Background()
	q, err := a.repo.ClaimTurn(ctx, a.stream, a.agent, fmt.Sprintf("claim-%d", n), filepath.Join(a.t.TempDir(), "session"), a.f.clock.Now())
	fixturekit.Must(a.t, err)
	a.reopen()
	fixturekit.Must(a.t, a.repo.AbandonTurn(ctx, a.stream, a.agent, q.Request.TurnID, a.f.clock.Now()))
	return q
}

func (a *climbAttemptFixture) reseal() {
	a.t.Helper()
	recordReseal(a.t, a.f, a.repo, a.stream)()
	advanceObservation(a.f)
	runMasonTurns(a.t, a.f, a.repo, a.stream, a.agent, a.unstarted())
	last := a.thread().Turns[len(a.thread().Turns)-1]
	if last.Status() != admission.SuppressedOutcome || last.Response != nil || len(last.Attempts) != 0 {
		a.t.Fatalf("the resealed turn did not settle without a response: %+v", last)
	}
}

func (a *climbAttemptFixture) unstarted() fixturekit.TurnsFunc {
	return fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		a.t.Error("an attempt turn without current authority reached the model transport")
		return coreadapter.SessionResult{}, errors.New("unreachable")
	})
}

func TestSuppressedClimbAttemptTurnIsReplacedUnderTheCurrentSeal(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, reviewerRole} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			a := newClimbAttemptFixture(t, role)
			first := a.first
			a.reseal()
			if got := a.f.s.execution().ObserveTask(ctx, a.repo, admission.Task{Family: execution.TaskFamily, Key: "current", Target: admission.Target{Project: string(a.repo.Project()), Workstream: string(a.stream), Unit: a.j.Unit, Kind: map[string]string{masonRole: UnitImplementing, reviewerRole: UnitReviewing}[role], ID: a.agent}}); got.Disposition != admission.Actionable {
				t.Fatalf("the in-place reseal ended the attempt's authority: %+v", got)
			}
			for range 2 {
				for range 3 {
					if pending, ended := a.reconcile(); !pending {
						t.Fatalf("a suppressed first turn ended the attempt's %s: %s", role, ended)
					}
				}
				a.reopen()
			}
			th := a.thread()
			if len(th.Turns) != 2 {
				t.Fatalf("the attempt has %d %s turns after its turn was suppressed, want the settled turn and one replacement: %+v", len(th.Turns), role, th.Turns)
			}
			next := th.Turns[1].Request
			if next.TurnID == first.Request.TurnID || next.Task == first.Request.Task || next.Task == (admission.Reference{}) || next.ParentTurn != "" {
				t.Fatalf("the replacement %+v reused the settled delivery", next)
			}
			if got := a.f.s.taskAdmission(a.repo).Assess(ctx, next.Task); got.Disposition != admission.Actionable {
				t.Fatalf("the replacement is not current: %+v", got)
			}
			ran := 0
			runMasonTurns(t, a.f, a.repo, a.stream, a.agent, fixturekit.TurnsFunc(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				ran++
				if p.Task != next.Task {
					t.Errorf("the model started %+v, want the replacement task", p.Task)
				}
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: next.Profile.Backend, ID: "replacement"}, FinalResponse: "Working."}, nil
			}))
			if ran != 1 {
				t.Fatalf("the replacement started %d model sessions, want 1", ran)
			}
		})
	}
}

func TestSuppressedClimbRecoveryKeepsItsInterruptionBound(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, reviewerRole} {
		t.Run(role+"/suppressed-recovery-after-interruptions", func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			a := newClimbAttemptFixture(t, role)
			ref := a.first.Request.Task
			for n := 1; n < execution.MaxRecoveries; n++ {
				a.interrupt(n)
				if pending, ended := a.reconcile(); !pending {
					t.Fatalf("recovery stopped after %d interruptions, below the bound: %s", n, ended)
				}
			}
			th := a.thread()
			if len(th.Turns) != execution.MaxRecoveries || execution.InterruptedInARow(trace.Thread{Turns: th.Turns[:len(th.Turns)-1]}) != execution.MaxRecoveries-1 {
				t.Fatalf("the attempt does not hold %d interruptions and a queued recovery: %+v", execution.MaxRecoveries-1, th.Turns)
			}
			recovery := th.Turns[len(th.Turns)-1].Request
			if recovery.Task != ref || recovery.ParentTurn == "" || !strings.Contains(recovery.TurnID, "-recover-") {
				t.Fatalf("the queued recovery lost its original delivery: %+v", recovery)
			}
			a.reseal()
			for range 2 {
				for range 3 {
					pending, ended := a.reconcile()
					if pending || !strings.Contains(ended, "lost its authority before it started") || !strings.Contains(ended, recovery.TurnID) {
						t.Fatalf("the suppressed recovery did not end the %s without a new first turn: pending=%v %s", role, pending, ended)
					}
				}
				a.reopen()
			}
			th = a.thread()
			if len(th.Turns) != execution.MaxRecoveries || slices.ContainsFunc(th.Turns, func(q trace.QueuedTurn) bool { return strings.Contains(q.Request.TurnID, "-seal-") }) {
				t.Fatalf("a suppressed recovery queued another turn: %+v", th.Turns)
			}
			d, err := a.repo.TaskDelivery(ref)
			fixturekit.Must(t, err)
			if d.Request.TurnID != a.first.Request.TurnID || len(d.Requests()) != execution.MaxRecoveries {
				t.Fatalf("the original delivery holds %d requests from %s, want the root and its %d recoveries", len(d.Requests()), d.Request.TurnID, execution.MaxRecoveries-1)
			}
			if got := a.f.s.taskAdmission(a.repo).Assess(ctx, ref); got.Disposition != admission.Obsolete {
				t.Fatalf("the resealed delivery is current again: %+v", got)
			}
			runMasonTurns(t, a.f, a.repo, a.stream, a.agent, a.unstarted())
		})
		t.Run(role+"/replaced-first-turn-exhausts-at-the-bound", func(t *testing.T) {
			t.Parallel()
			a := newClimbAttemptFixture(t, role)
			a.reseal()
			if pending, ended := a.reconcile(); !pending {
				t.Fatalf("a suppressed first turn ended the attempt: %s", ended)
			}
			replacement := a.thread().Turns[1].Request
			for n := 1; n <= execution.MaxRecoveries; n++ {
				a.interrupt(n)
				pending, ended := a.reconcile()
				if n < execution.MaxRecoveries && !pending {
					t.Fatalf("recovery stopped after %d interruptions of the replacement: %s", n, ended)
				}
				if n == execution.MaxRecoveries && (pending || !strings.Contains(ended, fmt.Sprintf("latest %d", execution.MaxRecoveries)) || !strings.Contains(ended, "interrupted in a row")) {
					t.Fatalf("the replacement's %d interruptions did not exhaust recovery: pending=%v %s", n, pending, ended)
				}
			}
			for range 2 {
				if pending, _ := a.reconcile(); pending {
					t.Fatal("an exhausted attempt became pending again")
				}
				a.reopen()
			}
			th := a.thread()
			if len(th.Turns) != 1+execution.MaxRecoveries {
				t.Fatalf("the attempt holds %d turns, want the suppressed turn, the replacement and %d recoveries: %+v", len(th.Turns), execution.MaxRecoveries-1, th.Turns)
			}
			d, err := a.repo.TaskDelivery(replacement.Task)
			fixturekit.Must(t, err)
			if d.Request.TurnID != replacement.TurnID || len(d.Requests()) != execution.MaxRecoveries {
				t.Fatalf("the replacement delivery holds %d requests, want the replacement and its recoveries", len(d.Requests()))
			}
			runMasonTurns(t, a.f, a.repo, a.stream, a.agent, a.unstarted())
		})
	}
}

func seedSealedClimb(t *testing.T, f *shedFixture, repo *trace.Repository) config.WorkstreamID {
	t.Helper()
	ctx := context.Background()
	cfg := f.s.about(repo)
	stream, err := config.NewWorkstreamID()
	fixturekit.Must(t, err)
	at := f.clock.Now()
	fixturekit.Must(t, repo.CreateWorkstreamKind(ctx, stream, config.WorkspacesGit, kindregistry.HillClimb, at, ownerActor))
	fixturekit.Must(t, recordFactoryPolicy(ctx, repo, stream, at, false))
	base := strings.TrimSpace(fixturekit.DemoGit(t, f.clone, "-C", f.clone, "rev-parse", "HEAD"))
	branch := featureBranch(stream)
	w, err := workspaces(cfg, branchesDirectory, config.WorkspacesGit).Acquire(ctx, vcs.Request{Name: string(stream), Ref: base, Branch: branch})
	fixturekit.Must(t, err)
	pin := shed.Pin{Spec: 1}
	sealed, err := seal.Encode(seal.Seal{Version: seal.Version, Kind: kindregistry.HillClimb, Seal: 1, Round: 1, Revision: pin, SpecHash: seal.SpecHash(climbBuildingSpec),
		Base: seal.Base{Remote: "upstream", Branch: cfg.Project.BaseBranch, Commit: base}, Branch: branch, Workspace: w.Directory()})
	fixturekit.Must(t, err)
	ratification, err := shed.EncodeRatification(shed.Ratify(1, pin, nil))
	fixturekit.Must(t, err)
	doc := func(id, path, content string) trace.Document {
		return trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "fixture-climb"}, Path: path, Content: content}
	}
	_, err = repo.RecordDocumentsWith(ctx, []trace.Document{
		doc(plan.SpecDocument, kindregistry.ClimbSpecPath, climbBuildingSpec),
		doc(shed.RatificationDocumentID(1), shed.RatificationPath(1), string(ratification)),
		doc(seal.DocumentID, seal.Path, string(sealed)),
	}, trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "fixture-building", Revision: 1, Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "fixture-climb"}, Subject: trace.FeatureSubject, To: BuildingState, Reason: "fixture with a sealed climb"}})
	fixturekit.Must(t, err)
	return stream
}
