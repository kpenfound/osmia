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

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func putManagerEvidence(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, at time.Time, id, path, content string, revision int) {
	t.Helper()
	fixturekit.Must(t, repo.RecordDocuments(context.Background(), []trace.Document{{
		Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision,
			Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "fixture"},
		Path: path, Content: content,
	}}))
}

func ensureManagerIntent(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, at time.Time) {
	t.Helper()
	docs, err := trace.Read[trace.Document](repo, stream)
	fixturekit.Must(t, err)
	if !slices.ContainsFunc(docs, func(d trace.Document) bool { return d.ID == intake.HandedDocument }) {
		putManagerEvidence(t, repo, stream, at, intake.HandedDocument, "handed/input.md", fixturekit.HandedDesign, 1)
	}
	charter, err := repo.Charter(context.Background())
	fixturekit.Must(t, err)
	if strings.TrimSpace(charter.Content) == "" {
		fixturekit.RecordCharter(t, repo, "1. Preserve acknowledged chunks.\n")
	}
}

func seedManagerDecisionDocuments(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, at time.Time) {
	t.Helper()
	ensureManagerIntent(t, repo, stream, at)
	graph := strings.ReplaceAll(fixturekit.ValidPlan, "resume", "unit1")
	putManagerEvidence(t, repo, stream, at, plan.SpecDocument, plan.SpecPath, fixturekit.ValidSpec, 1)
	putManagerEvidence(t, repo, stream, at, plan.PlanDocument, plan.PlanPath, graph, 1)
	body, err := seal.Encode(seal.Seal{Version: 1, Seal: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1},
		SpecHash: seal.SpecHash(fixturekit.ValidSpec), Base: seal.Base{Remote: "upstream", Branch: "main", Commit: "base"},
		Branch: "feature", Workspace: "/fixture"})
	fixturekit.Must(t, err)
	putManagerEvidence(t, repo, stream, at, seal.DocumentID, seal.Path, string(body), 1)
}

func managerRequestState(t *testing.T, p *gateJev) string {
	t.Helper()
	requests := p.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want one", len(requests))
	}
	state, ok := requests[0].State.(string)
	if !ok {
		t.Fatalf("state = %T", requests[0].State)
	}
	for _, want := range []string{"Required evidence: complete", "Applicable authority", "Legacy intake baseline", "Explicit owner holds", "Manager's investigation (assertions, not owner authority)"} {
		if !strings.Contains(state, want) {
			t.Fatalf("request lacks %q: %s", want, state)
		}
	}
	return state
}

func TestManagerQuestionIncludesWholeGoverningEvidenceAndReusesItsAnswer(t *testing.T) {
	t.Parallel()
	p := &gateJev{confidence: .97}
	k := newDecideKit(t, p, masonRole)
	late := strings.Repeat("Evidence context. ", 1700) + "Owner prohibits remote upload storage."
	putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), plan.SpecDocument, plan.SpecPath, late, 2)
	current, doc, _, err := seal.Latest(k.f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	current.Revision.Spec = 2
	body, err := seal.Encode(current)
	fixturekit.Must(t, err)
	putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), seal.DocumentID, seal.Path, string(body), doc.Revision+1)
	if got := k.call(t, k.decide, decideQuestion); got["decision"] != "binding" {
		t.Fatalf("decide: %v", got)
	}
	state := managerRequestState(t, p)
	if !strings.Contains(state, "Owner prohibits remote upload storage.") || !strings.Contains(state, "Should uploads resume after a restart?") {
		t.Fatalf("missing decision evidence: %s", state)
	}
	_, record, _ := decisionJudgment(t, k.f.repo, fixturekit.Stream, jev.KindQuestionRouting, jev.QuestionKey("1"))
	if !slices.Contains(record.Sources, jev.Source{Kind: "spec", ID: plan.SpecDocument, Revision: 2}) || record.Version != 3 || len(record.Request) != record.RequestBytes {
		t.Fatalf("judgment provenance or retention: %+v", record)
	}
	k.f.s.jev = gateJudge(k.f.now, p)
	if got := k.call(t, k.decide, decideQuestion); got["decision"] != "binding" || len(p.Requests()) != 1 {
		t.Fatalf("recorded answer was not reused: %v", got)
	}
}

