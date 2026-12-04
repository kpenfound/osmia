package service

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestPlanningAdmissionRefreshesDraftAfterPlacementAndPreparation(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"current", "placement", "preparation"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			f := newArchitectFixture(t, func(o *Options) { o.Architect = nil })
			stream := f.handIn(t, "design", fixturekit.HandedDesign)
			cfg := f.s.about(f.repository())
			f.stop(t)
			repo, err := trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			defer func() { repo.Close() }()
			d := &intake.Drafter{S: f.s.intake().DrafterDependencies(), Repository: repo}
			fixturekit.Must(t, d.Reconcile(ctx, stream))
			ops, err := repo.Operations(stream)
			fixturekit.Must(t, err)
			var operation string
			for _, op := range ops {
				if op.Operation.Action == intake.DraftAction {
					operation = op.Operation.ID
				}
			}
			fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 1}, 1, operation, nil))
			th, err := repo.Thread(stream, intake.ArchitectAgent)
			fixturekit.Must(t, err)
			root := th.Turns[0].Request
			if root.Task == (admission.Reference{}) || root.ID != "request_draft-1-1" {
				t.Fatalf("missing pinned planning identity: %+v", root)
			}
			change := func() {
				state, err := repo.Workflow(stream, intake.DraftSubject)
				fixturekit.Must(t, err)
				_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "draft-1-invalid", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: intake.DraftingActor, Cause: operation}, Subject: intake.DraftSubject, From: state.Value, To: "invalid-1", Reason: "Draft validation failed"}})
				fixturekit.Must(t, err)
			}
			starts := 0
			turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				if boundary == "preparation" {
					change()
				}
				if err := p.BeforeStart(ctx, p.Task); err != nil {
					return coreadapter.SessionResult{}, err
				}
				starts++
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "planning"}, StartedAt: f.clock.Now(), FinalResponse: "Draft returned"}, nil
			})
			runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
			runner.AdmitRole = nil
			if boundary == "placement" {
				runner.Place = func(context.Context, trace.Thread, trace.QueuedTurn) (thread.Placed, error) {
					change()
					return thread.Placed{}, nil
				}
			}
			_, err = runner.RunNext(ctx, stream, intake.ArchitectAgent, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
			if boundary == "current" {
				fixturekit.Must(t, err)
				if starts != 1 {
					t.Fatalf("current planning starts %d", starts)
				}
			} else {
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || starts != 0 {
					t.Fatalf("changed input started planning: starts %d error %v", starts, err)
				}
				th, err = repo.Thread(stream, intake.ArchitectAgent)
				fixturekit.Must(t, err)
				if th.Turns[0].Response != nil || th.Turns[0].Status() != admission.SuppressedOutcome {
					t.Fatalf("suppression produced a response: %+v", th)
				}
			}
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			for range 2 {
				fixturekit.Must(t, f.s.taskAdmission(repo).Recover(ctx, stream))
			}
			deliveries, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			if len(deliveries) != 1 || deliveries[0].Reference != root.Task {
				t.Fatalf("recovery changed delivery: %+v", deliveries)
			}
			if boundary != "current" {
				d.Repository = repo
				fixturekit.Must(t, d.Reconcile(ctx, stream))
				ops, err := repo.Operations(stream)
				fixturekit.Must(t, err)
				for _, op := range ops {
					if op.Operation.Action == intake.DraftAction {
						in, err := intake.DecodeDraft(op.Operation)
						fixturekit.Must(t, err)
						if in.Draft == 2 {
							operation = op.Operation.ID
						}
					}
				}
				fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 2}, 1, operation, nil))
				positive := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					fixturekit.Must(t, p.BeforeStart(ctx, p.Task))
					starts++
					return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "later-draft"}, StartedAt: f.clock.Now(), FinalResponse: "Current draft returned"}, nil
				})
				runner = f.s.threadRunner(cfg, repo, positive, f.clock.Now)
				runner.AdmitRole = nil
				_, err = runner.RunNext(ctx, stream, intake.ArchitectAgent, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
				fixturekit.Must(t, err)
				if starts != 1 {
					t.Fatalf("later draft starts %d", starts)
				}
			}

		})
	}
}

