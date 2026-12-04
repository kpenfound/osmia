package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestSuppressedReviewIsReplacedUnderTheCurrentRecords(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "suppressed-review")
	defer func() { repo.Close() }()
	state := reviewState(t, repo, stream)
	first := queueReview(t, f, repo, stream, state)
	original, err := repo.TaskDelivery(first.Task)
	fixturekit.Must(t, err)

	apply := recordReseal(t, f, repo, stream)
	runReviewsUnstarted(t, f, repo, stream, first.AgentID)
	th := reviewThread(t, repo, stream)
	if th.Turns[0].Status() != "deferred" || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 0 {
		t.Fatalf("a review whose records are unknown did not wait: %+v", th.Turns[0])
	}
	for range 3 {
		fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	}
	requireReview(t, repo, stream, state, 1)

	apply()
	advanceObservation(f)
	runReviewsUnstarted(t, f, repo, stream, first.AgentID)
	th = reviewThread(t, repo, stream)
	settled, err := json.Marshal(th.Turns[0])
	fixturekit.Must(t, err)
	if th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 0 {
		t.Fatalf("a review whose records changed did not settle without a response: %+v", th.Turns[0])
	}
	fixturekit.Must(t, oneReview(f, repo, stream, state, true))
	requireReview(t, repo, stream, state, 1)

	fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	replaced := reviewState(t, repo, stream)
	if replaced.Value != UnitReviewing || replaced.Version != state.Version+1 {
		t.Fatalf("the settled review left its unit %+v, want reviewing at version %d", replaced, state.Version+1)
	}
	for range 2 {
		for range 2 {
			fixturekit.Must(t, oneReview(f, repo, stream, replaced, false))
		}
		requireReview(t, repo, stream, replaced, 2)
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(f.s.cfg.Root, f.s.cfg.Project)
		fixturekit.Must(t, err)
	}
	th = reviewThread(t, repo, stream)
	next := th.Turns[1].Request
	if next.TurnID != execution.ReviewTurnID("resume", replaced.Version) || next.Task == first.Task || next.ParentTurn != "" {
		t.Fatalf("the replacement review %+v reused the settled delivery", next)
	}
	kept, err := repo.TaskDelivery(first.Task)
	fixturekit.Must(t, err)
	again, err := json.Marshal(th.Turns[0])
	fixturekit.Must(t, err)
	if string(again) != string(settled) || !slices.Equal(kept.Task.Evidence, original.Task.Evidence) || len(kept.Requests()) != 1 {
		t.Fatalf("the replacement changed the settled review: %s %+v", again, kept)
	}

	runReview(t, f, repo, stream, next)
	fixturekit.Must(t, oneReview(f, repo, stream, replaced, false))
	if got := reviewState(t, repo, stream); got.Value != UnitApproved {
		t.Fatalf("the replacement review's verdict left the unit %s, want approved", got.Value)
	}
}

