package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/review"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func seedEscalationIntent(t *testing.T, f *gateFixture) {
	t.Helper()
	putEscalationDocument(t, f, intake.HandedDocument, "handed/stdin", "Uploads must resume from the last durable chunk. Keep all owner-selected projects.", 1)
}

func putEscalationDocument(t *testing.T, f *gateFixture, id, path, content string, revision int) {
	t.Helper()
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: trace.Header{
		Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision, Project: f.repo.Project(), Workstream: fixturekit.Stream,
		At: f.now(), Actor: ownerActor, Cause: "evidence-fixture"}, Path: path, Content: content}}))
}

func requireEscalationState(t *testing.T, g intake.Gate, fragments ...string) []jev.Source {
	t.Helper()
	state, sources, err := g.State(context.Background())
	fixturekit.Must(t, err)
	for _, fragment := range fragments {
		if !strings.Contains(state, fragment) {
			t.Fatalf("missing %q in evidence: %s", fragment, state)
		}
	}
	return sources
}

func requireEscalationSource(t *testing.T, sources []jev.Source, kind, id string, revision int) {
	t.Helper()
	for _, source := range sources {
		if source.Kind == kind && source.ID == id && source.Revision == revision {
			return
		}
	}
	t.Fatalf("missing source %s %s revision %d: %+v", kind, id, revision, sources)
}

func TestInboxEvidencePreservesQuestionOptionsAuthorityAndReuse(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, architectRole} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: .99}
			f := newGateFixture(t, p)
			escalate(t, f, role, "Resume from the last chunk.", "Restart the upload.")
			fixturekit.RecordCharter(t, f.repo, "1. Preserve the durable chunk journal.")
			g := f.gates(t)[0]
			sources := requireEscalationState(t, g, "Original question", "Should uploads resume after a restart?", "Should uploads resume?", "The spec says resume; the plan says restart.", "Resume from the last chunk.", "Restart the upload.", "Uploads must resume", "Preserve the durable chunk journal.")
			requireEscalationSource(t, sources, "question", string(fixturekit.Stream)+"/1", 1)
			requireEscalationSource(t, sources, "question", string(fixturekit.Stream)+"/1", 2)
			requireEscalationSource(t, sources, "handed", string(fixturekit.Stream)+"/"+intake.HandedDocument, 1)
			f.w.handle(context.Background(), g)
			_, record, found := decisionJudgment(t, f.repo, fixturekit.Stream, g.Kind, g.Key)
			if !found || record.RequestBytes > 64<<10 || len(record.Request) == 0 {
				t.Fatalf("judgment %+v", record)
			}
			questions, err := f.repo.Questions(fixturekit.Stream)
			fixturekit.Must(t, err)
			if questions[0].Ruling == nil || questions[0].Ruling.OwnerResponse != "Resume from the last chunk." {
				t.Fatalf("ruling %+v", questions)
			}
			f.restart(p)
			f.w.handle(context.Background(), g)
			if len(p.Requests()) != 1 {
				t.Fatalf("judged again: %d", len(p.Requests()))
			}
		})
	}
}