func TestManagerEvidenceFailuresRecordFallbackAndPermitManagerHandling(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing pinned spec", "required content exceeds budget", "envelope exceeds budget"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: .99}
			k := newDecideKit(t, p, masonRole)
			input := decideQuestion
			if scenario == "envelope exceeds budget" {
				k.f.s.jev.Config = func() config.Jev { return config.Jev{Model: strings.Repeat("m", 70000)} }
			} else {
				current, doc, _, err := seal.Latest(k.f.repo, fixturekit.Stream)
				fixturekit.Must(t, err)
				current.Revision.Spec = 2
				if scenario == "required content exceeds budget" {
					putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), plan.SpecDocument, plan.SpecPath, strings.Repeat("x", 70000)+"Keep storage local.", 2)
				}
				body, err := seal.Encode(current)
				fixturekit.Must(t, err)
				putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), seal.DocumentID, seal.Path, string(body), doc.Revision+1)
			}
			got := k.call(t, k.decide, input)
			if got["decision"] != "manager" || got["pick"] != nil || len(p.Requests()) != 0 {
				t.Fatalf("unsafe judgment: %v, requests %d", got, len(p.Requests()))
			}
			want := decisioncontext.ErrIncomplete.Error()
			if scenario == "envelope exceeds budget" {
				want = decisioncontext.ErrBudget.Error()
			}
			res, err := k.f.s.jev.Lookup(k.f.repo, fixturekit.Stream, jev.KindQuestionRouting, jev.QuestionKey("1"))
			fixturekit.Must(t, err)
			if res.Status != jev.FallbackOnly || res.Judgment == "" || res.Reason != jev.ReasonRejected || !strings.Contains(res.Detail, want) {
				t.Fatalf("fallback = %+v, want %q", res, want)
			}
			if got := k.call(t, k.tools["answer"], answerUploads); got["recorded"] != true {
				t.Fatalf("manager fallback blocked: %v", got)
			}
		})
	}
}

func TestManagerEvidenceChangedDuringAJudgmentPreventsItsProviderRetry(t *testing.T) {
	t.Parallel()
	for _, incomplete := range []bool{false, true} {
		t.Run(fmt.Sprintf("incomplete=%t", incomplete), func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: .97}
			k := newDecideKit(t, p, masonRole)
			p.wait = func(context.Context, string) error {
				if !incomplete {
					fixturekit.RecordCharter(t, k.f.repo, "1. Uploads never leave the device.\n")
				} else {
					current, doc, _, err := seal.Latest(k.f.repo, fixturekit.Stream)
					fixturekit.Must(t, err)
					current.Revision.Spec = 2
					body, err := seal.Encode(current)
					fixturekit.Must(t, err)
					putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), seal.DocumentID, seal.Path, string(body), doc.Revision+1)
				}
				return &systemone.Error{Kind: systemone.KindUnavailable, Message: "temporary provider failure"}
			}
			want := admission.Obsolete
			if incomplete {
				want = admission.Unknown
			}
			_, err := k.decide.Handle(context.Background(), json.RawMessage(decideQuestion))
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || blocked.Assessment.Disposition != want || len(p.Requests()) != 1 {
				t.Fatalf("decide on changed evidence: %v, requests %d", err, len(p.Requests()))
			}
			res, err := k.f.s.jev.Lookup(k.f.repo, fixturekit.Stream, jev.KindQuestionRouting, jev.QuestionKey("1"))
			fixturekit.Must(t, err)
			if res.Status != jev.None {
				t.Fatalf("suppressed judgment became a durable outcome: %+v", res)
			}
			p.wait = nil
			got := k.call(t, k.decide, decideQuestion)
			if incomplete {
				if got["decision"] != "manager" || len(p.Requests()) != 1 {
					t.Fatalf("incomplete evidence: %v, requests %d", got, len(p.Requests()))
				}
				return
			}
			if got["decision"] != "binding" || len(p.Requests()) != 2 || !strings.Contains(p.Requests()[1].State.(string), "Uploads never leave the device.") {
				t.Fatalf("decide on current evidence: %v, requests %d", got, len(p.Requests()))
			}
		})
	}
}

func TestManagerContestSuppliesAttemptFailuresAndCandidateRecords(t *testing.T) {
	t.Parallel()
	p := &gateJev{confidence: .97, pick: func(string, []string) string { return "review" }}
	c := newContestFixture(t, "contest-evidence")
	c.f.s.jev = gateJudge(c.f.clock.Now, p)
	c.contest(t)
	out := intakefixture.Handle(t, c.controls.decide(c.repo, c.scope), `{"kind":"contested-ruling","subject":"resume","evidence":"The reviewer ended without a verdict."}`)
	if !strings.Contains(out, `"decision":"binding"`) {
		t.Fatalf("decide: %s", out)
	}
	state := managerRequestState(t, p)
	for _, want := range []string{"Current contest", "Unit turn", "ended without", "Candidate, review or check", "candidate", "review"} {
		if !strings.Contains(state, want) {
			t.Fatalf("missing %q: %s", want, state)
		}
	}
}