func TestSuppressedReviewAnswerIsReplacedUnderTheCurrentRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "suppressed-review-answer")
	defer repo.Close()
	state := reviewState(t, repo, stream)
	first := queueReview(t, f, repo, stream, state)
	claimed, err := repo.ClaimTurn(ctx, stream, first.AgentID, "asking", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	asked, err := repo.Ask(ctx, first.AgentID, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Unit: "resume", Role: reviewerRole, Thread: first.ThreadID, Turn: first.TurnID}, "Which path?", f.clock.Now())
	fixturekit.Must(t, err)
	completeContinuationFixture(t, f, repo, claimed, "Asked")
	answerReviewQuestion(t, f, repo, stream, asked.ID)
	fixturekit.Must(t, f.s.intake().Answers(f.s.about(repo), repo).Pass(ctx))
	th := reviewThread(t, repo, stream)
	if len(th.Turns) != 2 || th.Turns[1].Request.TurnID != "answer_"+asked.ID || th.Turns[1].Request.Task != first.Task {
		t.Fatalf("the answer did not join the review's delivery: %+v", th.Turns)
	}

	recordReseal(t, f, repo, stream)()
	runReviewsUnstarted(t, f, repo, stream, first.AgentID)
	if th = reviewThread(t, repo, stream); th.Turns[1].Status() != admission.SuppressedOutcome || th.Turns[1].Response != nil {
		t.Fatalf("the answer did not settle without a response: %+v", th.Turns[1])
	}
	for range 2 {
		fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	}
	replaced := reviewState(t, repo, stream)
	if replaced.Value != UnitReviewing || replaced.Version != state.Version+1 || reviewMoves(t, repo, stream, "-review-refresh-") != 0 {
		t.Fatalf("the settled answer left its unit %+v, want one replacement and no refused review", replaced)
	}
	fixturekit.Must(t, oneReview(f, repo, stream, replaced, false))
	th = reviewThread(t, repo, stream)
	next := th.Turns[len(th.Turns)-1].Request
	if len(th.Turns) != 3 || next.TurnID != execution.ReviewTurnID("resume", replaced.Version) || !strings.Contains(next.Prompt, "Use the sealed path") {
		t.Fatalf("the replacement review %+v lost the recorded answer", next)
	}
	runReview(t, f, repo, stream, next)
	fixturekit.Must(t, oneReview(f, repo, stream, replaced, false))
	if got := reviewState(t, repo, stream); got.Value != UnitApproved {
		t.Fatalf("the replacement review's verdict left the unit %s, want approved", got.Value)
	}
}

func TestInterruptedReviewWaitsForItsRecordsThenIsReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "interrupted-review")
	defer func() { repo.Close() }()
	state := reviewState(t, repo, stream)
	first := queueReview(t, f, repo, stream, state)
	_, err := repo.ClaimTurn(ctx, stream, first.AgentID, "interrupted", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(f.s.cfg.Root, f.s.cfg.Project)
	fixturekit.Must(t, err)

	apply := recordReseal(t, f, repo, stream)
	for range 2 {
		requireContinuationBlocked(t, oneReview(f, repo, stream, state, false), admission.Unknown)
	}
	requireReview(t, repo, stream, state, 1)
	apply()
	for range 2 {
		fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	}
	replaced := reviewState(t, repo, stream)
	if replaced.Value != UnitReviewing || replaced.Version != state.Version+1 {
		t.Fatalf("the interrupted review left its unit %+v, want reviewing at version %d", replaced, state.Version+1)
	}
	for range 2 {
		fixturekit.Must(t, oneReview(f, repo, stream, replaced, false))
	}
	requireReview(t, repo, stream, replaced, 2)
	th := reviewThread(t, repo, stream)
	if th.Turns[0].Status() != "interrupted" || th.Turns[0].Request.Task != first.Task || th.Turns[1].Request.Task == first.Task {
		t.Fatalf("the replacement changed the interrupted review: %+v", th.Turns)
	}
	runReview(t, f, repo, stream, th.Turns[1].Request)
	fixturekit.Must(t, oneReview(f, repo, stream, replaced, false))
	if got := reviewState(t, repo, stream); got.Value != UnitApproved {
		t.Fatalf("the replacement review's verdict left the unit %s, want approved", got.Value)
	}
}

