package executionjourney

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

type reportReviewReceipt struct {
	document trace.Document
	turn     trace.QueuedTurn
	sources  []trace.Transition
	notices  []trace.OutboxEntry
}

func reportReviewReceipts(t *testing.T, repo *trace.Repository, stream config.WorkstreamID) []reportReviewReceipt {
	t.Helper()
	docs, err := trace.Read[trace.Document](repo, stream)
	fixturekit.Must(t, err)
	transitions, err := trace.Read[trace.Transition](repo, stream)
	fixturekit.Must(t, err)
	entries, err := repo.Outbox(stream)
	fixturekit.Must(t, err)
	routes, err := router.Records(repo, stream)
	fixturekit.Must(t, err)
	var receipts []reportReviewReceipt
	for _, unit := range []string{"resume", "dedupe"} {
		th, err := repo.Thread(stream, intake.MasonAgent(unit))
		fixturekit.Must(t, err)
		if len(th.Turns) != 1 || th.Turns[0].Response == nil || th.Turns[0].CompletedAt.IsZero() {
			t.Fatalf("report lost its one completed mason turn: %+v", th)
		}
		turn := th.Turns[0]
		outcome := turn.Response.Result.Outcome
		wantOutcome, wantStatus := "approved", "idle"
		if unit == "dedupe" {
			wantOutcome, wantStatus = "Built", "failed"
		}
		var done struct {
			Outcome     string `json:"outcome"`
			OwnerAction string `json:"owner_action"`
		}
		if outcome == nil || outcome.Status != execution.MasonDone || outcome.Card == nil ||
			*outcome.Card != intakefixture.ExampleCard || turn.Status() != wantStatus {
			t.Fatalf("report lost its accepted done effect: %+v", turn)
		}
		fixturekit.Must(t, json.Unmarshal([]byte(outcome.Report), &done))
		if done.Outcome != wantOutcome || done.OwnerAction != "Review the candidate." {
			t.Fatalf("structured report or owner action changed: %+v", done)
		}
		receipt := reportReviewReceipt{turn: turn}
		count := 0
		for _, doc := range docs {
			if doc.ID == execution.ReportDocument(unit) {
				receipt.document = doc
				count++
			}
		}
		doc := receipt.document
		wantHeader := trace.Header{
			Schema: "osmia.trace.document", Version: trace.Version, ID: execution.ReportDocument(unit), Revision: 1,
			Project: repo.Project(), Workstream: stream, Unit: unit, At: doc.At,
			Actor: intake.MasonActor, Cause: turn.Response.ID, Depth: turn.Request.Depth,
		}
		if count != 1 || doc.At.IsZero() || doc.Header != wantHeader || doc.Path != fmt.Sprintf("units/%s/report.json", unit) {
			t.Fatalf("report document lacks exact response provenance: %+v count=%d", doc, count)
		}
		var report execution.UnitReport
		fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &report))
		wantReport := execution.UnitReport{
			Unit: unit, Turn: execution.MasonTurnID(unit), Seal: 1, Outcome: wantOutcome,
			Card: &intakefixture.ExampleCard, Branch: execution.UnitBranch(stream, unit), Base: report.Base, Candidate: report.Candidate,
		}
		if report.Base == "" || report.Candidate == "" || !reflect.DeepEqual(report, wantReport) {
			t.Fatalf("report does not retain its exact unit/candidate/card: %+v", report)
		}
		for _, id := range []string{execution.MasonTransitionID(unit), execution.CheckingTransitionID(unit, 1)} {
			source := intakefixture.TransitionByID(t, repo, stream, id)
			want := trace.Transition{Header: trace.Header{
				Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1,
				Project: repo.Project(), Workstream: stream, Unit: unit, At: source.At, Actor: intake.MasonActor,
				Cause: trace.UnitSubject(unit) + "-" + intake.UnitReady,
			}, Subject: trace.UnitSubject(unit), From: intake.UnitReady, To: intake.UnitImplementing,
				Reason: fmt.Sprintf("unit %s is the next ready unit of the plan of seal 1; its mason works in the unit's workspace on %s, created from %s at %s", unit, report.Branch, intake.FeatureBranch(stream), report.Base), DecidedBy: trace.DecidedByCode, DefaultTo: intake.UnitImplementing}
			body := fmt.Sprintf("Unit %s is implementing: its mason works on it in its unit workspace on %s.", unit, report.Branch)
			event := trace.Progress(id, "unit", body)
			if id == execution.CheckingTransitionID(unit, 1) {
				want.Cause = turn.Response.ID
				want.From, want.To, want.DefaultTo = intake.UnitImplementing, execution.UnitChecking, execution.UnitChecking
				want.Reason = fmt.Sprintf("the mason of unit %s reported done on turn %s; its candidate is %s on %s, from %s at %s, and its report is %s revision 1",
					unit, turn.Request.TurnID, report.Candidate, report.Branch, intake.FeatureBranch(stream), report.Base, doc.Path)
				matched := 0
				for _, route := range routes {
					if route.Transition == id {
						if route.Subject != want.Subject || route.Trigger != execution.TriggerMasonDone || route.Cause != turn.Response.ID ||
							route.State != router.StateCommitted || route.From != want.From || route.Target != want.To || route.Default != want.DefaultTo {
							t.Fatalf("checking lacks its completed-report workflow judgment: %+v", route)
						}
						want.DecidedBy, want.Judgment, want.At = route.DecidedBy, route.Judgment, route.Decided
						matched++
					}
				}
				if matched != 1 {
					t.Fatalf("checking has %d supporting report routes", matched)
				}
				body = fmt.Sprintf("Unit %s is checking: its mason reported done on turn %s; its report is %s revision 1. Headline: Uploads resume; Needs you: Review the candidate.",
					unit, turn.Request.TurnID, doc.Path)
				event = trace.Notice(id, "unit", body)
			} else if turn.Request.Cause != id || turn.Request.Actor != intake.MasonActor || turn.Request.Unit != unit ||
				turn.Request.AgentID != intake.MasonAgent(unit) || turn.Request.ThreadID != th.Identity.ThreadID {
				t.Fatalf("implementation lacks its exact start task: %+v", turn.Request)
			}
			occurrences := 0
			for _, tr := range transitions {
				if tr.ID == id {
					occurrences++
				}
			}
			if occurrences != 1 || source.At.IsZero() || !reflect.DeepEqual(source, want) {
				t.Fatalf("report source differs: got=%+v want=%+v count=%d", source, want, occurrences)
			}
			assertSettledUnitNotice(t, repo, stream, id, event.Kind, body)
			for _, entry := range entries {
				if entry.TransitionID != id {
					continue
				}
				acks := 0
				for _, action := range entry.History {
					if action.Kind == "acknowledge" {
						acks++
					}
				}
				if entry.Event != event || !entry.At.Equal(source.At) || acks != 1 {
					t.Fatalf("report event or durable acknowledgement differs: %+v", entry)
				}
				receipt.notices = append(receipt.notices, entry)
			}
			receipt.sources = append(receipt.sources, source)
		}
		receipts = append(receipts, receipt)
	}
	return receipts
}

