package service

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestClimbInterruptionsExhaustWithoutAnotherTurnAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, reviewerRole} {
		for _, count := range []int{execution.MaxRecoveries, execution.MaxRecoveries + 1, 5} {
			t.Run(fmt.Sprintf("%s/%d", role, count), func(t *testing.T) {
				f, stream, repo := newReviewFixture(t, "climb-interruption")
				ctx := context.Background()
				cfg := f.s.about(repo)
				defer func() { repo.Close() }()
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
				approvalHeader := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: trace.ClimbApprovalID, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "owner-approval"}
				_, err = repo.RecordDocumentsWith(ctx, []trace.Document{{Header: approvalHeader, Path: "climb/approval.json", Content: string(approval)}}, trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "climb-approved", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "owner-approval"}, Subject: climb.InnerSubject, To: climb.InnerClimbing, Reason: "owner approved evaluator"}})
				fixturekit.Must(t, err)
				header := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: trace.ClimbJournalID(1), Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: foremanActor, Cause: "climb"}
				_, err = repo.RecordDocumentsWith(ctx, []trace.Document{{Header: header, Path: trace.ClimbJournalPath(1), Content: string(data)}}, trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "attempt-started", Revision: 1, Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: foremanActor, Cause: "climb"}, Subject: trace.ClimbAttemptSubject(1), To: string(phase), Reason: "approved attempt"}})
				fixturekit.Must(t, err)
				fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: agent, Revision: 1, Project: repo.Project(), Workstream: stream, Unit: unit, At: f.clock.Now(), Actor: foremanActor, Cause: "climb"}, Role: role, ThreadID: agent}))
				if role == masonRole {
					_, _, err := newUnitWorkspaces(cfg, repo).open(ctx, stream, unit)
					fixturekit.Must(t, err)
				}
				profile, _, err := f.s.roleExecution(cfg, role)
				fixturekit.Must(t, err)
				req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + turn, Revision: 1, Project: repo.Project(), Workstream: stream, Unit: unit, At: f.clock.Now(), Actor: foremanActor, Cause: trace.ClimbJournalID(1)}, AgentID: agent, ThreadID: agent, TurnID: turn, Profile: profile, Prompt: "perform the approved attempt"}
				first, err := f.s.enqueueExecution(ctx, repo, req)
				fixturekit.Must(t, err)
				ref := first.Request.Task
				reconcile := func() bool {
					host, err := f.s.execution().ClimbHost(repo, stream)
					fixturekit.Must(t, err)
					if role == masonRole {
						result, err := host.Mason(ctx, climb.MasonRequest{Journal: j})
						fixturekit.Must(t, err)
						if !result.Pending && !strings.Contains(result.NoCandidate, "interrupted in a row") {
							t.Fatalf("missing interruption diagnosis: %+v", result)
						}
						return result.Pending
					}
					result, err := host.Review(ctx, climb.ReviewRequest{Journal: j})
					fixturekit.Must(t, err)
					if !result.Pending && (result.Review.Approved || !strings.Contains(result.Review.Notes, "without a verdict") || result.Review.Turn != req.TurnID) {
						t.Fatalf("interruption became a verdict: %+v", result)
					}
					return result.Pending
				}
				for n := 1; n <= count; n++ {
					q, err := repo.ClaimTurn(ctx, stream, agent, fmt.Sprintf("claim-%d", n), filepath.Join(t.TempDir(), "session"), f.clock.Now())
					fixturekit.Must(t, err)
					clean := count == 5 && n == 2
					if clean {
						h := q.Request.Header
						h.Schema, h.ID, h.At = "osmia.trace.turn-response", trace.EventID(q.Request.ID, "response"), q.Claim.At
						response := trace.TurnResponse{Header: h, AgentID: agent, ThreadID: agent, TurnID: q.Request.TurnID, RequestID: q.Request.ID, RequestRevision: q.Request.Revision, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: q.Request.Profile.Backend, ID: "captured-clean"}, StartedAt: q.Claim.At, SessionDirectory: q.Claim.SessionDirectory, FinalResponse: "continue the approved work"}}
						fixturekit.Must(t, repo.CaptureTurn(ctx, q.Claim.Token, response))
						fixturekit.Must(t, repo.CompleteTurn(ctx, stream, agent, q.Request.TurnID, q.Claim.Token, f.clock.Now()))
					}
					fixturekit.Must(t, repo.Close())
					repo, err = trace.Open(cfg.Root, cfg.Project)
					fixturekit.Must(t, err)
					if !clean {
						fixturekit.Must(t, repo.AbandonTurn(ctx, stream, agent, q.Request.TurnID, f.clock.Now()))
					}
					th, err := repo.Thread(stream, agent)
					fixturekit.Must(t, err)
					last := th.Turns[len(th.Turns)-1]
					req = last.Request
					if last.Request.Task != ref {
						t.Fatalf("recovery changed original delivery: %+v", last.Request)
					}
					if n < count && execution.InterruptedInARow(th) < execution.MaxRecoveries {
						if !reconcile() {
							t.Fatal("recovery stopped below the bound")
						}
					} else if n < count {
						req.TurnID = fmt.Sprintf("%s-recover-%d", last.Request.TurnID, last.Sequence)
						req.ID, req.Cause, req.ParentTurn = "request_"+req.TurnID, last.Response.ID, last.Request.TurnID
						_, err := f.s.enqueueExecution(ctx, repo, req)
						fixturekit.Must(t, err)
					}
				}
				for range 2 {
					if reconcile() {
						t.Fatal("exhausted attempt remained pending")
					}
					th, err := repo.Thread(stream, agent)
					fixturekit.Must(t, err)
					if len(th.Turns) != count {
						t.Fatalf("exhaustion enqueued another model turn: %+v", th)
					}
					fixturekit.Must(t, repo.Close())
					repo, err = trace.Open(cfg.Root, cfg.Project)
					fixturekit.Must(t, err)
				}
				d, err := repo.TaskDelivery(ref)
				fixturekit.Must(t, err)
				if d.Request.TurnID != first.Request.TurnID || len(d.Requests()) != count {
					t.Fatalf("delivery ancestry changed: %+v", d)
				}
				if got := f.s.taskAdmission(repo).Assess(ctx, ref); got.Disposition != admission.Actionable {
					t.Fatalf("test lost task authority: %+v", got)
				}
				runner := f.s.threadRunner(cfg, repo, fixturekit.TurnsFunc(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					t.Error("exhausted history invoked a model")
					return coreadapter.SessionResult{}, nil
				}), f.clock.Now)
				_, err = runner.RunNext(ctx, stream, agent, coreadapter.PreparedTurn{})
				if err != nil && err != trace.ErrNoTurn {
					t.Fatal(err)
				}
			})
		}
	}
}