func TestVerdictCapturedBeforeTheRecordsChangedIsApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "captured-review")
	defer repo.Close()
	state := reviewState(t, repo, stream)
	first := queueReview(t, f, repo, stream, state)
	claimed, err := repo.ClaimTurn(ctx, stream, first.AgentID, "captured", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	h := claimed.Request.Header
	h.Schema, h.ID, h.At = "osmia.trace.turn-response", trace.EventID(claimed.Request.ID, "response"), f.clock.Now()
	result := reviewVerdict(t, claimed.Request, f.clock.Now())
	result.SessionDirectory = claimed.Claim.SessionDirectory
	fixturekit.Must(t, repo.CaptureTurn(ctx, claimed.Claim.Token, trace.TurnResponse{Header: h, AgentID: first.AgentID, ThreadID: first.ThreadID, TurnID: first.TurnID, RequestID: first.ID, RequestRevision: first.Revision, Result: result}))
	recordReseal(t, f, repo, stream)()
	runReviewsUnstarted(t, f, repo, stream, first.AgentID)
	if th := reviewThread(t, repo, stream); th.Turns[0].Response == nil || th.Turns[0].Admission != nil {
		t.Fatalf("a captured verdict was settled as unstarted work: %+v", th.Turns[0])
	}
	fixturekit.Must(t, repo.CompleteTurn(ctx, stream, first.AgentID, first.TurnID, claimed.Claim.Token, f.clock.Now()))
	fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	if got := reviewState(t, repo, stream); got.Value != UnitApproved || reviewMoves(t, repo, stream, "-review-replaced-") != 0 {
		t.Fatalf("the captured verdict left the unit %+v, want approved without another review", got)
	}
}

func TestReplacedReviewKeepsTheRefusedReviewAllowance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "replaced-review-allowance")
	defer repo.Close()
	refuse := func() trace.WorkflowState {
		t.Helper()
		r := (&reviewers{newMasonController(f.s, repo)}).driver()
		fixturekit.Must(t, r.RefreshReview(ctx, stream, "resume", reviewState(t, repo, stream), "the verdict was refused"))
		return reviewState(t, repo, stream)
	}
	state := refuse()
	for range execution.MaxReviewRefreshes {
		queued := queueReview(t, f, repo, stream, state)
		recordReseal(t, f, repo, stream)()
		runReviewsUnstarted(t, f, repo, stream, queued.AgentID)
		fixturekit.Must(t, oneReview(f, repo, stream, state, false))
		next := reviewState(t, repo, stream)
		if next.Value != UnitReviewing || next.Version != state.Version+1 {
			t.Fatalf("the settled review left its unit %+v, want reviewing at version %d", next, state.Version+1)
		}
		state = next
	}
	for n := 2; n < execution.MaxReviewRefreshes; n++ {
		if state = refuse(); state.Value != UnitReviewing {
			t.Fatalf("refused review %d of %d left the unit %s: a replaced review consumed the allowance", n, execution.MaxReviewRefreshes, state.Value)
		}
	}
	if state = refuse(); state.Value != UnitContested {
		t.Fatalf("refused review %d left the unit %s, want contested: a replaced review reset the allowance", execution.MaxReviewRefreshes, state.Value)
	}
}

func TestSettledReviewOfAnAbandonedWorkstreamIsNotReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "abandoned-review")
	defer repo.Close()
	state := reviewState(t, repo, stream)
	first := queueReview(t, f, repo, stream, state)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "workstream_abandoned", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "test"}
	_, err := repo.SetFeatureStateUnless(ctx, h, intake.AbandonedState, "the owner abandoned the workstream", intake.AbandonedState)
	fixturekit.Must(t, err)
	runReviewsUnstarted(t, f, repo, stream, first.AgentID)
	if th := reviewThread(t, repo, stream); th.Turns[0].Status() != admission.SuppressedOutcome {
		t.Fatalf("the abandoned workstream's review did not settle: %+v", th.Turns[0])
	}
	for range 2 {
		fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	}
	requireReview(t, repo, stream, state, 1)
}