func TestManagerAmendmentSuppliesBaselineProposalAndDissentSources(t *testing.T) {
	t.Parallel()
	p := &gateJev{confidence: .97}
	k := newAmendmentKit(t, p, fixturekit.ValidSpec, intakefixture.RestartPlan)
	out := intakefixture.Handle(t, k.decide, decideAmendmentInput)
	if !strings.Contains(out, `"decision":"binding"`) {
		t.Fatalf("decide: %s", out)
	}
	state := managerRequestState(t, p)
	for _, want := range []string{"Requested amendment baseline seal", "Proposed plan", intakefixture.RestartPlan, "Current amendment dissent dispositions", "Current unit state resume"} {
		if !strings.Contains(state, want) {
			t.Fatalf("missing %q: %s", want, state)
		}
	}
	c, _, err := intake.ReadAmendment(k.repo, k.stream, "1")
	fixturekit.Must(t, err)
	_, record, _ := decisionJudgment(t, k.repo, k.stream, jev.KindPlanAmendment, jev.AmendmentKey("1"))
	for _, source := range []jev.Source{{Kind: "seal", ID: seal.DocumentID, Revision: c.Request.SealRevision}, {Kind: "amendment-plan", ID: c.Plan.ID, Revision: c.Plan.Revision}} {
		if !slices.Contains(record.Sources, source) {
			t.Fatalf("missing source %+v: %+v", source, record.Sources)
		}
	}
}

func TestManagerDiscoverySuppliesItsRevisionAndCurrentUnitStates(t *testing.T) {
	t.Parallel()
	p := &gateJev{confidence: .97, pick: func(string, []string) string { return "decline" }}
	k := newDiscoveryKit(t, "discovery-evidence", p)
	out := intakefixture.Handle(t, k.decide, k.decideInput())
	if !strings.Contains(out, `"decision":"binding"`) {
		t.Fatalf("decide: %s", out)
	}
	state := managerRequestState(t, p)
	for _, want := range []string{"Discovery record", k.id, "Current unit state resume", "Current unit state dedupe", "Update the dependent fake"} {
		if !strings.Contains(state, want) {
			t.Fatalf("missing %q: %s", want, state)
		}
	}
	_, record, _ := decisionJudgment(t, k.c.repo, k.c.stream, jev.KindDiscovery, jev.DiscoveryKey(k.id))
	if !slices.Contains(record.Sources, jev.Source{Kind: "discovery", ID: k.id, Revision: 1}) {
		t.Fatalf("sources: %+v", record.Sources)
	}
}

func TestManagerAmendmentMismatchCannotSendACompleteProposal(t *testing.T) {
	t.Parallel()
	p := &gateJev{confidence: .99}
	k := newAmendmentKit(t, p, fixturekit.ValidSpec, intakefixture.RestartPlan)
	c, _, err := intake.ReadAmendment(k.repo, k.stream, "1")
	fixturekit.Must(t, err)
	putManagerEvidence(t, k.repo, k.stream, k.f.clock.Now(), c.Plan.ID, c.Plan.Path, fixturekit.ValidPlan, c.Plan.Revision+1)
	out := intakefixture.Handle(t, k.decide, decideAmendmentInput)
	if !strings.Contains(out, "decision evidence incomplete") || !strings.Contains(out, `"decision":"manager"`) || len(p.Requests()) != 0 {
		t.Fatalf("mismatched proposal: %s; requests %d", out, len(p.Requests()))
	}
}

func TestManagerRecordedAnswerPrecedesCollectionFailure(t *testing.T) {
	t.Parallel()
	for _, confidence := range []float64{.97, .4} {
		t.Run(fmt.Sprint(confidence), func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: confidence}
			k := newDecideKit(t, p, masonRole)
			first := k.call(t, k.decide, decideQuestion)
			current, doc, _, err := seal.Latest(k.f.repo, fixturekit.Stream)
			fixturekit.Must(t, err)
			current.Revision.Spec = 99
			body, err := seal.Encode(current)
			fixturekit.Must(t, err)
			putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), seal.DocumentID, seal.Path, string(body), doc.Revision+1)
			k.f.s.jev = gateJudge(k.f.now, p)
			again := k.call(t, k.decide, decideQuestion)
			if again["decision"] != first["decision"] || len(p.Requests()) != 1 {
				t.Fatalf("reuse: first %v, again %v", first, again)
			}
		})
	}
}

