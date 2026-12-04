package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestInterruptedLegacyUnitProducerCannotReserveCurrentAssignment(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "legacy-producer")
	defer func() { repo.Close() }()
	ctx := context.Background()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "dedupe", UnitMerged)
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.ID, req.TurnID, req.Task = "request_legacy-interrupted", "legacy-interrupted", admission.Reference{}
	req.Cause, req.At = "original-assignment", f.clock.Now()
	_, err = repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "original-claim", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	cfg := f.s.about(repo)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.AbandonTurn(ctx, stream, req.AgentID, q.Request.TurnID, f.clock.Now()))
	before, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	if observed := f.s.assessTurn(repo)(ctx, req); observed.Disposition != admission.Unknown {
		t.Fatalf("legacy original did not retain unknown authority: %+v", observed)
	}
	for range 2 {
		err = execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx)
		requireContinuationBlocked(t, err, admission.Unknown)
		after, err := repo.TaskDeliveries(stream)
		fixturekit.Must(t, err)
		th, err = repo.Thread(stream, req.AgentID)
		fixturekit.Must(t, err)
		if len(after) != len(before) || len(th.Turns) != 2 || len(th.Turns[1].Attempts) != 0 {
			t.Fatalf("unknown ancestry reserved or queued recovery: deliveries=%d/%d thread=%+v", len(before), len(after), th)
		}
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
	}
	fixturekit.Must(t, repo.Close())
	f.start(t)
	f.stop(t)
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	f.engine.Mu.Lock()
	starts := len(f.engine.Runs)
	f.engine.Mu.Unlock()
	if starts != 0 {
		t.Fatalf("unknown recovery started %d models on service restart", starts)
	}
	requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx), admission.Unknown)
	valid := req
	valid.ID, valid.TurnID, valid.Cause = "request_later-authorized", "later-authorized", "owner-ruling"
	valid.Task, valid.ParentTurn = admission.Reference{}, ""
	accepted, err := f.s.enqueueExecution(ctx, repo, valid)
	fixturekit.Must(t, err)
	runContinuationOnce(t, f, repo, accepted.Request)
	after, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	if len(after) != len(before)+1 {
		t.Fatalf("unexpected reservations after valid progress: %d/%d", len(before), len(after))
	}
}

func requireContinuationBlocked(t *testing.T, err error, disposition admission.Disposition) {
	t.Helper()
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != disposition {
		t.Fatalf("continuation did not defer safely: %v, want %s", err, disposition)
	}
}

func runContinuationOnce(t *testing.T, f *shedFixture, repo *trace.Repository, req trace.TurnRequest) {
	t.Helper()
	starts := 0
	turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Task != req.Task {
			t.Fatalf("wrong delivery reached transport: %+v", p.Task)
		}
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "authorized-continuation"}, StartedAt: f.clock.Now(), FinalResponse: "Continued"}, nil
	})
	runner := f.s.threadRunner(f.s.about(repo), repo, turns, f.clock.Now)
	for range 3 {
		q, err := runner.RunNext(context.Background(), req.Workstream, req.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
		if err != nil && !errors.Is(err, trace.ErrNoTurn) {
			requireContinuationBlocked(t, err, admission.Unknown)
		}
		if err == nil && q.Request.ID != "" && q.Request.ID != req.ID {
			t.Fatalf("wrong request executed: %+v", q.Request)
		}
	}
	th, err := repo.Thread(req.Workstream, req.AgentID)
	fixturekit.Must(t, err)
	last := th.Turns[len(th.Turns)-1]
	if starts != 1 || last.Response == nil || len(last.Attempts) != 1 || last.Request.Task != req.Task {
		t.Fatalf("continuation starts=%d last=%+v", starts, last)
	}
}

