package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func (f *stallFixture) stallDocument(id string, revision int) trace.Header {
	return trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision, Project: f.repo.Project(), Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: stallSeeder, Cause: "fixture"}
}

func (f *stallFixture) sealWorkstream(t *testing.T, spec, planContent string) {
	t.Helper()
	if planContent == "" {
		encoded, err := plan.Encode(plan.Plan{Version: plan.Version, Units: []plan.Unit{{ID: stallUnit, Title: "Stalled unit", Task: "Build it", Acceptance: []string{"It works."}, Criteria: []string{"spec#1"}}}})
		fixturekit.Must(t, err)
		planContent = string(encoded)
	}
	sealed, err := seal.Encode(seal.Seal{Version: seal.Version, Seal: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1}, SpecHash: seal.SpecHash(spec),
		Base: seal.Base{Remote: "upstream", Branch: "main", Commit: strings.Repeat("a", 40)}, Branch: "osmia/" + string(fixturekit.Stream), Workspace: "/nonexistent/" + string(fixturekit.Stream)})
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{
		{Header: f.stallDocument(plan.SpecDocument, 1), Path: plan.SpecPath, Content: spec},
		{Header: f.stallDocument(plan.PlanDocument, 1), Path: plan.PlanPath, Content: planContent},
		{Header: f.stallDocument(seal.DocumentID, 1), Path: seal.Path, Content: string(sealed)},
	}))
}

func (f *stallFixture) finalReport(t *testing.T, report api.FinalReport) {
	t.Helper()
	existing, err := delivery.FinalReports(f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	data, err := json.Marshal(report)
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(delivery.FinalReportDocument, len(existing)+1), Path: delivery.FinalReportPath, Content: string(data) + "\n"}}))
}

func (f *stallFixture) move(t *testing.T, n int, note string) {
	t.Helper()
	data, err := json.Marshal(api.WorkstreamMove{Move: n, From: AssembledState, To: BuildingState, Note: note, By: "the manager"})
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(lifecycle.WorkstreamMoveDocument(n), 1), Path: lifecycle.WorkstreamMovePath(n), Content: string(data) + "\n"}}))
}

func (f *stallFixture) stalledWorkstream(t *testing.T) router.Exit {
	t.Helper()
	f.transition(t, "stall-seed-assembled", trace.FeatureSubject, BuildingState, AssembledState, "", stallSeeder, fixturekit.DemoStart)
	f.clock.QuietFor(3 * time.Hour)
	exit, ok := f.confirm(t, f.watch("45m"))[intake.TriggerStalled]
	if !ok {
		t.Fatal("the watchdog raised no stalled exit for the workstream")
	}
	for _, key := range []string{"minutes_quiet", "last_progress", "last_progress_was", "operations_without_result"} {
		if _, ok := exit.Evidence.Facts[key]; !ok {
			t.Fatalf("the watchdog lacks %q: %+v", key, exit.Evidence.Facts)
		}
	}
	if exit.Evidence.Facts["operations_without_result"] != 0 {
		t.Fatalf("watchdog operations: %+v", exit.Evidence.Facts)
	}
	return exit
}