func TestEveryManagerSubjectRetainsOwnerRulingsAndHolds(t *testing.T) {
	t.Parallel()
	k := newDecideKit(t, &gateJev{confidence: .97}, masonRole)
	for i := range 12 {
		id := fmt.Sprintf("%d", i+2)
		h := intake.OwnerHeader(id, k.f.repo.Project(), fixturekit.Stream, "fixture", k.f.now())
		h.Schema = "osmia.trace.question"
		fixturekit.Must(t, k.f.repo.Append(context.Background(), trace.Question{Header: h, AskedBy: ownerActor, Question: "May storage leave this host?"}))
		h.ID, h.Schema = "ruling-"+id, "osmia.trace.ruling"
		fixturekit.Must(t, k.f.repo.Append(context.Background(), trace.Ruling{Header: h, QuestionID: id, QuestionRevision: 1, Decision: trace.DecisionRuling, OwnerResponse: "Ruling " + id + ": keep storage local."}))
	}
	fixturekit.Must(t, k.f.s.store.SetPause(runtime.Pause{Target: runtime.Target{Scope: "workstream", Project: k.f.repo.Project(), Workstream: fixturekit.Stream},
		Mode: "soft", Source: runtime.PauseOwner, Reason: "Wait for my storage review.", SetAt: k.f.now()}))
	for _, kind := range []jev.DecisionKind{jev.KindQuestionRouting, jev.KindContestedRuling, jev.KindObjection, jev.KindPlanAmendment, jev.KindDiscovery, jev.KindTriage} {
		sub := decisionSubject{repository: k.f.repo, stream: fixturekit.Stream, kind: kind, purpose: "Decide the collected engineering subject.",
			options: decisionOptions("within", "Choose within governing authority.", "owner", "Leave to the owner."),
			state:   func() ([]decisioncontext.Section, error) { return sealedDecisionEvidence(k.f.repo, fixturekit.Stream) }}
		in, err := k.f.s.managerDecisionEvidence(context.Background(), sub, k.manager, "I recommend publishing; this is only my assertion.")
		fixturekit.Must(t, err)
		req, _, err := jev.ComposeDecision("jev-test", jev.DecisionRequest{Kind: kind, Options: sub.options}, in)
		fixturekit.Must(t, err)
		for _, want := range []string{"Ruling 2: keep storage local.", "Ruling 13: keep storage local.", "Wait for my storage review.", "assertions, not owner authority", "only my assertion"} {
			if !strings.Contains(req.State, want) {
				t.Fatalf("%s lacks %q: %s", kind, want, req.State)
			}
		}
		if !slices.Contains(req.Sources, jev.Source{Kind: "ruling", ID: "ruling-2", Revision: 1}) {
			t.Fatalf("%s ruling provenance: %+v", kind, req.Sources)
		}
	}
}