func TestInterruptedLegacyDriftAndClimbProducersDeferAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, family := range []string{"drift", "climb"} {
		t.Run(family, func(t *testing.T) {
			ctx := context.Background()
			f, stream, repo := newReviewFixture(t, "legacy-"+family)
			defer func() { repo.Close() }()
			cfg := f.s.about(repo)
			th, err := repo.Thread(stream, masonAgent("resume"))
			fixturekit.Must(t, err)
			req := th.Turns[0].Request
			req.Task = admission.Reference{}
			req.ID, req.TurnID = "request_legacy-"+family, "legacy-"+family
			req.At, req.Cause = f.clock.Now(), "original-workflow"
			req.AgentID, req.ThreadID, req.Unit = intake.DriftMasonAgent, intake.DriftMasonAgent, ""
			journal := climb.Journal{Number: 1, Unit: climb.AttemptUnit(1), Parent: "parent", Candidate: "candidate", SpecRevision: 1, Epoch: 1, Phase: climb.PhaseStarted}
			record := func(id, path string, value any) {
				t.Helper()
				data, err := json.Marshal(value)
				fixturekit.Must(t, err)
				h := req.Header
				h.Schema, h.ID, h.Unit = "osmia.trace.document", id, ""
				fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: path, Content: string(data)}}))
			}
			move := func(subject, state string, events ...trace.Event) {
				t.Helper()
				h := req.Header
				h.Schema, h.ID, h.Unit = "osmia.trace.transition", "state-"+subject, ""
				_, err := repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: subject, To: state, Reason: "authorized workflow"}, Events: events})
				fixturekit.Must(t, err)
			}
			if family == "drift" {
				event := "outstanding-drift"
				op := coreadapter.Operation{ID: trace.OperationID(repo.Project(), stream, event), Boundary: coreadapter.RunnerBoundary, Action: DriftAction, Input: json.RawMessage(`{}`)}
				move(lifecycle.DriftSubject, "conflicted-1", trace.Event{ID: event, Kind: "operation", Body: "Reconcile drift", Operation: &op})
				record(lifecycle.DriftDocument, lifecycle.DriftPath, lifecycle.DriftRebase{Drift: 1, Operation: op.ID, Outcome: lifecycle.DriftConflicted, Round: 1})
			} else {
				req.AgentID, req.ThreadID, req.Unit, req.TurnID = execution.ClimbMasonAgent, execution.ClimbMasonAgent, journal.Unit, "climb-mason-1-1"
				req.ID = "request_" + req.TurnID
				record(trace.ClimbApprovalID, trace.ClimbApprovalPath, climb.ApprovalRecord{Commit: "parent", SpecRevision: 1, Epoch: 1, ApprovedBy: "owner"})
				record(trace.ClimbJournalID(1), trace.ClimbJournalPath(1), journal)
				move(climb.InnerSubject, climb.InnerClimbing)
				move(trace.ClimbAttemptSubject(1), string(climb.PhaseStarted))
				_, _, err := execution.NewUnitWorkspaces(cfg, repo).Open(ctx, stream, req.Unit)
				fixturekit.Must(t, err)
			}
			h := req.Header
			h.Schema, h.ID = "osmia.trace.agent", req.AgentID
			fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: masonRole, ThreadID: req.ThreadID}))
			_, err = repo.EnqueueTurn(ctx, req)
			fixturekit.Must(t, err)
			q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "interrupted", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			fixturekit.Must(t, repo.AbandonTurn(ctx, stream, req.AgentID, q.Request.TurnID, f.clock.Now()))
			before, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			for range 2 {
				th, err := repo.Thread(stream, req.AgentID)
				fixturekit.Must(t, err)
				last := th.Turns[len(th.Turns)-1]
				if family == "drift" {
					err = lifecycle.NewDrifter(f.s.lifecycle(), cfg, repo).Follow(ctx, stream, last, "recover", "Continue")
				} else {
					host, e := f.s.execution().ClimbHost(repo, stream)
					fixturekit.Must(t, e)
					_, err = host.Mason(ctx, climb.MasonRequest{Journal: journal})
				}
				requireContinuationBlocked(t, err, admission.Unknown)
				after, err := repo.TaskDeliveries(stream)
				fixturekit.Must(t, err)
				th, err = repo.Thread(stream, req.AgentID)
				fixturekit.Must(t, err)
				if len(after) != len(before) || len(th.Turns) != 1 || len(th.Turns[0].Attempts) != 0 || execution.InterruptedInARow(th) != 1 {
					t.Fatalf("legacy %s acquired a reservation/attempt: %+v", family, th)
				}
				fixturekit.Must(t, repo.Close())
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
			}
			valid := req
			valid.ID, valid.TurnID, valid.Cause = "request_later-"+family, "later-"+family, "current-workflow"
			var accepted trace.QueuedTurn
			if family == "drift" {
				accepted, err = f.s.enqueueDrift(ctx, repo, valid)
			} else {
				accepted, err = f.s.enqueueExecution(ctx, repo, valid)
			}
			fixturekit.Must(t, err)
			runContinuationOnce(t, f, repo, accepted.Request)
		})
	}
}