func TestInboxRequiredEvidenceLeavesTheQuestionForTheOwner(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing intake", "late constraint", "oversize question"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: .99, pick: func(string, []string) string { return jev.Defer }}
			f := newGateFixture(t, p)
			manager := claimThread(t, f.repo, f.now(), "manager", trace.StatusRole, "manager1", "")
			asker := claimThread(t, f.repo, f.now(), "asker", architectRole, "ask", "unit1")
			question := "Which storage policy applies?"
			if scenario != "missing intake" {
				seedEscalationIntent(t, f)
			}
			if scenario == "late constraint" {
				fixturekit.RecordCharter(t, f.repo, "1. "+strings.Repeat("Local storage. ", 1000)+"Owner must approve any remote retention.")
			}
			if scenario == "oversize question" {
				question = strings.Repeat("x", 70000) + "Keep the owner-selected projects."
			}
			_, err := f.repo.Ask(context.Background(), "asker", asker, question, f.now())
			fixturekit.Must(t, err)
			_, err = f.repo.EscalateQuestions(context.Background(), "manager", manager, trace.EscalationRequest{Questions: []string{"1"}, Rephrasing: "Storage?", Blocked: "Storage implementation.", Recommendation: "Keep storage local.", Options: []string{"Keep storage local."}}, f.now())
			fixturekit.Must(t, err)
			g := f.gates(t)[0]
			if scenario == "late constraint" {
				requireEscalationState(t, g, "Owner must approve any remote retention.")
			} else {
				state, sources, err := g.State(context.Background())
				if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 {
					t.Fatalf("incomplete: %q %+v %v", state, sources, err)
				}
			}
			f.w.handle(context.Background(), g)
			if scenario != "late constraint" && len(p.Requests()) != 0 {
				t.Fatal("provider saw incomplete evidence")
			}
			questions, err := f.repo.Questions(fixturekit.Stream)
			fixturekit.Must(t, err)
			if questions[0].Ruling != nil {
				t.Fatalf("unexpected ruling: %+v", questions[0])
			}
			if scenario != "late constraint" {
				c := f.s.intake()
				c.Now = func() time.Time { return f.now().Add(intake.GateHold + time.Second) }
				entries, err := f.repo.Inbox()
				fixturekit.Must(t, err)
				card, open, err := c.EscalationCard(f.repo, entries[0], intake.InboxView(entries[0]))
				if err != nil || !open || card.Jev != nil {
					t.Fatalf("owner fallback card %+v open %v: %v", card, open, err)
				}
			}
			if scenario != "late constraint" {
				res, err := f.s.jev.Lookup(f.repo, fixturekit.Stream, g.Kind, g.Key)
				fixturekit.Must(t, err)
				if res.Recorded {
					t.Fatalf("unexpected judgment %+v", res)
				}
			}
		})
	}
}

func TestCharterProposalEvidenceComparesStandingRuleWithIndependentRuling(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{trace.CharterRatify, trace.CharterDecline} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: .99, pick: func(string, []string) string { return decision }}
			f := newGateFixture(t, p)
			manager := escalate(t, f, masonRole, "Resume from the last chunk.")
			_, api := f.s.intake().RuleInboxBy(context.Background(), f.repo, 1, "Resume from the last chunk.", nil, intake.Deciding{})
			if api != nil {
				t.Fatal(api)
			}
			fixturekit.RecordCharter(t, f.repo, "1. Preserve upload state.")
			_, err := f.repo.ProposeCharter(context.Background(), "manager", manager, "1", "Uploads resume from durable chunks.", func(string) int { return 2 }, f.now())
			fixturekit.Must(t, err)
			g := f.gates(t)[0]
			if g.Kind != jev.KindCharterProposal {
				t.Fatalf("gate %+v", g)
			}
			sources := requireEscalationState(t, g, "Preserve upload state.", "Uploads resume from durable chunks.", "Should uploads resume after a restart?", "Resume from the last chunk.")
			questions, err := f.repo.Questions(fixturekit.Stream)
			fixturekit.Must(t, err)
			requireEscalationSource(t, sources, "ruling", string(fixturekit.Stream)+"/"+questions[0].Ruling.ID, questions[0].Ruling.Revision)
			f.w.handle(context.Background(), g)
			proposal, found, err := intake.FindCharterProposal(f.repo, fixturekit.Stream, "1")
			fixturekit.Must(t, err)
			judgment, record, judged := decisionJudgment(t, f.repo, fixturekit.Stream, g.Kind, g.Key)
			if !found || !judged || proposal.Proposal.Decision != decision || proposal.Proposal.Judgment != judgment || record.Occurrence.Threshold != .9 {
				t.Fatalf("proposal %+v judgment %+v", proposal, record)
			}
		})
	}
}