func TestReviewAwaitingItsRecordsDoesNotHoldAnotherUnitsReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := newReviewFixture(t, "held-review")
	defer func() { repo.Close() }()
	state := reviewState(t, repo, stream)
	first := queueReview(t, f, repo, stream, state)
	_, err := repo.ClaimTurn(ctx, stream, first.AgentID, "interrupted", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(f.s.cfg.Root, f.s.cfg.Project)
	fixturekit.Must(t, err)
	recordReseal(t, f, repo, stream)
	seedReview(t, f, repo, stream, "dedupe", resumeReport)

	for range 2 {
		requireContinuationBlocked(t, (&reviewers{newMasonController(f.s, repo)}).Pass(ctx), admission.Unknown)
	}
	requireReview(t, repo, stream, state, 1)
	th, err := repo.Thread(stream, reviewerAgent("dedupe"))
	fixturekit.Must(t, err)
	dedupe, err := repo.Workflow(stream, trace.UnitSubject("dedupe"))
	fixturekit.Must(t, err)
	if len(th.Turns) != 1 || th.Turns[0].Request.TurnID != execution.ReviewTurnID("dedupe", dedupe.Version) {
		t.Fatalf("the later unit's review: %+v", th.Turns)
	}
	runReview(t, f, repo, stream, th.Turns[0].Request)
	requireContinuationBlocked(t, (&reviewers{newMasonController(f.s, repo)}).Pass(ctx), admission.Unknown)
	if dedupe, err = repo.Workflow(stream, trace.UnitSubject("dedupe")); err != nil || dedupe.Value != UnitApproved {
		t.Fatalf("the later unit is %+v %v, want approved", dedupe, err)
	}
}

func reviewState(t *testing.T, repo *trace.Repository, stream config.WorkstreamID) trace.WorkflowState {
	t.Helper()
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	return state
}

func reviewThread(t *testing.T, repo *trace.Repository, stream config.WorkstreamID) trace.Thread {
	t.Helper()
	th, err := repo.Thread(stream, reviewerAgent("resume"))
	fixturekit.Must(t, err)
	return th
}

func oneReview(f *shedFixture, repo *trace.Repository, stream config.WorkstreamID, state trace.WorkflowState, paused bool) error {
	return (&reviewers{newMasonController(f.s, repo)}).driver().One(context.Background(), stream, "resume", state, paused)
}

func queueReview(t *testing.T, f *shedFixture, repo *trace.Repository, stream config.WorkstreamID, state trace.WorkflowState) trace.TurnRequest {
	t.Helper()
	fixturekit.Must(t, oneReview(f, repo, stream, state, false))
	th := reviewThread(t, repo, stream)
	req := th.Turns[len(th.Turns)-1].Request
	if req.TurnID != execution.ReviewTurnID("resume", state.Version) || req.Task == (admission.Reference{}) {
		t.Fatalf("the queued review has no current authority: %+v", req)
	}
	return req
}

func requireReview(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, state trace.WorkflowState, turns int) {
	t.Helper()
	if got := reviewState(t, repo, stream); got != state {
		t.Fatalf("the unit is %+v, want %+v", got, state)
	}
	if th := reviewThread(t, repo, stream); len(th.Turns) != turns {
		t.Fatalf("the reviewer has %d turns, want %d: %+v", len(th.Turns), turns, th.Turns)
	}
}

func reviewMoves(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, kind string) int {
	t.Helper()
	transitions, err := trace.Read[trace.Transition](repo, stream)
	fixturekit.Must(t, err)
	n := 0
	for _, tr := range transitions {
		if strings.HasPrefix(tr.ID, trace.UnitSubject("resume")+kind) {
			n++
		}
	}
	return n
}

