package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestExecutionAdmissionSuppressesAnObsoleteCandidateWithoutAResponse(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "execution-admission")
	ctx := context.Background()
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	root := th.Turns[0].Request
	if root.TurnID != execution.MasonTurnID("resume") || root.Task == (admission.Reference{}) {
		t.Fatalf("implementation lost producer identity or authority: %+v", root)
	}
	if got := f.s.taskAdmission(repo).Assess(ctx, root.Task); got.Disposition != admission.Obsolete {
		t.Fatalf("completed implementation remained outstanding: %+v", got)
	}
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	fixturekit.Must(t, (&reviewers{newMasonController(f.s, repo)}).driver().One(ctx, stream, "resume", state, false))
	review, err := repo.Thread(stream, reviewerAgent("resume"))
	fixturekit.Must(t, err)
	req := review.Turns[0].Request
	if req.TurnID != execution.ReviewTurnID("resume", state.Version) || req.Task == (admission.Reference{}) {
		t.Fatalf("review lost exact phase identity: %+v", req)
	}
	if got := f.s.taskAdmission(repo).Assess(ctx, req.Task); got.Disposition != admission.Actionable {
		t.Fatalf("current review was not admitted: %+v", got)
	}
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	turns := fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		t.Error("obsolete task reached the model transport")
		return coreadapter.SessionResult{}, nil
	})
	runner := f.s.threadRunner(f.s.current(), repo, turns, f.clock.Now)
	_, err = runner.RunNext(ctx, stream, req.AgentID, coreadapter.PreparedTurn{})
	var blocked *admission.Blocked
	if err != nil && !errors.As(err, &blocked) && !errors.Is(err, trace.ErrNoTurn) {
		t.Fatal(err)
	}
	review, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	if review.Active != "" || review.Turns[0].Response != nil || review.Turns[0].Status() != admission.SuppressedOutcome || len(review.Turns[0].Attempts) != 0 {
		t.Fatalf("obsolete candidate ran or acquired a synthetic response: %+v", review)
	}
}

func TestLegacyExecutionWithoutPinsDefersWhileAuthorizedSuccessorRuns(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "legacy-execution-pins")
	ctx := context.Background()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	legacy := th.Turns[0].Request
	legacy.ID, legacy.TurnID, legacy.Task = "request_unpinned-owner-worker", "unpinned-owner-worker", admission.Reference{}
	legacy.Actor, legacy.Cause, legacy.At = ownerActor, "workstream_created", f.clock.Now()
	_, err = repo.EnqueueTurn(ctx, legacy)
	fixturekit.Must(t, err)
	valid := legacy
	valid.ID, valid.TurnID = "request_authorized-worker", "authorized-worker"
	accepted, err := InspectForTest(f.s).Execution().EnqueueExecution(ctx, repo, valid)
	fixturekit.Must(t, err)
	if accepted.Request.ID != valid.ID || accepted.Request.TurnID != valid.TurnID || accepted.Request.Cause != valid.Cause || accepted.Request.Task == (admission.Reference{}) {
		t.Fatalf("authorized producer lost identity or authority: %+v", accepted.Request)
	}
	starts := 0
	turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Task != accepted.Request.Task {
			t.Fatalf("unpinned request reached model transport: %+v", p.Task)
		}
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "authorized-session"}, StartedAt: f.clock.Now(), FinalResponse: "Assignment completed"}, nil
	})
	runner := f.s.threadRunner(f.s.current(), repo, turns, f.clock.Now)
	q, err := runner.RunNext(ctx, stream, valid.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	fixturekit.Must(t, err)
	if q.Request.ID != valid.ID || q.Response == nil || starts != 1 {
		t.Fatalf("valid successor did not execute exactly once: %+v starts=%d", q, starts)
	}
	th, err = repo.Thread(stream, legacy.AgentID)
	fixturekit.Must(t, err)
	var deferred *trace.QueuedTurn
	for _, turn := range th.Turns {
		if turn.Request.ID == legacy.ID {
			deferred = &turn
		}
	}
	if deferred == nil || deferred.Admission == nil || deferred.Admission.Assessment.Disposition != admission.Unknown || deferred.Response != nil || !deferred.CompletedAt.IsZero() || len(deferred.Attempts) != 0 {
		t.Fatalf("missing assignment pins consumed retries or settled as a response: %+v", deferred)
	}
}