func TestCancellationEvidenceRequiresEveryMemberImpactAndPresentedRevision(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"complete", "missing impact", "stale revision", "oversize impact"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: .99, pick: func(string, []string) string { return cancelReject }}
			f := newGateFixture(t, p)
			c := presentCancellation(t, f)
			c.Members[0].PullRequest = 42
			c.Members[0].Units = map[string]string{"resume": UnitContested}
			c.Impact.Streams[0].Units = []amendment.UnitImpact{{Unit: "resume", Action: "cancel"}}
			c.Request.Change += ". Tail instruction: retain merged work."
			if scenario == "missing impact" {
				c.Impact.Streams = nil
			}
			if scenario == "oversize impact" {
				c.Request.Change = strings.Repeat("x", 70000) + "Leave the final pull request as a draft."
			}
			fixturekit.Must(t, f.s.lifecycle().SaveChange(context.Background(), f.repo, &c))
			g := f.s.cancellationGate(f.repo, fixturekit.Stream, c, f.now())
			if scenario == "stale revision" {
				fixturekit.Must(t, f.s.lifecycle().SaveChange(context.Background(), f.repo, &c))
			}
			if scenario == "complete" {
				sources := requireEscalationState(t, g, "Tail instruction: retain merged work.", "42", "resume", "contested", "pull_request")
				requireEscalationSource(t, sources, "workgroup-change", workgroupChangeDocument(c.ID), c.Revision)
			} else {
				_, _, err := g.State(context.Background())
				if !errors.Is(err, decisioncontext.ErrIncomplete) {
					t.Fatalf("error %v", err)
				}
			}
			f.w.handle(context.Background(), g)
			changes, err := lifecycle.ReadChanges(f.repo, fixturekit.Stream)
			fixturekit.Must(t, err)
			if scenario == "complete" {
				if len(p.Requests()) != 1 || changes[0].Decision == nil || changes[0].Decision.Decision != "reject" {
					t.Fatalf("changes %+v", changes)
				}
			} else if len(p.Requests()) != 0 || changes[0].Decision != nil {
				t.Fatalf("incomplete impact judged: %+v", changes)
			}
		})
	}
}

func TestInboxCharterConflictUsesBothMemberChartersAndSafeFallback(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"complete", "missing cited rule", "no written options"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := &gateJev{confidence: .99}
			f := newGateFixture(t, p)
			seedEscalationIntent(t, f)
			fixturekit.RecordCharter(t, f.repo, "1. A requires a durable journal.")
			other := f.s.cfg.Project
			other.ID = config.ProjectID("p_00000000000000000000000000000022")
			other.Name, other.Clone = "B", t.TempDir()
			b, err := trace.Create(ctx, f.s.cfg.Root, other, f.now(), ownerActor)
			fixturekit.Must(t, err)
			t.Cleanup(func() { b.Close() })
			member := config.WorkstreamID("w_00000000000000000000000000000022")
			fixturekit.Must(t, b.CreateWorkstream(ctx, member, f.now(), ownerActor))
			fixturekit.RecordCharter(t, b, "1. B requires an ephemeral journal.")
			group, workgroup, err := trace.CreateWorkgroupTrace(ctx, f.s.cfg.Root, []trace.CrossRepoMember{{Workstream: fixturekit.Stream, Project: f.repo}, {Workstream: member, Project: b}}, f.now(), ownerActor, "fixture")
			fixturekit.Must(t, err)
			t.Cleanup(func() { group.Close() })
			fixturekit.Must(t, f.repo.RecordCrossRepoWorkgroup(ctx, fixturekit.Stream, workgroup.ID, f.now(), ownerActor, "fixture"))
			fixturekit.Must(t, b.RecordCrossRepoWorkgroup(ctx, member, workgroup.ID, f.now(), ownerActor, "fixture"))
			asker := claimThread(t, f.repo, f.now(), "asker", masonRole, "ask", "unit1")
			q, err := f.repo.AskCharterConflict(ctx, "asker", asker, "Which journal charter governs the coordination record?", []string{"charter#1", string(other.ID) + "/charter#1"}, f.now())
			fixturekit.Must(t, err)
			if scenario != "no written options" {
				q.Revision++
				q.Escalation.Options = []string{"Permit a durable coordination journal.", "Require ephemeral coordination state."}
				q.Actor = managerActor
				fixturekit.Must(t, f.repo.Append(ctx, q))
			}
			gates, err := f.s.intake().ReachedGates(ctx, &intake.Project{ID: group.Project(), Repository: group})
			fixturekit.Must(t, err)
			if scenario == "no written options" {
				if len(gates) != 0 || len(p.Requests()) != 0 {
					t.Fatalf("gates %+v", gates)
				}
				return
			}
			if len(gates) != 1 || gates[0].Kind != jev.KindCharterConflict {
				t.Fatalf("gates %+v", gates)
			}
			g := gates[0]
			if scenario == "missing cited rule" {
				fixturekit.RecordCharter(t, b, "2. B has no rule one.")
			}
			if scenario == "complete" {
				sources := requireEscalationState(t, g, "A requires a durable journal.", "B requires an ephemeral journal.", "Which journal charter governs", "Permit a durable coordination journal.")
				doc, err := b.Charter(ctx)
				fixturekit.Must(t, err)
				requireEscalationSource(t, sources, "charter", string(other.ID)+"/"+doc.ID, doc.Revision)
			} else {
				_, _, err := g.State(ctx)
				if !errors.Is(err, decisioncontext.ErrIncomplete) {
					t.Fatalf("error %v", err)
				}
			}
			worker := newGateWorker(f.s, &activeProject{id: group.Project(), repository: group})
			worker.handle(ctx, g)
			questions, err := f.repo.Questions(fixturekit.Stream)
			fixturekit.Must(t, err)
			if scenario == "complete" {
				_, record, found := decisionJudgment(t, group, fixturekit.Stream, g.Kind, g.Key)
				if !found || record.Occurrence.Threshold != .9 || questions[0].Ruling == nil || questions[0].Ruling.OwnerResponse != "Permit a durable coordination journal." {
					t.Fatalf("ruling %+v judgment %+v", questions, record)
				}
			} else if len(p.Requests()) != 0 || questions[0].Ruling != nil {
				t.Fatalf("incomplete conflict judged: %+v", questions)
			}
		})
	}
}