func TestAnsweredExecutionContinuationRetainsOriginalTaskAndBounds(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"current", "stale", "unknown", "legacy"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			f, stream, repo := newReviewFixture(t, "answered-origin")
			defer func() { repo.Close() }()
			cfg := f.s.about(repo)
			intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
			th, err := repo.Thread(stream, masonAgent("resume"))
			fixturekit.Must(t, err)
			root := th.Turns[0].Request
			root.Task, root.ID, root.TurnID, root.Cause = admission.Reference{}, "request_original-question", "original-question", "current-assignment"
			var first trace.QueuedTurn
			var original trace.TaskDelivery
			if state == "legacy" {
				first, err = repo.EnqueueTurn(ctx, root)
			} else {
				first, err = f.s.enqueueExecution(ctx, repo, root)
			}
			fixturekit.Must(t, err)
			if state != "legacy" {
				original, err = repo.TaskDelivery(first.Request.Task)
				fixturekit.Must(t, err)
			}
			q, err := repo.ClaimTurn(ctx, stream, root.AgentID, "asking", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			scope := coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Unit: root.Unit, Role: masonRole, Thread: root.ThreadID, Turn: root.TurnID}
			asked, err := repo.Ask(ctx, root.AgentID, scope, "Which path?", f.clock.Now())
			fixturekit.Must(t, err)
			completeContinuationFixture(t, f, repo, q, "Asked")
			_, err = repo.EnsureManager(ctx, stream, f.clock.Now(), ownerActor)
			fixturekit.Must(t, err)
			manager, err := repo.Thread(stream, trace.Manager)
			fixturekit.Must(t, err)
			mr := root
			mr.ID, mr.TurnID, mr.Unit, mr.AgentID, mr.ThreadID = "request_answer-manager", "answer-manager", "", trace.Manager, manager.Identity.ThreadID
			_, err = repo.EnqueueTurn(ctx, mr)
			fixturekit.Must(t, err)
			mq, err := repo.ClaimTurn(ctx, stream, trace.Manager, "answering", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			ms := coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Role: trace.Manager, Thread: mr.ThreadID, Turn: mr.TurnID}
			_, err = repo.AnswerQuestion(ctx, trace.Manager, ms, asked.ID, "Use the sealed path", []string{"spec#1"}, f.clock.Now())
			fixturekit.Must(t, err)
			completeContinuationFixture(t, f, repo, mq, "Answered")
			qs, err := repo.Questions(stream)
			fixturekit.Must(t, err)
			delivered, err := questions.Deliver(ctx, repo, qs[0], func(string, string) (coreadapter.Profile, error) { return root.Profile, nil }, f.clock.Now())
			fixturekit.Must(t, err)
			if !delivered {
				t.Fatal("answer was not delivered")
			}
			answer, err := repo.ClaimTurn(ctx, stream, root.AgentID, "answered-turn", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			if answer.Request.Task != (admission.Reference{}) {
				t.Fatal("fixture must exercise task-less answer")
			}
			completeContinuationFixture(t, f, repo, answer, "Continue after answer")
			th, err = repo.Thread(stream, root.AgentID)
			fixturekit.Must(t, err)
			last := th.Turns[len(th.Turns)-1]
			next := last.Request
			next.ID, next.TurnID, next.Cause, next.ParentTurn = "request_answer-recovery", "mason-resume-recover-answer", last.Response.ID, last.Request.TurnID
			if state == "stale" {
				intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitChecking)
			}
			if state == "unknown" {
				next.ParentTurn = "unavailable-parent"
			}
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			before, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			for range 2 {
				err = execution.NewMasons(f.s.execution(), cfg, repo).EnqueueTurn(ctx, next)
				if state != "current" {
					want := admission.Obsolete
					if state == "unknown" || state == "legacy" {
						want = admission.Unknown
					}
					requireContinuationBlocked(t, err, want)
					continue
				}
				fixturekit.Must(t, err)
			}
			after, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			if len(before) != len(after) {
				t.Fatalf("continuation minted another delivery: %d/%d", len(before), len(after))
			}
			if state == "legacy" {
				return
			}
			d, err := repo.TaskDelivery(original.Reference)
			fixturekit.Must(t, err)
			if !reflect.DeepEqual(d.Task, original.Task) || d.Request.ID != original.Request.ID {
				t.Fatal("continuation repinned original authority")
			}
			if state != "current" {
				if len(d.Continuations) != 0 {
					t.Fatal("invalid continuation reserved")
				}
				return
			}
			if len(d.Continuations) != 1 || d.Continuations[0].ID != next.ID || d.Continuations[0].Task != original.Reference || d.Continuations[0].Cause != next.Cause || d.Continuations[0].Depth != next.Depth {
				t.Fatalf("lost distinct answered continuation: %+v", d)
			}
			runContinuationOnce(t, f, repo, d.Continuations[0])
			th, err = repo.Thread(stream, root.AgentID)
			fixturekit.Must(t, err)
			last = th.Turns[len(th.Turns)-1]
			next = last.Request
			next.ID, next.TurnID = "request_after-answer-model", "mason-resume-recover-after-answer"
			next.Cause, next.ParentTurn = last.Response.ID, last.Request.TurnID
			fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).EnqueueTurn(ctx, next))
			q, err = repo.ClaimTurn(ctx, stream, root.AgentID, "recover-answer", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			fixturekit.Must(t, repo.AbandonTurn(ctx, stream, root.AgentID, q.Request.TurnID, f.clock.Now()))
			th, err = repo.Thread(stream, root.AgentID)
			fixturekit.Must(t, err)
			if execution.InterruptedInARow(th) != 1 {
				t.Fatalf("answer recovery lost interruption count: %+v", th)
			}
			last = th.Turns[len(th.Turns)-1]
			for n := 1; n < execution.MaxRecoveries; n++ {
				req := last.Request
				req.ID, req.TurnID = fmt.Sprintf("request_answer-recover-%d", n), fmt.Sprintf("mason-resume-recover-answer-%d", n)
				req.Cause, req.ParentTurn = last.Response.ID, last.Request.TurnID
				fixturekit.Must(t, execution.NewMasons(f.s.execution(), cfg, repo).EnqueueTurn(ctx, req))
				q, err = repo.ClaimTurn(ctx, stream, root.AgentID, fmt.Sprintf("claim-answer-%d", n), t.TempDir(), f.clock.Now())
				fixturekit.Must(t, err)
				fixturekit.Must(t, repo.Close())
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
				fixturekit.Must(t, repo.AbandonTurn(ctx, stream, root.AgentID, q.Request.TurnID, f.clock.Now()))
				th, err = repo.Thread(stream, root.AgentID)
				fixturekit.Must(t, err)
				last = th.Turns[len(th.Turns)-1]
				if execution.InterruptedInARow(th) != n+1 || last.Request.Task != original.Reference {
					t.Fatal("answered recovery reset delivery or bound")
				}
			}
			fixturekit.Must(t, f.s.taskAdmission(repo).Recover(ctx, stream))
			d, err = repo.TaskDelivery(original.Reference)
			fixturekit.Must(t, err)
			if len(d.Continuations) != execution.MaxRecoveries+1 {
				t.Fatalf("recovery duplicated reservations: %+v", d)
			}
		})
	}
}