func TestPlanningRecoveryKeepsDeliveryAndDefersUnknownPredecessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newArchitectFixture(t, func(o *Options) { o.Architect = nil })
	stream := f.handIn(t, "design", fixturekit.HandedDesign)
	cfg := f.s.about(f.repository())
	f.stop(t)
	repo, err := trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	defer repo.Close()
	d := &intake.Drafter{S: f.s.intake().DrafterDependencies(), Repository: repo}
	fixturekit.Must(t, d.Reconcile(ctx, stream))
	ops, err := repo.Operations(stream)
	fixturekit.Must(t, err)
	var operation string
	for _, op := range ops {
		if op.Operation.Action == intake.DraftAction {
			operation = op.Operation.ID
		}
	}
	profile, _, err := f.s.roleExecution(cfg, intake.ArchitectRole)
	fixturekit.Must(t, err)
	legacy := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_unknown-draft", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: intake.DraftingActor, Cause: "unavailable-operation"}, AgentID: intake.ArchitectAgent, ThreadID: intake.ArchitectThread, TurnID: "draft-99-1", Profile: profile, Prompt: "Draft"}
	_, err = repo.EnqueueTurn(ctx, legacy)
	fixturekit.Must(t, err)
	fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 1}, 1, operation, nil))
	starts := 0
	turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		fixturekit.Must(t, p.BeforeStart(ctx, p.Task))
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "interrupted"}, StartedAt: f.clock.Now(), FinalResponse: "Interrupted", Cancelled: true}, nil
	})
	runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
	runner.AdmitRole = nil
	run := func() {
		_, err := runner.RunNext(ctx, stream, intake.ArchitectAgent, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
		fixturekit.Must(t, err)
	}
	run()
	for range 2 {
		fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 1}, 2, operation, nil))
	}
	run()
	th, err := repo.Thread(stream, intake.ArchitectAgent)
	fixturekit.Must(t, err)
	if len(th.Turns) != 3 || starts != 2 || th.Turns[0].Status() != admission.DeferredOutcome || len(th.Turns[0].Attempts) != 0 || th.Turns[0].Response != nil {
		t.Fatalf("unknown work blocked recovery: starts %d thread %+v", starts, th)
	}
	root, retry := th.Turns[1], th.Turns[2]
	if root.Request.Task != retry.Request.Task || retry.Request.ParentTurn != root.Request.TurnID || retry.Request.Cause != root.Response.ID || retry.Request.TurnID != "draft-1-2" {
		t.Fatalf("recovery lost its original authority: %+v", th)
	}
	deliveries, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	if len(deliveries) != 1 || len(deliveries[0].Continuations) != 1 {
		t.Fatalf("recovery reset delivery: %+v", deliveries)
	}
}

func TestCommitteeAnswersRetireAtFinalStartWithOriginalAttribution(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "reserved", true: "legacy"}[legacy], func(t *testing.T) {
			ctx := context.Background()
			f := newSketchedDebateFixture(t, 1, 1)
			stream := f.handIn(t, "design", fixturekit.HandedDesign)
			f.stopAtSketch(t, stream)
			cfg := f.s.current()
			repo, err := trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			defer func() { repo.Close() }()
			d := &intake.Debate{S: f.s.intake().DebateDependencies(), Repository: repo}
			fixturekit.Must(t, d.Reconcile(ctx, stream))
			ops, err := repo.Operations(stream)
			fixturekit.Must(t, err)
			var operation string
			var in intake.RoundInput
			for _, op := range ops {
				if op.Operation.Action == intake.RoundAction {
					operation = op.Operation.ID
					in, err = intake.DecodeRound(op.Operation)
					fixturekit.Must(t, err)
				}
			}
			member := intake.CommitteeAgent(1)
			fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, in, member, 1, operation, nil))
			starts := 0
			turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				if p.Scope.Turn == "answer_1" {
					state, err := repo.Workflow(stream, intake.ShedSubject)
					fixturekit.Must(t, err)
					_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "shed-owner-concluded", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: operation}, Subject: intake.ShedSubject, From: state.Value, To: "concluded-1", Reason: "Owner concluded debate"}})
					fixturekit.Must(t, err)
				}
				if err := p.BeforeStart(ctx, p.Task); err != nil {
					return coreadapter.SessionResult{}, err
				}
				starts++
				_, err := repo.Ask(ctx, member, p.Scope, "Which requirement governs this contribution?", f.clock.Now())
				fixturekit.Must(t, err)
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "committee-question"}, StartedAt: f.clock.Now(), FinalResponse: "Asked question 1"}, nil
			})
			runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
			runner.AdmitRole = nil
			_, err = runner.RunNext(ctx, stream, member, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
			fixturekit.Must(t, err)
			manager, err := repo.EnsureManager(ctx, stream, f.clock.Now(), ownerActor)
			fixturekit.Must(t, err)
			profile, _, err := f.s.roleExecution(cfg, managerRole)
			fixturekit.Must(t, err)
			request := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_answer-question", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "owner-message"}, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "answer-question", Profile: profile, Prompt: "Answer the current question"}
			_, err = repo.EnqueueTurn(ctx, request)
			fixturekit.Must(t, err)
			_, err = repo.ClaimTurnFor(ctx, stream, trace.Manager, request.TurnID, "manager-claim", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			_, err = repo.AnswerQuestion(ctx, trace.Manager, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Thread: manager.Identity.ThreadID, Turn: request.TurnID, Role: trace.Manager}, "1", "Follow the numbered criterion.", []string{"spec#1"}, f.clock.Now())
			fixturekit.Must(t, err)
			answers := f.s.intake().Answers(cfg, repo)
			if legacy {
				answers.Enqueue = nil
			}
			fixturekit.Must(t, answers.Pass(ctx))
			th, err := repo.Thread(stream, member)
			fixturekit.Must(t, err)
			if len(th.Turns) != 2 {
				t.Fatalf("answer not delivered: %+v", th)
			}
			root, answer := th.Turns[0].Request, th.Turns[1].Request
			origin, _, err := repo.TaskOrigin(answer)
			fixturekit.Must(t, err)
			if origin.ID != root.ID || answer.AgentID != member || answer.ThreadID != root.ThreadID || !legacy && answer.Task != root.Task {
				t.Fatalf("answer lost attribution: %+v", answer)
			}
			_, err = runner.RunNext(ctx, stream, member, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || starts != 1 {
				t.Fatalf("retired answer started: starts %d error %v", starts, err)
			}
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			for range 2 {
				fixturekit.Must(t, f.s.taskAdmission(repo).Recover(ctx, stream))
				fixturekit.Must(t, f.s.intake().Answers(cfg, repo).Pass(ctx))
			}
			th, err = repo.Thread(stream, member)
			fixturekit.Must(t, err)
			if len(th.Turns) != 2 || th.Turns[1].Status() != admission.SuppressedOutcome || th.Turns[1].Response != nil {
				t.Fatalf("retired answer produced a response or duplicate: %+v", th)
			}
		})
	}
}