func assertReportReceipts(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, before []reportReviewReceipt) {
	t.Helper()
	if after := reportReviewReceipts(t, repo, stream); !reflect.DeepEqual(after, before) {
		t.Fatalf("reconciliation changed reports, captured done effects, sources or receipts: before=%+v after=%+v", before, after)
	}
}

func assertReportJudgments(t *testing.T, f *journey.ShedFixture, activity *classificationActivity, requests []systemone.Request, stream config.WorkstreamID) {
	t.Helper()
	assertParallelJudgments(t, f, activity, requests, map[config.WorkstreamID]parallelManagerState{
		stream: {judgments: map[string]bool{}},
	})
}

func awaitReportReviewers(t *testing.T, f *journey.ShedFixture, log *fixturekit.PromptLog, stream config.WorkstreamID) {
	t.Helper()
	for _, unit := range []string{"resume", "dedupe"} {
		intakefixture.Soon(t, "the independent reviewer to execute its outstanding task", func() bool {
			th := f.Thread(t, stream, intake.ReviewerAgent(unit))
			if len(th.Turns) == 0 {
				return false
			}
			turn := th.Turns[len(th.Turns)-1]
			_, invoked := log.Turn(turn.Request.TurnID)
			return turn.Claim != nil && turn.CompletedAt.IsZero() && invoked
		})
	}
}

func assertReportWorkers(t *testing.T, f *journey.ShedFixture, log *fixturekit.PromptLog, stream config.WorkstreamID) {
	t.Helper()
	threads, err := f.Repository().Threads(stream)
	fixturekit.Must(t, err)
	known := map[string]trace.TurnRequest{}
	for _, th := range threads {
		if th.Identity.Role != intake.MasonRole && th.Identity.Role != intake.ReviewerRole {
			continue
		}
		for _, turn := range th.Turns {
			known[turn.Request.TurnID] = turn.Request
		}
	}
	counts := map[string]int{}
	for _, call := range log.Turns() {
		req, found := known[call.Name]
		if !found {
			t.Fatalf("model invoked without a report/review workflow request: %+v", call)
		}
		counts[req.ID]++
	}
	for _, unit := range []string{"resume", "dedupe"} {
		mason := f.Thread(t, stream, intake.MasonAgent(unit))
		if len(mason.Turns) != 1 || counts[mason.Turns[0].Request.ID] != 1 {
			t.Fatalf("report restart repeated mason execution: %+v counts=%v", mason, counts)
		}
		var report execution.UnitReport
		docs := reports(f, t, stream, unit)
		fixturekit.Must(t, json.Unmarshal([]byte(docs[0].Content), &report))
		checkCandidate(f, t, stream, report)
		reviewer := f.Thread(t, stream, intake.ReviewerAgent(unit))
		if len(reviewer.Turns) != 2 {
			t.Fatalf("restart lost the original reviewer or its recovery: %+v", reviewer)
		}
		for _, turn := range reviewer.Turns {
			if turn.Claim != nil && counts[turn.Request.ID] != 1 {
				t.Fatalf("review request invoked %d models: %+v", counts[turn.Request.ID], turn)
			}
		}
	}
	t.Logf("two accepted report effects and original mason executions retained once; %d authorized worker model calls; zero report/start manager activity", len(log.Turns()))
}