func (f *stallFixture) askStalledWorkstream(t *testing.T, exit router.Exit) string {
	t.Helper()
	res, err := f.s.RouteExit(context.Background(), exit)
	fixturekit.Must(t, err)
	asked := f.jev.TransitionRequests()
	if !res.Committed || res.Outcome == router.OutcomeFallback || len(asked) != 1 {
		t.Fatalf("stalled route: %+v; requests %d", res, len(asked))
	}
	docs, err := trace.Read[trace.Document](f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	var record jev.Record
	for _, d := range docs {
		if d.ID == res.Judgment {
			fixturekit.Must(t, json.Unmarshal([]byte(d.Content), &record))
		}
	}
	body, err := asked[0].Body(record.Model)
	fixturekit.Must(t, err)
	if len(body) > jev.MaxDecisionBytes || len(body) > 64<<10 || record.RequestBytes != len(body) || !bytes.Equal(record.Request, body) || record.Version != jev.TransitionVersion {
		t.Fatalf("request retention: sent %d, recorded %d, retained %d, version %d", len(body), record.RequestBytes, len(record.Request), record.Version)
	}
	t.Logf("Serialized transition request: %d bytes; full body retained with %d sources", len(body), len(record.Sources))
	var retained struct {
		State struct {
			Context string `json:"context"`
		} `json:"state"`
	}
	fixturekit.Must(t, json.Unmarshal(record.Request, &retained))
	for _, source := range []jev.Source{
		{Kind: "handed", ID: intake.HandedDocument, Revision: 1},
		{Kind: "spec", ID: plan.SpecDocument, Revision: 1},
		{Kind: "plan", ID: plan.PlanDocument, Revision: 1},
	} {
		if !slices.Contains(record.Sources, source) {
			t.Fatalf("missing supplied source %+v: %+v", source, record.Sources)
		}
	}
	for _, id := range []string{intake.HandedDocument, plan.SpecDocument, plan.PlanDocument} {
		found := false
		for _, d := range docs {
			if d.ID == id && d.Revision == 1 {
				found = true
				requireStalledIn(t, retained.State.Context, d.Content)
				if id == intake.HandedDocument && (d.Actor != ownerActor || !d.At.Equal(fixturekit.DemoStart)) {
					t.Fatalf("owner intent attribution: %+v", d.Header)
				}
			}
		}
		if !found {
			t.Fatalf("missing source document %s", id)
		}
	}
	requireStalledIn(t, retained.State.Context, "Legacy intake baseline", "Independent of the proposed spec and plan", "This handed intake is the authoritative baseline", "Governing routing spec", "Governing routing plan", "Keep uploads resumable and preserve the widget protocol.")
	return retained.State.Context + "\n" + string(record.Request)
}

func (f *stallFixture) requireStalledFallback(t *testing.T, exit router.Exit, diagnostics ...string) {
	t.Helper()
	before, err := f.repo.RawWorkflow(fixturekit.Stream, exit.Subject)
	fixturekit.Must(t, err)
	res, err := f.s.RouteExit(context.Background(), exit)
	fixturekit.Must(t, err)
	after, err := f.repo.RawWorkflow(fixturekit.Stream, exit.Subject)
	fixturekit.Must(t, err)
	if !res.Committed || res.Target != intake.TargetWait || res.Target != exit.Default || res.Outcome != router.OutcomeFallback || res.Rule != "fallback:incomplete-evidence" || before.Value != after.Value || before.Version != after.Version || len(f.jev.TransitionRequests()) != 0 {
		t.Fatalf("unsafe incomplete route: %+v; before %+v, after %+v, requests %d", res, before, after, len(f.jev.TransitionRequests()))
	}
	var records []router.Record
	for _, r := range routeRecordsOf(t, f.repo, fixturekit.Stream) {
		if r.Occurrence == router.OccurrenceKey(exit) {
			records = append(records, r)
		}
	}
	if len(records) != 1 || records[0].State != router.StateCommitted || records[0].Rule != res.Rule || records[0].Reason != res.Reason || records[0].Target != exit.Default {
		t.Fatalf("fallback journal: %+v; result %+v", records, res)
	}
	requireStalledIn(t, records[0].Reason, append([]string{"decision evidence incomplete"}, diagnostics...)...)
}

func requireStalledIn(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("the request lacks %q", want)
		}
	}
}

func requireStalledNotIn(t *testing.T, text string, unwanted ...string) {
	t.Helper()
	for _, bad := range unwanted {
		if strings.Contains(text, bad) {
			t.Errorf("the request carries %q", bad)
		}
	}
}