func TestCharterProposalMissingSourceRulingCannotBecomeStandingAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := &gateJev{confidence: .99}
	f := newGateFixture(t, p)
	manager := escalate(t, f, masonRole, "Resume from the last chunk.")
	_, api := f.s.intake().RuleInboxBy(ctx, f.repo, 1, "Resume from the last chunk.", nil, intake.Deciding{})
	if api != nil {
		t.Fatal(api)
	}
	proposal, err := f.repo.ProposeCharter(ctx, "manager", manager, "1", "Uploads resume from durable chunks.", func(string) int { return 1 }, f.now())
	fixturekit.Must(t, err)
	proposal.RulingRevision = 99
	body, err := json.Marshal(proposal)
	fixturekit.Must(t, err)
	putEscalationDocument(t, f, trace.CharterProposalID("1"), trace.CharterProposalPath("1"), string(body), 2)
	g := f.gates(t)[0]
	_, _, err = g.State(ctx)
	if !errors.Is(err, decisioncontext.ErrIncomplete) || !strings.Contains(err.Error(), "Source ruling") {
		t.Fatalf("error %v", err)
	}
	f.w.handle(ctx, g)
	current, found, err := intake.FindCharterProposal(f.repo, fixturekit.Stream, "1")
	fixturekit.Must(t, err)
	if !found || current.State.Value != trace.CharterProposed || len(p.Requests()) != 0 {
		t.Fatalf("proposal %+v", current)
	}
}

func TestInboxAuthorityRetainsOwnerRulingsAndExplicitHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := &gateJev{confidence: .99, pick: func(string, []string) string { return jev.Defer }}
	f := newGateFixture(t, p)
	manager := escalate(t, f, masonRole, "Resume from the last chunk.")
	_, api := f.s.intake().RuleInboxBy(ctx, f.repo, 1, "Keep journals local until I approve remote retention.", nil, intake.Deciding{})
	if api != nil {
		t.Fatal(api)
	}
	asker := claimThread(t, f.repo, f.now(), "asker2", masonRole, "ask2", "unit2")
	_, err := f.repo.Ask(ctx, "asker2", asker, "May the journal use remote retention?", f.now())
	fixturekit.Must(t, err)
	_, err = f.repo.EscalateQuestions(ctx, "manager", manager, trace.EscalationRequest{Questions: []string{"2"}, Rephrasing: "May journals leave the machine?", Blocked: "Storage implementation.", Recommendation: "Keep storage local.", Options: []string{"Keep storage local."}}, f.now())
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.s.setPause(runtime.Pause{Target: runtime.Target{Scope: "workstream", Project: f.repo.Project(), Workstream: fixturekit.Stream}, Mode: "hard", Source: runtime.PauseOwner, Reason: "Wait for my storage review.", SetAt: f.now()}))
	g := f.gates(t)[0]
	requireEscalationState(t, g, "Keep journals local until I approve remote retention.", "Wait for my storage review.", "Explicit owner holds", "Current ruling on question 1")
	f.w.handle(ctx, g)
	res, err := f.s.jev.Lookup(f.repo, fixturekit.Stream, g.Kind, g.Key)
	fixturekit.Must(t, err)
	questions, err := f.repo.Questions(fixturekit.Stream)
	fixturekit.Must(t, err)
	if res.Status != jev.Nonbinding || !res.Deferred || questions[1].Ruling != nil || len(p.Requests()) != 1 {
		t.Fatalf("result %+v questions %+v", res, questions)
	}
}