func completeContinuationFixture(t *testing.T, f *shedFixture, repo *trace.Repository, q trace.QueuedTurn, text string) {
	t.Helper()
	h := q.Request.Header
	h.Schema, h.ID, h.At = "osmia.trace.turn-response", trace.EventID(q.Request.ID, "response"), f.clock.Now()
	response := trace.TurnResponse{Header: h, AgentID: q.Request.AgentID, ThreadID: q.Request.ThreadID, TurnID: q.Request.TurnID, RequestID: q.Request.ID, RequestRevision: q.Request.Revision, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: q.Request.Profile.Backend, ID: "captured-" + q.Request.TurnID}, StartedAt: f.clock.Now(), SessionDirectory: q.Claim.SessionDirectory, FinalResponse: text}}
	fixturekit.Must(t, repo.CaptureTurn(context.Background(), q.Claim.Token, response))
	fixturekit.Must(t, repo.CompleteTurn(context.Background(), q.Request.Workstream, q.Request.AgentID, q.Request.TurnID, q.Claim.Token, f.clock.Now()))
}

func TestExecutionProducerWaitsForCapturedEffectsAndRejectsUnavailableParents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "captured-continuation")
	defer repo.Close()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.ID, req.TurnID, req.Cause, req.Task = "request_captured-origin", "captured-origin", "owner-task", admission.Reference{}
	accepted, err := f.s.enqueueExecution(ctx, repo, req)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "captured", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	h := q.Request.Header
	h.Schema, h.ID, h.At = "osmia.trace.turn-response", trace.EventID(q.Request.ID, "response"), f.clock.Now()
	response := trace.TurnResponse{Header: h, AgentID: req.AgentID, ThreadID: req.ThreadID, TurnID: req.TurnID, RequestID: req.ID, RequestRevision: req.Revision, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: req.Profile.Backend, ID: "existing-effect"}, StartedAt: f.clock.Now(), SessionDirectory: q.Claim.SessionDirectory, FinalResponse: "Captured work"}}
	fixturekit.Must(t, repo.CaptureTurn(ctx, q.Claim.Token, response))
	before, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	next := req
	next.ID, next.TurnID, next.Cause, next.ParentTurn = "request_after-captured", "after-captured", response.ID, req.TurnID
	for _, kind := range []string{"captured", "missing", "target", "delivery"} {
		proposed := next
		switch kind {
		case "missing":
			proposed.ParentTurn = "missing-parent"
		case "target":
			proposed.Unit = "dedupe"
		case "delivery":
			proposed.Task = admission.Reference{Project: string(repo.Project()), Workstream: string(stream), Delivery: "unavailable-delivery"}
		}
		_, err = f.s.enqueueExecution(ctx, repo, proposed)
		requireContinuationBlocked(t, err, admission.Unknown)
	}
	after, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	th, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	last := th.Turns[len(th.Turns)-1]
	if len(before) != len(after) || len(last.Attempts) != 0 || last.Response == nil || !last.CompletedAt.IsZero() {
		t.Fatalf("captured effect was lost or retried: %+v", last)
	}
	fixturekit.Must(t, repo.CompleteTurn(ctx, stream, req.AgentID, req.TurnID, q.Claim.Token, f.clock.Now()))
	recovery, err := f.s.enqueueExecution(ctx, repo, next)
	fixturekit.Must(t, err)
	if recovery.Request.Task != accepted.Request.Task {
		t.Fatal("completed effect changed delivery")
	}
	runContinuationOnce(t, f, repo, recovery.Request)
}