func TestAStalledWorkstreamExitCarriesTheApprovedIntentForJev(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	f.sealWorkstream(t, "# Spec\n\n## Intent\n\nSTALLED-INTENT keeps uploads resumable.\n\n```go\nfunc codeInIntent() {}\n```\n\n## Intended behaviour\n\nNOT-THE-INTENT\n\n## Acceptance criteria\n\n1. OUTCOME-ONE resumes uploads.\n2. OUTCOME-TWO speaks the widget protocol.\n", "")
	f.finalReport(t, api.FinalReport{Review: 7, Outcome: delivery.FinalReviewed, Findings: []api.FinalFinding{
		{Severity: delivery.FindingAdvisory, Finding: "ADVISORY-FINDING reads oddly."},
		{Severity: delivery.FindingBlocking, Criteria: []string{"spec#2"}, Finding: "BLOCKING-FINDING leaves a gap.", Action: "Close the gap."},
	}})
	f.move(t, 1, "EARLIER-MOVE-NOTE")

	exit := f.stalledWorkstream(t)
	requireStalledIn(t, exit.Evidence.Intent, "STALLED-INTENT", "codeInIntent")
	requireStalledNotIn(t, exit.Evidence.Intent, "NOT-THE-INTENT", "## Intended behaviour")
	text := f.askStalledWorkstream(t, exit)
	requireStalledIn(t, text,
		"STALLED-INTENT", "OUTCOME-ONE", "OUTCOME-TWO", `"acceptance_outcomes":2`,
		"BLOCKING-FINDING", "ADVISORY-FINDING", "Close the gap.", `"findings":2`, `"blocking_findings":1`, "findings of final review 7",
		"EARLIER-MOVE-NOTE", `"earlier_moves":1`,
		`"minutes_quiet":`, `"last_progress":`, `"last_progress_was":`, `"operations_without_result":0`,
	)
	requireStalledNotIn(t, text, "sealed spec and plan are what the owner approved")
	requireStalledIn(t, text, "NOT-THE-INTENT", "codeInIntent")
	if strings.Index(text, "BLOCKING-FINDING") > strings.Index(text, "ADVISORY-FINDING") {
		t.Fatal("the advisory finding came before the blocking one")
	}
}

func TestAStalledWorkstreamExitWithMissingRecordsKeepsTheDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unreadable bool
	}{
		{name: "never sealed"},
		{name: "plan that cannot be read", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStallFixture(t, "", nil)
			var exit router.Exit
			if tc.unreadable {
				f.sealWorkstream(t, "# Spec\n\n## Intent\n\nSTALLED-INTENT.\n\n## Acceptance criteria\n\n1. OUTCOME-ONE.\n", "this is not a plan")
				f.transition(t, "stall-seed-assembled", trace.FeatureSubject, BuildingState, AssembledState, "", stallSeeder, fixturekit.DemoStart)
				feature, err := f.repo.Workflow(fixturekit.Stream, trace.FeatureSubject)
				fixturekit.Must(t, err)
				exit = f.s.lifecycle().StalledExit(f.repo, fixturekit.Stream, feature, lifecycle.StalledInput{Cause: "stalled-test", Actor: stallActor, Notice: "quiet", Reason: "stalled"})
			} else {
				exit = f.stalledWorkstream(t)
			}
			var missing, empty bool
			for _, e := range exit.Evidence.Records {
				if e.Kind == "final review findings" {
					empty = e.Availability == decisioncontext.Empty
					requireStalledIn(t, e.Text, "No final review has read the workstream")
				}
				if e.Availability == decisioncontext.Missing {
					missing = true
					if tc.unreadable {
						requireStalledIn(t, e.Text, "plan.json revision 1", "cannot be read")
					} else {
						requireStalledIn(t, e.Text, "has no sealed spec or plan")
					}
				}
			}
			if !missing || !empty {
				t.Fatalf("missing governing evidence and known-empty review: %+v", exit.Evidence)
			}
			if tc.unreadable {
				requireStalledIn(t, exit.Evidence.Intent, "STALLED-INTENT")
				if exit.Evidence.Facts["acceptance_outcomes"] != 1 {
					t.Fatalf("acceptance counts: %+v", exit.Evidence.Facts)
				}
				f.requireStalledFallback(t, exit, "Collect the record at the applicable revision", "sealed plan", "plan.json revision 1", "cannot be read")
			} else {
				requireStalledIn(t, exit.Evidence.Intent, "missing from the records")
				f.requireStalledFallback(t, exit, "Collect the record at the applicable revision", "Governing seal", "Governing routing spec", "Governing routing plan", "missing")
			}
		})
	}
}