func TestPlanningTaskIgnoresUnverifiableQuestionsFromOtherDraftRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newArchitectFixture(t, func(o *Options) { o.Architect = nil })
	stream := f.handIn(t, "design", fixturekit.HandedDesign)
	cfg := f.s.about(f.repository())
	f.stop(t)
	repo, err := trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	defer repo.Close()
	d := &intake.Drafter{S: f.s.intake().DrafterDependencies(), Repository: repo}
	fixturekit.Must(t, d.Reconcile(ctx, stream))
	ops, err := repo.Operations(stream)
	fixturekit.Must(t, err)
	var operation string
	for _, op := range ops {
		if op.Operation.Action == intake.DraftAction {
			operation = op.Operation.ID
		}
	}
	profile, _, err := f.s.roleExecution(cfg, intake.ArchitectRole)
	fixturekit.Must(t, err)
	legacy := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_unknown-question", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: intake.DraftingActor, Cause: "unavailable-response"}, ParentTurn: "unavailable-parent", AgentID: intake.ArchitectAgent, ThreadID: intake.ArchitectThread, TurnID: "draft-99-1", Profile: profile, Prompt: "Draft"}
	_, err = repo.EnqueueTurn(ctx, legacy)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, intake.ArchitectAgent, "legacy-claim", t.TempDir(), f.clock.Now())
	fixturekit.Must(t, err)
	_, err = repo.Ask(ctx, intake.ArchitectAgent, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(stream), Thread: intake.ArchitectThread, Turn: legacy.TurnID, Role: intake.ArchitectRole}, "Which input governed the interrupted run?", f.clock.Now())
	fixturekit.Must(t, err)
	header := legacy.Header
	header.Schema, header.ID, header.At = "osmia.trace.turn-response", "response_unknown-question", f.clock.Now()
	fixturekit.Must(t, repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: header, AgentID: legacy.AgentID, ThreadID: legacy.ThreadID, TurnID: legacy.TurnID, RequestID: legacy.ID, RequestRevision: 1, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: profile.Backend, ID: "legacy-session"}, SessionDirectory: q.Claim.SessionDirectory, StartedAt: f.clock.Now(), FinalResponse: "Asked question 1"}}))
	fixturekit.Must(t, repo.CompleteTurn(ctx, stream, legacy.AgentID, legacy.TurnID, q.Claim.Token, f.clock.Now()))
	before, err := repo.Thread(stream, legacy.AgentID)
	fixturekit.Must(t, err)
	fixturekit.Must(t, d.Enqueue(ctx, cfg, stream, intake.DraftInput{Draft: 1}, 1, operation, nil))
	starts := 0
	runner := f.s.threadRunner(cfg, repo, fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		fixturekit.Must(t, p.BeforeStart(ctx, p.Task))
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: profile.Backend, ID: "current-session"}, StartedAt: f.clock.Now(), FinalResponse: "Draft returned"}, nil
	}), f.clock.Now)
	runner.AdmitRole = nil
	_, err = runner.RunNext(ctx, stream, legacy.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	fixturekit.Must(t, err)
	after, err := repo.Thread(stream, legacy.AgentID)
	fixturekit.Must(t, err)
	if starts != 1 || len(after.Turns) != 2 || !reflect.DeepEqual(before.Turns[0], after.Turns[0]) {
		t.Fatalf("unrelated question obstructed current work or lost captured effects: starts %d", starts)
	}
}