func TestExecutionRecoveryKeepsOriginalDeliveryAndInterruptionCount(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "execution-recovery-identity")
	ctx := context.Background()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.Task = admission.Reference{}
	req.ID, req.TurnID, req.Cause = "request_authorized-revision", "authorized-revision", "owner-ruling"
	req.At = f.clock.Now()
	first, err := f.s.enqueueExecution(ctx, repo, req)
	fixturekit.Must(t, err)
	reference := first.Request.Task
	cfg := f.s.about(repo)
	defer func() { repo.Close() }()
	for n := 1; n <= execution.MaxRecoveries; n++ {
		token := fmt.Sprintf("claim-%d", n)
		q, err := repo.ClaimTurn(ctx, stream, req.AgentID, token, filepath.Join(t.TempDir(), token), f.clock.Now())
		fixturekit.Must(t, err)
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
		fixturekit.Must(t, repo.AbandonTurn(ctx, stream, req.AgentID, q.Request.TurnID, f.clock.Now()))
		th, err = repo.Thread(stream, req.AgentID)
		fixturekit.Must(t, err)
		last := th.Turns[len(th.Turns)-1]
		if got := execution.InterruptedInARow(th); got != n {
			t.Fatalf("interruption allowance reset: got %d want %d", got, n)
		}
		if last.Request.Task != reference {
			t.Fatalf("recovery changed logical delivery: %+v", last.Request)
		}
		if n < execution.MaxRecoveries {
			req = last.Request
			req.ID, req.TurnID = fmt.Sprintf("request_recovery-%d", n), fmt.Sprintf("mason-resume-recover-%d", n)
			req.Cause = last.Response.ID
			req.At = f.clock.Now()
			_, err := f.s.enqueueExecution(ctx, repo, req)
			fixturekit.Must(t, err)
		}
	}
	d, err := repo.TaskDelivery(reference)
	fixturekit.Must(t, err)
	if len(d.Requests()) != execution.MaxRecoveries || d.Request.TurnID != first.Request.TurnID {
		t.Fatalf("recovery lost original task or ancestry: %+v", d)
	}
	replay, err := f.s.enqueueExecution(ctx, repo, first.Request)
	fixturekit.Must(t, err)
	if replay.Request.TurnID != first.Request.TurnID || replay.Request.Task != reference {
		t.Fatalf("original request replay created an allowance: %+v", replay)
	}
}

func TestExecutionAuthorityInvalidatedAfterPlacementOrPreparationStartsNoSession(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"placement", "preparation"} {
		t.Run(boundary, func(t *testing.T) {
			f, stream, repo := newReviewFixture(t, "execution-delayed")
			ctx := context.Background()
			state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			fixturekit.Must(t, (&reviewers{newMasonController(f.s, repo)}).driver().One(ctx, stream, "resume", state, false))
			th, err := repo.Thread(stream, reviewerAgent("resume"))
			fixturekit.Must(t, err)
			req := th.Turns[0].Request
			starts, released := 0, 0
			retire := func() {
				intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
			}
			transport := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				if boundary == "preparation" {
					retire()
				}
				if p.Task != req.Task {
					t.Fatal("transport lost original delivery")
				}
				if err := p.BeforeStart(ctx, p.Task); err != nil {
					return coreadapter.SessionResult{}, err
				}
				starts++
				return coreadapter.SessionResult{}, nil
			})
			runner := f.s.threadRunner(f.s.current(), repo, transport, f.clock.Now)
			runner.Place = func(context.Context, trace.Thread, trace.QueuedTurn) (thread.Placed, error) {
				if boundary == "placement" {
					retire()
				}
				return thread.Placed{Release: func() { released++ }}, nil
			}
			q, err := runner.RunNext(ctx, stream, req.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || starts != 0 || released != 1 || q.Response != nil || q.Admission == nil {
				t.Fatalf("invalidated family launched or failed settlement: %+v %v starts=%d releases=%d", q, err, starts, released)
			}
			if q.Request.Task != req.Task {
				t.Fatal("suppression changed delivery identity")
			}
		})
	}
}

func TestExecutionAfterOwnMergeRecordedDuringPreparationStartsNoSession(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "execution-own-merge")
	ctx := context.Background()
	publication := DeliveryPublication{Operation: "fixture-publication", Status: delivery.PublicationOpened, Upstream: "owner/repo", Fork: "owner/fork", Branch: "feature", Commit: "published", PullRequest: 7}
	fixturekit.Must(t, (&delivery.Publisher{S: f.s.delivery(), Repository: repo}).RecordPublication(ctx, stream, publication))
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "assembled", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "fixture"}
	_, err := repo.SetFeatureState(ctx, h, AssembledState, "fixture assembly")
	fixturekit.Must(t, err)
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	fixturekit.Must(t, (&reviewers{newMasonController(f.s, repo)}).driver().One(ctx, stream, "resume", state, false))
	th, err := repo.Thread(stream, reviewerAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	if got := f.s.taskAdmission(repo).Assess(ctx, req.Task); got.Disposition != admission.Actionable {
		t.Fatalf("review of the open pull request was not admitted: %+v", got)
	}
	prepared, starts := 0, 0
	transport := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		prepared++
		identity, found, err := delivery.CurrentOwnPublication(repo, stream)
		fixturekit.Must(t, err)
		if !found {
			t.Fatal("publication is missing")
		}
		_, err = f.s.delivery().ReconcileOwnPullRequest(ctx, repo, stream, identity, &pulls.PullRequest{Number: 7, State: "closed", Merged: true, MergeCommit: "merge", HeadRepository: "owner/fork", Head: "feature", HeadCommit: "uncovered"})
		fixturekit.Must(t, err)
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{}, nil
	})
	runner := f.s.threadRunner(f.s.current(), repo, transport, f.clock.Now)
	q, err := runner.RunNext(ctx, stream, req.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || prepared != 1 || starts != 0 || q.Response != nil {
		t.Fatalf("finished pull request started a session: %+v %v prepared=%d starts=%d", q, err, prepared, starts)
	}
}