func TestAnUnreadableRequiredPlanLeavesTheStallScanIncomplete(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	f.sealWorkstream(t, "# Spec\n", "this is not a plan")
	f.clock.QuietFor(3 * time.Hour)
	w := f.watch("45m")
	for range 2 {
		f.clock.Advance(time.Minute)
		if err := w.Pass(context.Background()); err == nil {
			t.Fatal("invalid plan was treated as a complete scan")
		}
	}
	if len(f.log.occurrences()) != 0 {
		t.Fatal("incomplete plan read raised an exit")
	}
}

func TestAStalledWorkstreamWithoutOwnerIntentKeepsTheDefault(t *testing.T) {
	t.Parallel()
	f := newStallFixtureWithIntent(t, "", nil, false)
	f.sealWorkstream(t, "# Spec\n\n## Intent\n\nKeep uploads resumable.\n\n## Acceptance criteria\n\n1. Uploads resume.\n", "")
	exit := f.stalledWorkstream(t)
	requireStalledIn(t, exit.Evidence.Intent, "Keep uploads resumable.")
	sections, err := f.s.transitionEvidence(context.Background(), exit)
	fixturekit.Must(t, err)
	missingIntent, governing := false, 0
	for _, section := range sections {
		if section.Source.Kind == "handed" {
			missingIntent = section.Required && section.Availability == decisioncontext.Missing && section.Content == ""
			requireStalledIn(t, section.Detail, "No immutable handed brief or authoritative legacy handed intake", "A draft or recommendation cannot substitute")
		} else if section.Source.Kind == "spec" || section.Source.Kind == "plan" {
			if section.Availability != decisioncontext.Available || section.Source.Revision != 1 {
				t.Fatalf("governing source: %+v", section)
			}
			governing++
		}
	}
	if !missingIntent || governing != 2 {
		t.Fatalf("owner intent absence and governing records: %+v", sections)
	}
	f.requireStalledFallback(t, exit, "Owner intent baseline", "No immutable handed brief or authoritative legacy handed intake", "A draft or recommendation cannot substitute", "Collect the record at the applicable revision")
}