func TestEscalatedContestRejectsMissingOrTruncatedAttemptEvidence(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing intent", "missing output", "truncated checks"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			newFixture := newContestFixture
			if scenario == "missing intent" {
				newFixture = newContestFixtureWithoutIntent
			}
			c := newFixture(t, "contest-evidence")
			p := &gateJev{confidence: .99}
			c.f.s.jev = gateJudge(c.f.clock.Now, p)
			c.contest(t)
			if out := c.resolve(t, `{"unit":"resume","decision":"escalate","note":"The candidate needs an owner decision."}`); !strings.Contains(out, `"recorded":true`) {
				t.Fatal(out)
			}
			if scenario != "missing intent" {
				run := execution.UnitCheckRun{Unit: "resume", Run: 99, Report: 1, Status: "failed", ExitCode: 1, Output: "The journal did not survive restart.", OutputPath: "units/resume/checks-99-output.txt", OutputRevision: 1, Truncated: scenario == "truncated checks"}
				if scenario == "truncated checks" {
					run.OutputPath, run.OutputRevision = "", 0
				}
				body, err := json.Marshal(run)
				fixturekit.Must(t, err)
				fixturekit.Must(t, c.repo.RecordDocuments(ctx, []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: execution.CheckDocumentID("resume", 99), Revision: 1, Project: c.repo.Project(), Workstream: c.stream, Unit: "resume", At: c.f.clock.Now(), Actor: serviceActor, Cause: "fixture"}, Path: execution.CheckPath("resume", 99), Content: string(body)}}))
			}
			g, _, err := c.f.s.contestedGate(c.repo, c.stream, "resume")
			fixturekit.Must(t, err)
			if g == nil {
				t.Fatal("missing contest gate")
			}
			_, _, err = g.State(ctx)
			if !errors.Is(err, decisioncontext.ErrIncomplete) {
				t.Fatalf("error %v", err)
			}
			if scenario == "missing intent" && !strings.Contains(err.Error(), "Owner intent baseline") || scenario == "missing output" && !strings.Contains(err.Error(), "units/resume/checks-99-output.txt") || scenario == "truncated checks" && !strings.Contains(err.Error(), "truncated") {
				t.Fatalf("missing specific check evidence diagnostic: %v", err)
			}
			w := newGateWorker(c.f.s, &activeProject{id: c.repo.Project(), repository: c.repo})
			w.handle(ctx, *g)
			res, err := c.f.s.jev.Lookup(c.repo, c.stream, g.Kind, g.Key)
			fixturekit.Must(t, err)
			state, err := c.repo.Workflow(c.stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			if res.Recorded || len(p.Requests()) != 0 || state.Value != UnitContested {
				t.Fatalf("judgment %+v state %+v", res, state)
			}
			controller := c.f.s.intake()
			controller.Now = func() time.Time { return c.f.clock.Now().Add(intake.GateHold + time.Second) }
			card, open, err := controller.ContestedCard(c.repo, c.stream, "resume")
			if err != nil || !open || card.Jev != nil {
				t.Fatalf("owner fallback card %+v open %v: %v", card, open, err)
			}
		})
	}
}