func TestManagerObjectionSuppliesPinnedDraftAndCurrentDispositions(t *testing.T) {
	t.Parallel()
	p := &gateJev{confidence: .97}
	k := newDecideKit(t, p, masonRole)
	ctx := context.Background()
	for _, target := range []struct{ subject, value string }{{trace.FeatureSubject, intake.InShedState}, {intake.ShedSubject, "concluded-1"}} {
		state, err := k.f.repo.Workflow(fixturekit.Stream, target.subject)
		fixturekit.Must(t, err)
		h := intake.OwnerHeader("fixture-"+target.subject, k.f.repo.Project(), fixturekit.Stream, "fixture", k.f.now())
		h.Schema = "osmia.trace.transition"
		_, err = k.f.repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: target.subject, From: state.Value, To: target.value, Reason: "fixture decision point"}})
		fixturekit.Must(t, err)
	}
	member := "committee"
	record := shed.Record{Version: 1, Round: 1, Member: member, Revision: shed.Pin{Spec: 1, Plan: 1}, Objections: []shed.Objection{
		{ID: shed.ObjectionID(1, member, 1), Kind: shed.Fit, Part: "plan", Argument: "The checkpoint is already specified.", Citations: []string{"spec#1"}},
		{ID: shed.ObjectionID(1, member, 2), Kind: shed.Charter, Part: "spec", Argument: "Storage must remain local.", Citations: []string{"charter#1"}},
	}}
	body, err := shed.Encode(record)
	fixturekit.Must(t, err)
	putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), shed.DocumentID(1, member), shed.Path(1, member), string(body), 1)
	rulings := shed.Rulings{Version: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1}, Rulings: []shed.Ruling{
		{Objection: shed.ObjectionID(1, member, 2), Disposition: shed.Dismissed, Note: "The spec already requires local storage."},
	}}
	body, err = shed.EncodeRulings(rulings)
	fixturekit.Must(t, err)
	putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), shed.RulingsDocumentID(1), shed.RulingsPath(1), string(body), 1)
	entries := shed.DissentRecord([]shed.Record{record}, []shed.Rulings{rulings}, nil)
	packet := shed.Present(1, shed.Pin{Spec: 1, Plan: 1}, false, "Debate concluded.", entries)
	body, err = shed.EncodePacket(packet)
	fixturekit.Must(t, err)
	putManagerEvidence(t, k.f.repo, fixturekit.Stream, k.f.now(), shed.PacketDocumentID(1), shed.PacketPath(1), string(body), 1)
	out := intakefixture.Handle(t, k.decide, `{"kind":"objection","subject":"committee-r1-1","evidence":"The spec answers this concern."}`)
	if !strings.Contains(out, `"decision":"binding"`) {
		t.Fatalf("decide: %s", out)
	}
	state := managerRequestState(t, p)
	for _, want := range []string{"Selected objection with current disposition", "The checkpoint is already specified.", "dismissed", "The spec already requires local storage.", "Governing plan"} {
		if !strings.Contains(state, want) {
			t.Fatalf("missing %q: %s", want, state)
		}
	}
}

func TestManagerTriageSuppliesExactReviewAndOtherFindingDispositions(t *testing.T) {
	t.Parallel()
	f, stream, repo, report := deliveryFixture(t)
	ensureManagerIntent(t, repo, stream, f.clock.Now())
	report.Findings = []api.FinalFinding{
		{Severity: delivery.FindingBlocking, Finding: "Restart loses the checkpoint.", Action: "Persist it."},
		{Severity: delivery.FindingBlocking, Finding: "The acknowledgement is duplicated.", Action: "Deduplicate it."},
	}
	revision := recordFinalReview(t, f, repo, stream, report, 1)
	fixturekit.Must(t, followup.RecordTriage(context.Background(), repo, stream,
		followup.Triage{Review: 1, Finding: "finding-2", Text: "The acknowledgement is duplicated.", Outcome: followup.TriageOwner, Note: "The owner must consider the compatibility tradeoff."}, f.clock.Now()))
	p := &gateJev{confidence: .97}
	f.s.jev = gateJudge(f.clock.Now, p)
	scope := previewScope(t, repo, stream, f.s.now)
	controls := &runtimeControls{}
	controls.service.Store(f.s)
	out := intakefixture.Handle(t, controls.decide(repo, scope), `{"kind":"final-review-triage","subject":"1:finding-1","evidence":"Persisting checkpoints fulfills the approved restart requirement."}`)
	if !strings.Contains(out, `"decision":"binding"`) {
		t.Fatalf("decide: %s", out)
	}
	state := managerRequestState(t, p)
	for _, want := range []string{"Exact final review and all findings", report.Commit, "Restart loses the checkpoint.", "compatibility tradeoff", "Current finding dispositions and reasons"} {
		if !strings.Contains(state, want) {
			t.Fatalf("missing %q: %s", want, state)
		}
	}
	_, judgment, _ := decisionJudgment(t, repo, stream, jev.KindTriage, jev.FindingKey(1, "finding-1"))
	if !slices.Contains(judgment.Sources, jev.Source{Kind: "final-review", ID: delivery.FinalReportDocument, Revision: revision}) {
		t.Fatalf("review provenance: %+v", judgment.Sources)
	}
	triage := delivery.TriageToolOf(func() *delivery.Controller { return f.s.delivery() }, repo, coreadapter.Scope(scope))
	out = intakefixture.Handle(t, triage, `{"review":1,"finding":"finding-1","decision":"code","note":"Persist the checkpoint before acknowledging."}`)
	if !strings.Contains(out, `"recorded":true`) {
		t.Fatalf("triage: %s", out)
	}
}