func recordReseal(t *testing.T, f *shedFixture, repo *trace.Repository, stream config.WorkstreamID) func() {
	t.Helper()
	ctx := context.Background()
	current, doc, found, err := seal.Latest(repo, stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("the workstream has no seal")
	}
	pin := func() amendment.Pin {
		return amendment.Pin{Seal: current.Seal, SealRevision: doc.Revision, Spec: current.Revision.Spec, Plan: current.Revision.Plan}
	}
	from := pin()
	current.Seal++
	content, err := seal.Encode(current)
	fixturekit.Must(t, err)
	doc.Revision, doc.At, doc.Actor, doc.Cause, doc.Content = doc.Revision+1, f.clock.Now(), foremanActor, "fixture-reseal", string(content)
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{doc}))
	to := pin()
	return func() {
		t.Helper()
		id := fmt.Sprint(to.Seal)
		data, err := json.Marshal(amendment.Application{Amendment: id, From: from, To: to, Notify: []string{"dedupe"}})
		fixturekit.Must(t, err)
		h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: amendment.DocumentID(id), Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: foremanActor, Cause: "fixture-reseal"}
		fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: amendment.Path(id), Content: string(data)}}))
	}
}

func advanceObservation(f *shedFixture) {
	f.clock.Mu.Lock()
	defer f.clock.Mu.Unlock()
	f.clock.At = f.clock.At.Add(2 * time.Minute)
}

func runReviewsUnstarted(t *testing.T, f *shedFixture, repo *trace.Repository, stream config.WorkstreamID, agent string) {
	t.Helper()
	turns := fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		t.Error("a review without current authority reached the model transport")
		return coreadapter.SessionResult{}, errors.New("unreachable")
	})
	runner := f.s.threadRunner(f.s.about(repo), repo, turns, f.clock.Now)
	for range 2 {
		_, err := runner.RunNext(context.Background(), stream, agent, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
		var blocked *admission.Blocked
		if err != nil && !errors.As(err, &blocked) && !errors.Is(err, trace.ErrNoTurn) && !errors.Is(err, trace.ErrClaimed) {
			t.Fatal(err)
		}
	}
}

func reviewVerdict(t *testing.T, req trace.TurnRequest, at time.Time) coreadapter.SessionResult {
	t.Helper()
	return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: req.Profile.Backend, ID: "session-" + req.TurnID}, StartedAt: at, FinalResponse: "Reviewed",
		Outcome: intakefixture.VerdictOutcome(t, approvedResolution, execution.VerdictOutcome)}
}

func runReview(t *testing.T, f *shedFixture, repo *trace.Repository, stream config.WorkstreamID, req trace.TurnRequest) {
	t.Helper()
	starts := 0
	turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Task != req.Task {
			t.Errorf("wrong delivery reached transport: %+v", p.Task)
		}
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return reviewVerdict(t, req, f.clock.Now()), nil
	})
	runner := f.s.threadRunner(f.s.about(repo), repo, turns, f.clock.Now)
	q, err := runner.RunNext(context.Background(), stream, req.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	fixturekit.Must(t, err)
	if starts != 1 || q.Request.ID != req.ID || q.Response == nil || len(q.Attempts) != 1 {
		t.Fatalf("the review did not run exactly once: %+v starts=%d", q, starts)
	}
}

func answerReviewQuestion(t *testing.T, f *shedFixture, repo *trace.Repository, stream config.WorkstreamID, question string) {
	t.Helper()
	ctx := context.Background()
	manager, err := repo.EnsureManager(ctx, stream, f.clock.Now(), ownerActor)
	fixturekit.Must(t, err)
	th := reviewThread(t, repo, stream)
	req := th.Turns[0].Request
	req.Task, req.Cause, req.ParentTurn = admission.Reference{}, "owner-message", ""
	req.ID, req.TurnID, req.Unit, req.AgentID, req.ThreadID, req.Actor = "request_answering", "answering", "", trace.Manager, manager.Identity.ThreadID, ownerActor
	req.At = f.clock.Now()
	_, err = repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	_, err = repo.ClaimTurnFor(ctx, stream, trace.Manager, req.TurnID, "answering", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	_, err = repo.AnswerQuestion(ctx, trace.Manager, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Role: trace.Manager, Thread: req.ThreadID, Turn: req.TurnID}, question, "Use the sealed path", []string{"spec#1"}, f.clock.Now())
	fixturekit.Must(t, err)
}
