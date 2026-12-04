package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestWaitingUnitReceivesItsAnswerUnderItsOriginalTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "waiting-answer")
	defer func() { repo.Close() }()
	cfg := f.s.about(repo)
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	root := th.Turns[0].Request
	root.Task, root.ID, root.TurnID, root.Cause = admission.Reference{}, "request_asking", "asking", "current-assignment"
	accepted, err := f.s.enqueueExecution(ctx, repo, root)
	fixturekit.Must(t, err)
	original, err := repo.TaskDelivery(accepted.Request.Task)
	fixturekit.Must(t, err)
	claimed, err := repo.ClaimTurn(ctx, stream, root.AgentID, "asking", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	asked, err := repo.Ask(ctx, root.AgentID, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Unit: root.Unit, Role: masonRole, Thread: root.ThreadID, Turn: root.TurnID}, "Which path?", f.clock.Now())
	fixturekit.Must(t, err)
	completeContinuationFixture(t, f, repo, claimed, "Asked")
	subject := trace.UnitSubject("resume")
	state, err := repo.Workflow(stream, subject)
	fixturekit.Must(t, err)
	_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{
		Header:  trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: subject + "-waiting-question", Revision: 1, Project: repo.Project(), Workstream: stream, Unit: "resume", At: f.clock.Now(), Actor: trace.Actor{Kind: "service", ID: masonRole}, Cause: trace.QuestionSubject(asked.ID) + "_" + trace.QuestionOpen},
		Subject: subject, From: UnitImplementing, To: UnitWaiting, Reason: "unit resume waits for its question"}})
	fixturekit.Must(t, err)
	if observed := f.s.execution().ObserveTask(ctx, repo, original.Task); observed.Disposition != admission.Pending {
		t.Fatalf("an unanswered question admitted its unit: %+v", observed)
	}
	manager, err := repo.EnsureManager(ctx, stream, f.clock.Now(), ownerActor)
	fixturekit.Must(t, err)
	mr := root
	mr.ID, mr.TurnID, mr.Unit, mr.AgentID, mr.ThreadID, mr.Actor = "request_answering", "answering", "", trace.Manager, manager.Identity.ThreadID, ownerActor
	_, err = repo.EnqueueTurn(ctx, mr)
	fixturekit.Must(t, err)
	_, err = repo.ClaimTurnFor(ctx, stream, trace.Manager, mr.TurnID, "answering", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	_, err = repo.AnswerQuestion(ctx, trace.Manager, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Role: trace.Manager, Thread: mr.ThreadID, Turn: mr.TurnID}, asked.ID, "Use the sealed path", []string{"spec#1"}, f.clock.Now())
	fixturekit.Must(t, err)
	for range 2 {
		for range 2 {
			fixturekit.Must(t, f.s.intake().Answers(cfg, repo).Pass(ctx))
		}
		th, err = repo.Thread(stream, root.AgentID)
		fixturekit.Must(t, err)
		d, err := repo.TaskDelivery(original.Reference)
		fixturekit.Must(t, err)
		last := th.Turns[len(th.Turns)-1].Request
		if len(th.Turns) != 3 || last.TurnID != "answer_"+asked.ID || last.Task != original.Reference || len(d.Continuations) != 1 || d.Continuations[0].ID != last.ID {
			t.Fatalf("the answer did not join its original delivery once: %+v %+v", d, th.Turns)
		}
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
	}
	runContinuationOnce(t, f, repo, th.Turns[2].Request)
}