func TestExecutionProducerDefersCyclicHistoricalAncestry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "cyclic-origin")
	defer repo.Close()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.ID, req.TurnID, req.Task = "request_cyclic-origin", "cyclic-origin", admission.Reference{}
	req.Cause = trace.EventID(req.ID, "response")
	_, err = repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "cyclic", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	completeContinuationFixture(t, f, repo, q, "Historical response")
	next := req
	next.ID, next.TurnID, next.ParentTurn = "request_cyclic-child", "cyclic-child", req.TurnID
	before, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	for range 2 {
		_, err = f.s.enqueueExecution(ctx, repo, next)
		requireContinuationBlocked(t, err, admission.Unknown)
	}
	after, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	th, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	if len(before) != len(after) || len(th.Turns) != 2 || len(th.Turns[1].Attempts) != 0 {
		t.Fatalf("cyclic history authorized recovery: %+v", th)
	}
}

func TestQueuedExecutionCannotReplaceUnknownOriginalAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "queued-origin")
	defer repo.Close()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.ID, req.TurnID, req.Task, req.Cause = "request_unpinned-root", "unpinned-root", admission.Reference{}, "original-assignment"
	_, err = repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "legacy-root", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	completeContinuationFixture(t, f, repo, q, "Historical completion")
	th, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	req.ID, req.TurnID, req.Cause = "request_unpinned-converted", "unpinned-converted", th.Turns[len(th.Turns)-1].Response.ID
	task, err := f.s.execution().TaskForTurn(ctx, repo, req)
	fixturekit.Must(t, err)
	d, err := f.s.taskAdmission(repo).Reserve(ctx, task, req)
	fixturekit.Must(t, err)
	_, err = repo.EnqueueTurn(ctx, d.Request)
	fixturekit.Must(t, err)
	before, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	cfg := f.s.about(repo)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	starts := 0
	runner := f.s.threadRunner(cfg, repo, fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		starts++
		return coreadapter.SessionResult{}, nil
	}), f.clock.Now)
	for range 2 {
		_, err = runner.RunNext(ctx, stream, req.AgentID, coreadapter.PreparedTurn{})
		if err != nil && !errors.Is(err, trace.ErrNoTurn) {
			requireContinuationBlocked(t, err, admission.Unknown)
		}
	}
	th, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	last := th.Turns[len(th.Turns)-1]
	after, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	if starts != 0 || len(before) != len(after) || last.Admission == nil || last.Admission.Assessment.Disposition != admission.Unknown || len(last.Attempts) != 0 || last.Response != nil {
		t.Fatalf("queued conversion bypassed original unknown: starts=%d last=%+v", starts, last)
	}
	valid := req
	valid.ID, valid.TurnID, valid.Cause = "request_valid-after-converted", "valid-after-converted", "current-assignment"
	accepted, err := f.s.enqueueExecution(ctx, repo, valid)
	fixturekit.Must(t, err)
	runContinuationOnce(t, f, repo, accepted.Request)
}