func TestEscalatedContestRequiresItsCurrentAttemptDespiteOlderResponses(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"response", "request", "prepared review", "unreadable review input"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			c := newContestFixture(t, "current-contest-attempt")
			p := &gateJev{confidence: .99}
			c.f.s.jev = gateJudge(c.f.clock.Now, p)
			older := c.contest(t)
			responses, err := trace.Read[trace.TurnResponse](c.repo, c.stream)
			fixturekit.Must(t, err)
			found := false
			for _, response := range responses {
				found = found || response.Unit == "resume" && response.ID == older.Cause
			}
			if !found {
				t.Fatal("missing older review response in fixture")
			}
			current := older
			current.ID = "current-contest"
			current.Cause = "missing-current-review-response"
			want := current.Cause
			if scenario != "response" {
				var response trace.TurnResponse
				for _, prior := range responses {
					if prior.ID == older.Cause {
						response = prior
					}
				}
				request, err := trace.Get[trace.TurnRequest](c.repo, c.stream, response.RequestID, response.RequestRevision)
				fixturekit.Must(t, err)
				response.ID, response.AgentID, response.ThreadID = "current-review-response", "detached-review", "detached-review"
				response.TurnID = "current-review-turn"
				response.RequestID, response.RequestRevision = "current-review-request", 1
				if scenario != "request" {
					request.ID, request.AgentID, request.ThreadID, request.TurnID = response.RequestID, response.AgentID, response.ThreadID, response.TurnID
					identity, err := review.IdentityInPrompt(request.Prompt)
					fixturekit.Must(t, err)
					identity.Report = "units/resume/report.json revision 99"
					body, err := json.Marshal(identity)
					fixturekit.Must(t, err)
					request.Prompt = "The candidate identity is:\n" + string(body) + "\n\nReview the current candidate."
					if scenario == "unreadable review input" {
						request.Prompt = "The candidate identity is:\n{\n\nReview the current candidate."
					}
					fixturekit.Must(t, c.repo.Append(ctx, request))
				}
				fixturekit.Must(t, c.repo.Append(ctx, response))
				current.Cause = response.ID
				want = response.RequestID
				if scenario == "prepared review" {
					want = execution.ReviewDocument("resume")
				}
			}
			current.At = c.f.clock.Now()
			state, err := c.repo.Workflow(c.stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			reopen := older
			reopen.ID, reopen.From, reopen.To = "review-again", UnitContested, UnitReviewing
			_, err = c.repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: reopen})
			fixturekit.Must(t, err)
			state, err = c.repo.Workflow(c.stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			_, err = c.repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: current})
			fixturekit.Must(t, err)
			if out := c.resolve(t, `{"unit":"resume","decision":"escalate","note":"The current review ended without a verdict."}`); !strings.Contains(out, `"recorded":true`) {
				t.Fatal(out)
			}
			g, _, err := c.f.s.contestedGate(c.repo, c.stream, "resume")
			fixturekit.Must(t, err)
			if g == nil {
				t.Fatal("missing contest gate")
			}
			_, _, err = g.State(ctx)
			if !errors.Is(err, decisioncontext.ErrIncomplete) || !strings.Contains(err.Error(), want) {
				t.Fatalf("current attempt must be explicitly incomplete: %v", err)
			}
			w := newGateWorker(c.f.s, &activeProject{id: c.repo.Project(), repository: c.repo})
			w.handle(ctx, *g)
			res, err := c.f.s.jev.Lookup(c.repo, c.stream, g.Kind, g.Key)
			fixturekit.Must(t, err)
			state, err = c.repo.Workflow(c.stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			if res.Recorded || len(p.Requests()) != 0 || state.Value != UnitContested {
				t.Fatalf("judgment %+v state %+v", res, state)
			}
		})
	}
}