func TestFinishedWorkstreamSettlesItsDraftOperation(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"unqueued", "queued", "claimed"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			f, stream, repo, d, op := newDraftOperation(t)
			defer func() { repo.Close() }()
			cfg := f.s.about(repo)
			finish := func() {
				state, err := repo.Workflow(stream, trace.FeatureSubject)
				fixturekit.Must(t, err)
				_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "feature-delivered", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "owner"}, Subject: trace.FeatureSubject, From: state.Value, To: intake.DeliveredState, Reason: "delivered"}})
				fixturekit.Must(t, err)
			}
			if boundary != "unqueued" {
				fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 1}, 1, op.ID, nil))
			}
			if boundary != "claimed" {
				finish()
			}
			starts := 0
			if boundary != "unqueued" {
				runner := f.s.threadRunner(cfg, repo, fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					finish()
					if err := p.BeforeStart(ctx, p.Task); err != nil {
						return coreadapter.SessionResult{}, err
					}
					starts++
					return coreadapter.SessionResult{}, nil
				}), f.clock.Now)
				runner.AdmitRole = nil
				_, err := runner.RunNext(ctx, stream, intake.ArchitectAgent, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
				if boundary == "claimed" {
					var blocked *admission.Blocked
					if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
						t.Fatalf("the finished workstream's draft was not suppressed: %v", err)
					}
				}
			}
			fixturekit.Must(t, repo.Close())
			var err error
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			d.Repository = repo
			observed, err := d.Inspect(ctx, op)
			fixturekit.Must(t, err)
			if observed.State != coreadapter.EffectAbsent {
				t.Fatalf("a suppressed draft is observed as %+v", observed)
			}
			for range 2 {
				result, err := d.Apply(ctx, op)
				if err != nil || result.Outcome != "failed" || result.Evidence != "draft 1 failed: workstream ended" {
					t.Fatalf("the draft did not settle: %+v %v", result, err)
				}
			}
			state, err := repo.Workflow(stream, intake.DraftSubject)
			fixturekit.Must(t, err)
			th, err := repo.Thread(stream, intake.ArchitectAgent)
			fixturekit.Must(t, err)
			if state.Value != "failed-1" || starts != 0 {
				t.Fatalf("draft %+v after %d starts", state, starts)
			}
			for _, turn := range th.Turns {
				if turn.Status() != admission.SuppressedOutcome || turn.Response != nil {
					t.Fatalf("suppression produced a response: %+v", turn)
				}
			}
			if observed, err := d.Inspect(ctx, op); err != nil || observed.State != coreadapter.EffectCompleted {
				t.Fatalf("the settled draft is observed as %+v: %v", observed, err)
			}
		})
	}
}

func TestDeferredDraftIsNotTakenForARunningTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo, d, op := newDraftOperation(t)
	defer func() { repo.Close() }()
	cfg := f.s.about(repo)
	fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 1}, 1, op.ID, nil))
	_, err := repo.ClaimTurn(ctx, stream, intake.ArchitectAgent, "deferred", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	_, err = repo.SettleTurnAdmission(ctx, stream, intake.ArchitectAgent, "draft-1-1", "deferred", admission.Assessment{Disposition: admission.Unknown, Explanation: "evidence is unavailable"}, f.clock.Now())
	fixturekit.Must(t, err)
	if observed, err := d.Inspect(ctx, op); err != nil || observed.State != coreadapter.EffectAbsent {
		t.Fatalf("a deferred draft is observed as %+v: %v", observed, err)
	}
	for range 2 {
		_, err = d.Apply(ctx, op)
		requireContinuationBlocked(t, err, admission.Unknown)
	}
	th, err := repo.Thread(stream, intake.ArchitectAgent)
	fixturekit.Must(t, err)
	if len(th.Turns) != 1 || th.Turns[0].Status() != admission.DeferredOutcome || !th.Turns[0].CompletedAt.IsZero() {
		t.Fatalf("deferral consumed an attempt: %+v", th)
	}
}

func newDraftOperation(t *testing.T) (*architectFixture, config.WorkstreamID, *trace.Repository, *intake.Drafter, coreadapter.Operation) {
	t.Helper()
	f := newArchitectFixture(t, func(o *Options) { o.Architect = nil })
	stream := f.handIn(t, "design", fixturekit.HandedDesign)
	cfg := f.s.about(f.repository())
	f.stop(t)
	repo, err := trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	d := &intake.Drafter{S: f.s.intake().DrafterDependencies(), Repository: repo}
	d.S.Options.Architect = &intake.Architect{}
	fixturekit.Must(t, d.Reconcile(context.Background(), stream))
	ops, err := repo.Operations(stream)
	fixturekit.Must(t, err)
	for _, op := range ops {
		if op.Operation.Action == intake.DraftAction {
			return f, stream, repo, d, op.Operation
		}
	}
	t.Fatal("no draft operation")
	return nil, "", nil, nil, coreadapter.Operation{}
}