func TestUnknownUnitRecoveryDoesNotBlockAnotherAuthorizedProducer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "later-producer")
	defer func() { repo.Close() }()
	cfg := f.s.about(repo)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	template := th.Turns[0].Request
	var original admission.Reference
	for _, unit := range []string{"resume", "dedupe"} {
		intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, unit, UnitImplementing)
		req := template
		req.ID, req.TurnID, req.Unit, req.AgentID, req.ThreadID, req.Task = "request_interrupted-"+unit, "interrupted-"+unit, unit, masonAgent(unit), masonAgent(unit), admission.Reference{}
		if unit == "resume" {
			_, err = repo.EnqueueTurn(ctx, req)
		} else {
			req.TurnID = execution.MasonTurnID(unit)
			req.ID = "request_" + req.TurnID
			h := req.Header
			h.Schema, h.ID = "osmia.trace.agent", req.AgentID
			fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: masonRole, ThreadID: req.ThreadID}))
			_, _, err = execution.NewUnitWorkspaces(cfg, repo).Open(ctx, stream, unit)
			fixturekit.Must(t, err)
			accepted, e := f.s.enqueueExecution(ctx, repo, req)
			err = e
			original = accepted.Request.Task
		}
		fixturekit.Must(t, err)
		q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "claim-"+unit, t.TempDir(), f.clock.Now())
		fixturekit.Must(t, err)
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
		fixturekit.Must(t, repo.AbandonTurn(ctx, stream, req.AgentID, q.Request.TurnID, f.clock.Now()))
	}
	before, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	for range 2 {
		requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx), admission.Unknown)
	}
	legacy, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	valid, err := repo.Thread(stream, masonAgent("dedupe"))
	fixturekit.Must(t, err)
	after, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	if len(legacy.Turns) != 2 || len(valid.Turns) != 2 || len(after) != len(before) || valid.Turns[1].Request.Task != original {
		t.Fatalf("unknown unit blocked later recovery or acquired authority: legacy=%+v valid=%+v", legacy, valid)
	}
	runContinuationOnce(t, f, repo, valid.Turns[1].Request)
}