func TestHistoricalHashedDeliveryQueuesItsDistinctRecovery(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "historical-delivery")
	ctx := context.Background()
	cfg := f.s.about(repo)
	defer func() { repo.Close() }()
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.ID, req.TurnID, req.Task = "", "", admission.Reference{}
	req.Cause = "historical-task"
	task := admission.Task{Family: "historical-execution", Key: "original", Target: admission.Target{Project: string(repo.Project()), Workstream: string(stream), Kind: masonRole, ID: req.AgentID, Unit: req.Unit}, Cause: req.Cause, Decision: "implement", Evidence: []admission.Evidence{{Ref: "original-assignment", Version: "1"}}}
	fixturekit.Must(t, f.s.RegisterTaskObserver(task.Family, func(context.Context, admission.Task) admission.Assessment {
		return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
	}))
	port := f.s.taskAdmission(repo)
	d, err := port.Reserve(ctx, task, req)
	fixturekit.Must(t, err)
	first, err := port.Enqueue(ctx, d.Reference)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, req.AgentID, "historical-claim", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.AbandonTurn(ctx, stream, req.AgentID, q.Request.TurnID, f.clock.Now()))
	th, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	last := th.Turns[len(th.Turns)-1]
	next := last.Request
	next.TurnID, next.ID = "mason-resume-recover-historical", "request_recover-historical"
	next.Cause = last.Response.ID
	next.At = f.clock.Now()
	recovered, err := f.s.enqueueWorkflowTask(ctx, repo, next, task)
	fixturekit.Must(t, err)
	if recovered.Request.TurnID != next.TurnID || recovered.Request.Task != first.Request.Task {
		t.Fatalf("hashed root collapsed its continuation: %+v", recovered)
	}
	th, err = repo.Thread(stream, req.AgentID)
	fixturekit.Must(t, err)
	if len(th.Turns) != 3 || execution.InterruptedInARow(th) != 0 {
		t.Fatalf("recovery not queued separately: %+v", th)
	}
}

func TestConflictAdmissionPinsTheOutstandingRebaseAfterPreparation(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "conflict-admission")
	ctx := context.Background()
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	docs, err := trace.Read[trace.Document](repo, stream)
	fixturekit.Must(t, err)
	report := 0
	for _, doc := range docs {
		if doc.ID == execution.ReportDocument("resume") {
			report = max(report, doc.Revision)
		}
	}
	record := func(n int) {
		t.Helper()
		rebase := execution.UnitRebase{Unit: "resume", Rebase: n, Operation: fmt.Sprintf("rebase-operation-%d", n), Base: "original-base", Onto: fmt.Sprintf("feature-tip-%d", n), Snapshot: "unit-candidate", Conflicts: []string{"src/conflict.go"}, Report: report}
		data, err := json.Marshal(rebase)
		fixturekit.Must(t, err)
		h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: execution.RebaseDocument("resume"), Revision: n, Project: repo.Project(), Workstream: stream, Unit: "resume", At: f.clock.Now(), Actor: foremanActor, Cause: rebase.Operation}
		fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "units/resume/rebase.json", Content: string(data)}}))
	}
	record(1)
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	req := th.Turns[0].Request
	req.Task = admission.Reference{}
	req.TurnID = execution.ResolveTurnID("resume", 1)
	req.ID, req.Cause, req.At = "request_"+req.TurnID, "rebase-resume-1-conflicted", f.clock.Now()
	first, err := f.s.enqueueExecution(ctx, repo, req)
	fixturekit.Must(t, err)
	if observed := f.s.taskAdmission(repo).Assess(ctx, first.Request.Task); observed.Disposition != admission.Actionable {
		t.Fatalf("current conflict was refused: %+v", observed)
	}
	starts := 0
	transport := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		record(2)
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "stale-conflict-session"}, StartedAt: f.clock.Now(), FinalResponse: "continue the conflict resolution"}, nil
	})
	runner := f.s.threadRunner(f.s.current(), repo, transport, f.clock.Now)
	q, err := runner.RunNext(ctx, stream, req.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || starts != 0 || q.Response != nil || q.Admission == nil {
		t.Fatalf("superseded conflict: status=%s response=%t admission=%+v error=%v starts=%d", q.Status(), q.Response != nil, q.Admission, err, starts)
	}
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	if state.Value != UnitImplementing {
		t.Fatalf("test changed the assignment phase: %+v", state)
	}
	req.Task = admission.Reference{}
	req.TurnID = execution.ResolveTurnID("resume", 2)
	req.ID, req.Cause = "request_"+req.TurnID, "rebase-resume-2-conflicted"
	next, err := f.s.enqueueExecution(ctx, repo, req)
	fixturekit.Must(t, err)
	if next.Request.Task == first.Request.Task {
		t.Fatal("distinct rebase reused superseded authority")
	}
	if observed := f.s.taskAdmission(repo).Assess(ctx, next.Request.Task); observed.Disposition != admission.Actionable {
		t.Fatalf("current successor conflict was refused: %+v", observed)
	}
}