func TestAStalledWorkstreamExitWithTruncatedRequiredRecordsKeepsTheDefault(t *testing.T) {
	t.Parallel()
	const code = "CODE-MARKER-FUNC"
	long := func(word string, n int) string { return strings.Repeat(word+" ", n) }
	f := newStallFixture(t, "", nil)
	var criteria []string
	for i := 1; i <= 300; i++ {
		criteria = append(criteria, fmt.Sprintf("%d. OUTCOME-%d %s\n```\n%s()\n```", i, i, long("outcome", 120), code))
	}
	f.sealWorkstream(t, "# Spec\n\n## Intent\n\n```go\n"+code+"()\n```\n\n"+long("INTENT", 3000)+"\n\n## Acceptance criteria\n\n"+strings.Join(criteria, "\n")+"\n", "")
	var findings []api.FinalFinding
	for i := 0; i < 400; i++ {
		findings = append(findings, api.FinalFinding{Severity: delivery.FindingAdvisory, Finding: fmt.Sprintf("FINDING-%d\n```\n%s()\n```\n%s", i, code, long("finding", 300))})
	}
	findings = append(findings, api.FinalFinding{Severity: delivery.FindingBlocking, Finding: "BLOCKING-LAST"})
	f.finalReport(t, api.FinalReport{Review: 7, Outcome: delivery.FinalReviewed, Findings: findings})
	for i := 1; i <= 40; i++ {
		f.move(t, i, fmt.Sprintf("MOVE-%d %s", i, long("note", 300)))
	}

	exit := f.stalledWorkstream(t)
	for key, want := range map[string]int{"acceptance_outcomes": 300, "acceptance_shown": 16, "findings": 401, "findings_shown": 17, "blocking_findings": 1, "earlier_moves": 40, "earlier_moves_shown": 10} {
		if exit.Evidence.Facts[key] != want {
			t.Errorf("%s = %v, want %d", key, exit.Evidence.Facts[key], want)
		}
	}
	var evidence strings.Builder
	truncated := map[string]bool{}
	for _, e := range exit.Evidence.Records {
		evidence.WriteString(e.Text + "\n" + e.Detail + "\n")
		if e.Availability == decisioncontext.Truncated {
			truncated[e.Kind] = true
		}
	}
	text := evidence.String()
	requireStalledIn(t, text, "BLOCKING-LAST", "MOVE-40", "30 oldest", "16 of 300", "17 of 401", "shortened to 600 bytes", "16 shortened", "Earlier move constraints are unavailable", "move note exceeds the collector line limit")
	requireStalledNotIn(t, text, "MOVE-1 ")
	if strings.Index(text, "BLOCKING-LAST") > strings.Index(text, "FINDING-0") {
		t.Fatal("the late blocking finding was not shown before advisory findings")
	}
	for _, kind := range []string{"sealed acceptance", "final review findings", "earlier moves", "earlier move"} {
		if !truncated[kind] {
			t.Fatalf("required %s not marked truncated: %+v", kind, exit.Evidence.Records)
		}
	}
	f.requireStalledFallback(t, exit, "Collect complete decision-critical evidence", "truncated", "sealed acceptance", "final review findings", "Earlier move constraints are unavailable", "shortened")
}

func TestAStalledWorkstreamRequestRetainsLateFencedConstraintsAndFullSources(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	constraint := "Publication requires the owner's explicit approval; retain the resumable upload protocol."
	spec := "# Spec\n\n## Intent\n\nKeep uploads resumable.\n\n## Constraints\n\n" + strings.Repeat("Protocol detail remains applicable. ", 450) + "\n```text\n" + constraint + "\n```\n\n## Acceptance criteria\n\n1. Uploads resume.\n"
	f.sealWorkstream(t, spec, "")
	exit := f.stalledWorkstream(t)
	text := f.askStalledWorkstream(t, exit)
	requireStalledIn(t, text, spec, "```text\n"+constraint+"\n```", `Record: "handed" "handed" revision 1`, `Record: "spec" "spec" revision 1`, `Record: "plan" "plan" revision 1`)
}

func TestAStalledUnitExitDoesNotCarryTheWorkstreamSummary(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	f.sealWorkstream(t, "# Spec\n\n## Intent\n\nSTALLED-INTENT.\n\n## Acceptance criteria\n\n1. OUTCOME-ONE.\n", "")
	f.clock.QuietFor(3 * time.Hour)
	exit, ok := f.confirm(t, f.watch("45m"))[execution.TriggerStalled]
	if !ok {
		t.Fatal("the watchdog raised no stalled exit for the unit")
	}
	if strings.Contains(exit.Evidence.Intent, "STALLED-INTENT") || strings.Contains(exit.Evidence.Intent, "sealed spec and plan are what the owner approved") {
		t.Fatalf("the unit's intent is %q", exit.Evidence.Intent)
	}
	for _, r := range exit.Evidence.Records {
		if r.Kind == "sealed acceptance" || r.Kind == "final review findings" || r.Kind == "earlier move" {
			t.Fatalf("the unit exit carries the workstream summary: %+v", r)
		}
	}
	for _, key := range []string{"minutes_quiet", "last_progress", "operations_without_result"} {
		if _, ok := exit.Evidence.Facts[key]; !ok {
			t.Fatalf("the unit exit lacks the watchdog fact %q", key)
		}
	}
	if _, ok := exit.Evidence.Facts["acceptance_outcomes"]; ok {
		t.Fatal("the unit exit carries the workstream's counts")
	}
}