func TestEscalatedContestRequiresReferencedRecords(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"report revision", "check report revision", "review check", "review turn", "unreadable report", "unreadable review", "unreadable check"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			c := newContestFixture(t, "contest-record-references")
			p := &gateJev{confidence: .99}
			c.f.s.jev = gateJudge(c.f.clock.Now, p)
			c.contest(t)
			if out := c.resolve(t, `{"unit":"resume","decision":"escalate","note":"The current failure needs an owner decision."}`); !strings.Contains(out, `"recorded":true`) {
				t.Fatal(out)
			}
			docs, err := trace.Read[trace.Document](c.repo, c.stream)
			fixturekit.Must(t, err)
			id := execution.ReviewDocument("resume")
			if scenario == "check report revision" || scenario == "unreadable check" {
				id = execution.CheckDocumentID("resume", 1)
			} else if scenario == "unreadable report" {
				id = execution.ReportDocument("resume")
			}
			var doc trace.Document
			for _, d := range docs {
				if d.ID == id {
					doc = d
				}
			}
			if doc.Revision == 0 {
				t.Fatalf("missing fixture record %s", id)
			}
			want := decisioncontext.Source{Kind: "unit-report", ID: execution.ReportDocument("resume"), Revision: 99}
			availability := decisioncontext.Missing
			if strings.HasPrefix(scenario, "unreadable") {
				doc.Content = "{"
				want = decisioncontext.Source{Kind: "unit-record", ID: id, Revision: doc.Revision + 1}
				availability = decisioncontext.Unreadable
			} else {
				var value any
				if scenario == "check report revision" {
					var run execution.UnitCheckRun
					fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &run))
					run.Report = 99
					value = run
				} else {
					var identity execution.UnitReviewIdentity
					fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &identity))
					if scenario == "report revision" {
						identity.Report = "units/resume/report.json revision 99"
						value = identity
					} else {
						result := execution.UnitReviewResult{Identity: identity, Turn: "missing-review-turn"}
						want = decisioncontext.Source{Kind: "unit-turn", ID: result.Turn}
						if scenario == "review check" {
							result.Checks, result.Turn = 99, execution.CheckDocumentID("resume", 99)
							want = decisioncontext.Source{Kind: "unit-check", ID: result.Turn}
						}
						value = result
					}
				}
				body, err := json.Marshal(value)
				fixturekit.Must(t, err)
				doc.Content = string(body)
			}
			doc.Revision++
			doc.At = c.f.clock.Now()
			fixturekit.Must(t, c.repo.RecordDocuments(ctx, []trace.Document{doc}))
			g, _, err := c.f.s.contestedGate(c.repo, c.stream, "resume")
			fixturekit.Must(t, err)
			if g == nil {
				t.Fatal("missing contest gate")
			}
			state, sources, err := g.State(ctx)
			var incomplete *decisioncontext.IncompleteError
			if !errors.As(err, &incomplete) || state != "" || len(sources) != 0 {
				t.Fatalf("incomplete request: %q %+v %v", state, sources, err)
			}
			found := false
			for _, diagnostic := range incomplete.Diagnostics {
				found = found || diagnostic.Source == want && diagnostic.Availability == availability && diagnostic.Required && !diagnostic.Supplied
			}
			if !found {
				t.Fatalf("missing diagnostic for %+v: %+v", want, incomplete.Diagnostics)
			}
			w := newGateWorker(c.f.s, &activeProject{id: c.repo.Project(), repository: c.repo})
			w.handle(ctx, *g)
			res, err := c.f.s.jev.Lookup(c.repo, c.stream, g.Kind, g.Key)
			fixturekit.Must(t, err)
			workflow, err := c.repo.Workflow(c.stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			if res.Recorded || len(p.Requests()) != 0 || workflow.Value != UnitContested {
				t.Fatalf("judgment %+v state %+v", res, workflow)
			}
		})
	}
}

func TestCharterProposalRequiresItsCitedStandingRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := &gateJev{confidence: .99}
	f := newGateFixture(t, p)
	manager := escalate(t, f, masonRole, "Resume from the last chunk.")
	_, api := f.s.intake().RuleInboxBy(ctx, f.repo, 1, "Resume from the last chunk.", nil, intake.Deciding{})
	if api != nil {
		t.Fatal(api)
	}
	fixturekit.RecordCharter(t, f.repo, "1. Preserve upload state.")
	_, err := f.repo.ProposeCharterFor(ctx, "manager", manager, "1", "Uploads resume from durable chunks.", "charter#1", func(string) int { return 2 }, f.now())
	fixturekit.Must(t, err)
	g := f.gates(t)[0]
	requireEscalationState(t, g, "Standing rule cited by the charter proposal", "Preserve upload state.")
	fixturekit.RecordCharter(t, f.repo, "2. Keep journals local.")
	_, _, err = g.State(ctx)
	if !errors.Is(err, decisioncontext.ErrIncomplete) || !strings.Contains(err.Error(), "Standing rule cited") {
		t.Fatalf("error %v", err)
	}
	f.w.handle(ctx, g)
	current, found, err := intake.FindCharterProposal(f.repo, fixturekit.Stream, "1")
	fixturekit.Must(t, err)
	if !found || current.State.Value != trace.CharterProposed || len(p.Requests()) != 0 {
		t.Fatalf("proposal %+v", current)
	}
}