func TestExecutionAssignmentWaitsBeforeEachModelStart(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, reviewerRole} {
		for _, boundary := range []string{"queued", "placement", "preparation"} {
			t.Run(role+"/"+boundary, func(t *testing.T) {
				f, stream, repo, _ := newFinalFixtureWith(t, "assignment-start", "")
				defer repo.Close()
				ctx := context.Background()
				intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitMerged)
				intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "dedupe", UnitReady)
				seedReview(t, f, repo, stream, "dedupe", resumeReport)
				hold := func() {
					intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
				}
				if boundary == "queued" {
					hold()
				}
				var req trace.TurnRequest
				if role == masonRole {
					intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "dedupe", UnitImplementing)
					th, err := repo.Thread(stream, masonAgent("dedupe"))
					fixturekit.Must(t, err)
					req = th.Turns[0].Request
					req.ID, req.TurnID, req.Cause = "request_amended-assignment", "amended-assignment", "approved-amendment"
					req.At, req.Task = f.clock.Now(), admission.Reference{}
					q, err := f.s.enqueueExecution(ctx, repo, req)
					fixturekit.Must(t, err)
					req = q.Request
				} else {
					state, err := repo.Workflow(stream, trace.UnitSubject("dedupe"))
					fixturekit.Must(t, err)
					fixturekit.Must(t, (&reviewers{newMasonController(f.s, repo)}).driver().One(ctx, stream, "dedupe", state, false))
					th, err := repo.Thread(stream, reviewerAgent("dedupe"))
					fixturekit.Must(t, err)
					req = th.Turns[0].Request
				}
				starts, releases := 0, 0
				invalidate := true
				turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					if boundary == "preparation" && invalidate {
						hold()
					}
					if p.Task != req.Task {
						t.Fatal("assignment wait changed logical delivery")
					}
					if err := p.BeforeStart(ctx, p.Task); err != nil {
						return coreadapter.SessionResult{}, err
					}
					starts++
					return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "assignment-session"}, StartedAt: f.clock.Now(), FinalResponse: "Assignment completed"}, nil
				})
				runner := f.s.threadRunner(f.s.current(), repo, turns, f.clock.Now)
				runner.Place = func(context.Context, trace.Thread, trace.QueuedTurn) (thread.Placed, error) {
					if boundary == "placement" && invalidate {
						hold()
					}
					return thread.Placed{Release: func() { releases++ }}, nil
				}
				prepared := coreadapter.PreparedTurn{Scope: coreadapter.Scope{Turn: req.TurnID}, SessionDirectory: t.TempDir()}
				q, err := runner.RunNext(ctx, stream, req.AgentID, prepared)
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Pending || starts != 0 || q.Response != nil || q.Admission == nil || !q.CompletedAt.IsZero() {
					t.Fatalf("assignment wait started or settled as a response: %+v %v starts=%d", q, err, starts)
				}
				if boundary != "queued" && releases != 1 {
					t.Fatalf("assignment wait retained placement: releases=%d", releases)
				}
				invalidate = false
				intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitMerged)
				fixturekit.Jump(f.clock, q.Admission.Assessment.NextObservation)
				completed, err := runner.RunNext(ctx, stream, req.AgentID, prepared)
				fixturekit.Must(t, err)
				if starts != 1 || completed.Response == nil || completed.CompletedAt.IsZero() || completed.Request.Task != req.Task || completed.Request.ID != req.ID || completed.Request.TurnID != req.TurnID {
					t.Fatalf("assignment did not resume its original request: %+v starts=%d", completed, starts)
				}
				for _, attempt := range completed.Attempts {
					if attempt.Failure != "" {
						t.Fatalf("assignment wait consumed infrastructure failure: %+v", attempt)
					}
				}
			})
		}
	}
}
