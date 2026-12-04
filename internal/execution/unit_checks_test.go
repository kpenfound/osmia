package execution

import (
	context "context"
	"crypto/sha256"
	json "encoding/json"
	errors "errors"
	fmt "fmt"
	os "os"
	filepath "path/filepath"
	slices "slices"
	strings "strings"
	testing "testing"
	time "time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"

	jevtest "github.com/kpenfound/agentcore/jev/jevtest"
	systemone "github.com/kpenfound/agentcore/jev/systemone"
	checkrun "github.com/kpenfound/osmia/internal/checks"
	checkselect "github.com/kpenfound/osmia/internal/checkselect"
	config "github.com/kpenfound/osmia/internal/config"
	jev "github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/projectstore"
	intakefixture "github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	trace "github.com/kpenfound/osmia/internal/trace"
)

func runChecks(t *testing.T, s *Controller, repository *trace.Repository, stream config.WorkstreamID) {
	t.Helper()
	intakefixture.RunChecks(t, repository, stream, &checkers{masons: s.Units(repository)}, CheckAction, func(op coreadapter.Operation, r coreadapter.Reconciler) (coreadapter.OperationResult, error) {
		return attemptOperation(t, s, repository, stream, op, r)
	})
}

func newChecksFixture(t *testing.T, key string, checks ReviewChecks) (*buildFixture, config.WorkstreamID, *trace.Repository) {
	t.Helper()
	f := newBuildFixture(t, key)
	f.s.Checks = checks
	seedChecking(t, f, f.repository, stream, "resume", resumeReport)
	return f, stream, f.repository
}

func useJevProvider(s *Controller, p *jevtest.Provider) {
	s.Jev = intakefixture.CheckJudge(s.Now, p)
}

var unitState = intakefixture.UnitState

func onlyRun(t *testing.T, repository *trace.Repository, stream config.WorkstreamID) UnitCheckRun {
	t.Helper()
	return intakefixture.OnlyRun(t, repository, stream, CheckRuns)
}

func currentReport(t *testing.T, repository *trace.Repository, stream config.WorkstreamID, unit string) UnitReport {
	t.Helper()
	return intakefixture.CurrentReport[UnitReport](t, repository, stream, unit, ReportDocument)
}

func reviewTurn(t *testing.T, f *buildFixture, repository *trace.Repository, stream config.WorkstreamID) trace.TurnRequest {
	t.Helper()
	r := &reviewers{masons: f.controller()}
	must(t, r.Pass(context.Background()))
	th, err := repository.Thread(stream, reviewerAgent("resume"))
	must(t, err)
	if len(th.Turns) == 0 {
		t.Fatal("no review turn was queued")
	}
	return th.Turns[len(th.Turns)-1].Request
}

func TestPassingChecksHandTheirResultToReview(t *testing.T) {
	t.Parallel()
	checks := &fakeChecks{Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, "checks-pass", checks)
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
	report := currentReport(t, repository, stream, "resume")
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksPassed || run.Candidate != report.Candidate || run.Base != report.Base || run.Report != 1 || run.Selection == nil || run.Selection.Mode != checkrun.SelectionFull || run.Selection.Reason != string(jev.ReasonUnconfigured) || run.Selection.Listed != nil || run.Selection.Covered != nil || !slices.Equal(run.Command, []string{"dagger", "check", "--progress=report", "--parallel", "4"}) || run.Output != "CHECKS  ✔ 2 passed\n" {
		t.Fatalf("check run %+v", run)
	}

	if ran := checks.Runs(); len(ran) != 1 || ran[0] != nil || checks.Files[0] != "package trace\n" {
		t.Fatalf("checks ran %q on %q", ran, checks.Files)
	}
	if _, err := os.Stat(checks.Dirs[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("check export was kept: %v", err)
	}
	docs, err := trace.Read[trace.Document](repository, stream)
	must(t, err)
	if slices.ContainsFunc(docs, func(d trace.Document) bool {
		var record struct {
			Task string `json:"task"`
		}
		return strings.HasPrefix(d.Path, "judgments/") && (json.Unmarshal([]byte(d.Content), &record) != nil || record.Task != jev.TransitionTask)
	}) {
		t.Fatal("a judgment was recorded with Jev unconfigured")
	}
	transitions, err := trace.Read[trace.Transition](repository, stream)
	must(t, err)
	i := slices.IndexFunc(transitions, func(tr trace.Transition) bool {
		return tr.Subject == trace.UnitSubject("resume") && tr.To == UnitReviewing
	})
	if i < 0 || transitions[i].From != UnitChecking || transitions[i].Actor != ChecksActor || transitions[i].Cause != CheckDocumentID("resume", 1) || !strings.HasPrefix(transitions[i].ID, trace.UnitSubject("resume")+"-reviewing-checks-1-") {
		t.Fatalf("move to review %+v", transitions)
	}

	req := reviewTurn(t, f, repository, stream)
	if !strings.Contains(req.Prompt, "Check run 1 passed: every check ran: Jev did not select them (unconfigured: OSMIA_TEST_JEV_KEY is not set).") || !strings.Contains(req.Prompt, run.Output) || !strings.Contains(req.Prompt, run.OutputPath) {
		t.Fatalf("review prompt lacks the check run:\n%s", req.Prompt)
	}
}

func TestFlakyChecksCountAsPassingAndAreNoted(t *testing.T) {
	t.Parallel()
	const link = "dag://go/packages/tests/test?go-test=TestFlaky"
	output := failedReport(link) + "CHECKS  ✔ 1 passed\n✔ " + link + " 1.0s OK\n"
	checks := &fakeChecks{Outcomes: []checkOutcome{{Result: checkrun.CheckResult{Output: output, Flaky: []string{link}}}}}
	f, stream, repository := newChecksFixture(t, "checks-flaky", checks)
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksPassed || len(run.Failed) != 0 || !slices.Equal(run.Flaky, []string{link}) || !strings.Contains(run.Output, "[passed on rerun]") || !strings.Contains(run.Output, "wrong chunk") {
		t.Fatalf("check run %+v", run)
	}
	transitions, err := trace.Read[trace.Transition](repository, stream)
	must(t, err)
	if !slices.ContainsFunc(transitions, func(tr trace.Transition) bool {
		return tr.To == UnitReviewing && strings.Contains(tr.Reason, checkrun.DescribeFlaky([]string{link}))
	}) {
		t.Fatalf("the move to review does not note the flake: %+v", transitions)
	}
	if req := reviewTurn(t, f, repository, stream); !strings.Contains(req.Prompt, checkrun.DescribeFlaky([]string{link})) {
		t.Fatalf("review prompt lacks the flake:\n%s", req.Prompt)
	}
}

func TestFailedChecksNoteTheFlakyChecksBesideThem(t *testing.T) {
	t.Parallel()
	const flaky, failed = "dag://flaky", "dag://failed"
	output := "CHECKS  ✘ 2 failed\n✘ " + flaky + " 1s ERROR\n✘ " + failed + " 1s ERROR\nCHECKS  ✘ 1 failed  ✔ 1 passed\n✘ " + failed + " 1s ERROR\n✔ " + flaky + " 1s OK\n"
	checks := &fakeChecks{Outcomes: []checkOutcome{{Result: checkrun.CheckResult{ExitCode: 1, Output: output, Flaky: []string{flaky}}}}}
	f, stream, repository := newChecksFixture(t, "checks-flaky-failed", checks)
	runChecks(t, f.s, repository, stream)
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksFailed || !slices.Equal(run.Failed, []string{failed}) || !slices.Equal(run.Flaky, []string{flaky}) {
		t.Fatalf("check run %+v", run)
	}
	transitions, err := trace.Read[trace.Transition](repository, stream)
	must(t, err)
	if !slices.ContainsFunc(transitions, func(tr trace.Transition) bool {
		return tr.To == UnitImplementing && strings.Contains(tr.Reason, checkrun.DescribeFlaky([]string{flaky}))
	}) {
		t.Fatalf("the send-back does not note the flake: %+v", transitions)
	}
	if verdict := checkVerdict(run); len(verdict.Findings) != 1 || !strings.Contains(verdict.Findings[0].Action, failed) {
		t.Fatalf("the send-back asks for the failed check alone: %+v", verdict)
	}
}

func TestChecksRunEveryCheckWhenDaggerRefusesTheLinksJevSelects(t *testing.T) {
	t.Parallel()
	links := []string{"dag+check://release/version-round-trip", "dag+check://go/packages/tests/test?go-package=internal/web"}
	const message = "no checks matched pattern \"dag+check://release/version-round-trip\""
	checks := &fakeChecks{Links: links, Outcomes: []checkOutcome{
		{Result: checkrun.CheckResult{ExitCode: 1, Output: "Error: " + message + "\n", Refusal: message}},
		{Result: checkrun.CheckResult{Output: "CHECKS  ✔ 2 passed\n"}},
	}}
	f, stream, repository := newChecksFixture(t, "checks-refused", checks)
	p := &jevtest.Provider{Results: []jevtest.Result{{Response: systemone.Response{Model: "jev-1.13.0", Answers: map[string]systemone.Answer{
		"check-0": jevtest.Noul(0.92), "check-1": jevtest.Noul(0.92)}}}}}
	useJevProvider(f.s, p)
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
	if ran := checks.Runs(); len(ran) != 2 || len(ran[0]) != 2 || ran[1] != nil {
		t.Fatalf("checks ran %q", ran)
	}
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksPassed || run.Selection.Mode != checkrun.SelectionFull || run.Selection.Reason != checkrun.SelectionRefused || run.Selection.Detail != message || run.Selection.Judgment == "" {
		t.Fatalf("check run %+v, selection %+v", run, run.Selection)
	}
	if !slices.Equal(run.Command, checkrun.Command(nil)) {
		t.Fatalf("command %q", run.Command)
	}
	c := &checkers{masons: f.controller()}
	var start UnitCheckSelection
	ops, err := checkOperations(repository, stream)
	must(t, err)
	if len(ops) != 1 {
		t.Fatalf("operations %+v", ops)
	}
	docs, err := trace.Read[trace.Document](c.repository, stream)
	must(t, err)
	for _, d := range docs {
		if d.Path == CheckSelectionPath("resume", run.Run) {
			must(t, json.Unmarshal([]byte(d.Content), &start))
		}
	}
	if start.Selection.Mode != checkrun.SelectionSelected || len(start.Selection.Links) != 2 {
		t.Fatalf("start evidence %+v", start)
	}
	if req := reviewTurn(t, f, repository, stream); !strings.Contains(req.Prompt, "every check ran: Dagger refused the links Jev selected") {
		t.Fatalf("review prompt lacks the refusal:\n%s", req.Prompt)
	}
}

func TestChecksRunTheLinksJevSelects(t *testing.T) {
	t.Parallel()
	links := []string{
		"dag+check://release/version-round-trip",
		"dag+check://go/packages/tests/test?go-package=internal/web&go-test=TestPage",
		"dag+check://go/packages/tests/test?go-package=internal/trace&go-test=TestBuilt",
		"dag+check://go/packages/tests/test?go-package=internal/trace&go-test=TestChunks",
	}
	checks := &fakeChecks{Links: links, Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, "checks-jev", checks)
	p := &jevtest.Provider{Results: []jevtest.Result{{Response: systemone.Response{Model: "jev-1.13.0", Answers: map[string]systemone.Answer{
		"check-0": jevtest.Noul(0.92), "check-1": jevtest.Noul(0.55), "check-2": jevtest.Noul(0.45), "check-3": jevtest.Noul(0.02)}}}}}
	useJevProvider(f.s, p)
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
	selected := []string{links[2], links[3]}
	if ran := checks.Runs(); len(ran) != 1 || !slices.Equal(ran[0], selected) {
		t.Fatalf("checks ran %q, want %q", ran, selected)
	}
	run := onlyRun(t, repository, stream)
	if run.Selection.Mode != checkrun.SelectionSelected || !slices.Equal(run.Selection.Links, selected) || run.Selection.Candidates != 4 || run.Selection.Listed == nil || *run.Selection.Listed != len(links) || run.Selection.Judgment == "" || !slices.Equal(run.Command, []string{"dagger", "check", "--progress=report", "--parallel", "4", selected[0] + "&go-test=TestChunks"}) {
		t.Fatalf("check run %+v", run)
	}
	if c := run.Selection.Covered; c == nil || *c != len(selected) {
		t.Fatalf("covered count %v, want the %d checks the selection runs", c, len(selected))
	}
	requests := p.Requests()
	if len(requests) != 1 || len(requests[0].Questions) != 4 || !strings.Contains(fmt.Sprint(requests[0].Questions["check-0"].Instructions), links[2]) {
		t.Fatalf("Jev requests %+v", requests)
	}
	state, _ := requests[0].State.(map[string]any)
	if files, _ := state["changed_files"].(string); !strings.Contains(files, masonWrote) || state["diff"] == nil {
		t.Fatalf("judgment state %+v", state)
	}
	if req := reviewTurn(t, f, repository, stream); !strings.Contains(req.Prompt, "Jev selected 2 of 4 check links for the changed files in judgment "+run.Selection.Judgment) {
		t.Fatalf("review prompt lacks the selection:\n%s", req.Prompt)
	}

	c := &checkers{masons: f.controller()}
	ops, err := checkOperations(repository, stream)
	must(t, err)
	g, err := NewUnitWorkspaces(f.cfg, repository).Of(stream)
	must(t, err)
	diff, err := g.Diff(context.Background(), run.Base, run.Candidate)
	must(t, err)
	again := c.selectChecks(context.Background(), ops[0].input, t.TempDir(), diff, checks)
	if again.Mode != checkrun.SelectionSelected || !slices.Equal(again.Links, selected) || again.Judgment != run.Selection.Judgment || len(p.Requests()) != 1 {
		t.Fatalf("the recorded selection was not reused: %+v after %d requests", again, len(p.Requests()))
	}
}

func TestChecksApplyTheConfiguredThreshold(t *testing.T) {
	t.Parallel()
	links := []string{
		"dag+check://go/packages/tests/test?go-package=internal/trace&go-test=TestBuilt",
		"dag+check://go/packages/tests/test?go-package=internal/trace&go-test=TestChunks",
		"dag+check://release/version-round-trip",
	}
	checks := &fakeChecks{Links: links, Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, "checks-threshold", checks)
	p := &jevtest.Provider{Results: []jevtest.Result{{Response: systemone.Response{Model: "jev-1.13.0", Answers: map[string]systemone.Answer{
		"check-0": jevtest.Noul(0.92), "check-1": jevtest.Noul(0.55), "check-2": jevtest.Noul(0.02)}}}}}
	settings := config.Jev{URL: config.DefaultJevURL, Model: "jev-test", APIKeyEnv: "OSMIA_TEST_JEV_KEY", Timeout: "1s", CheckThreshold: 0.9}
	f.s.Jev = &jev.Judge{Config: func() config.Jev { return settings }, Provider: p.Factory(), Getenv: func(string) string { return "key" }, Now: f.s.Now}

	runChecks(t, f.s, repository, stream)
	run := onlyRun(t, repository, stream)
	if run.Selection.Mode != checkrun.SelectionSelected || !slices.Equal(run.Selection.Links, links[:1]) {
		t.Fatalf("selection at 0.9: %+v", run.Selection)
	}

	c := &checkers{masons: f.controller()}
	ops, err := checkOperations(repository, stream)
	must(t, err)
	g, err := NewUnitWorkspaces(f.cfg, repository).Of(stream)
	must(t, err)
	diff, err := g.Diff(context.Background(), run.Base, run.Candidate)
	must(t, err)
	selectAt := func(threshold float64) api.CheckSelection {
		settings.CheckThreshold = threshold
		return c.selectChecks(context.Background(), ops[0].input, t.TempDir(), diff, checks)
	}

	lower := selectAt(0.5)
	if lower.Mode != checkrun.SelectionSelected || !slices.Equal(lower.Links, links[:2]) || lower.Judgment == run.Selection.Judgment || len(p.Requests()) != 2 {
		t.Fatalf("selection at 0.5: %+v after %d requests", lower, len(p.Requests()))
	}
	above := selectAt(0.99)
	if above.Mode != checkrun.SelectionFull || above.Reason != string(jev.ReasonDeclined) || !strings.Contains(above.Detail, "probability 0.99") || len(above.Links) != 0 || len(p.Requests()) != 3 {
		t.Fatalf("selection at 0.99: %+v after %d requests", above, len(p.Requests()))
	}
	again := selectAt(0.9)
	if again.Mode != checkrun.SelectionSelected || !slices.Equal(again.Links, links[:1]) || again.Judgment != run.Selection.Judgment || len(p.Requests()) != 3 {
		t.Fatalf("selection back at 0.9: %+v after %d requests", again, len(p.Requests()))
	}
}

func TestChecksFallBackToEveryCheck(t *testing.T) {
	t.Parallel()
	many := make([]string, checkselect.MaxQuestions+1)
	for i := range many {
		many[i] = fmt.Sprintf("dag+check://module-%03d/check", i)
	}
	link := "dag+check://go/packages/tests/test?go-package=internal/trace"
	for _, c := range []struct {
		name   string
		checks *fakeChecks
		result jevtest.Result
		reason string
		asked  bool
	}{
		{"rate limited", &fakeChecks{Links: []string{link, "dag+check://release/version"}}, jevtest.Result{Err: &systemone.Error{Kind: systemone.KindRateLimited, Message: "slow down"}}, string(jev.ReasonRateLimited), true},
		{"no check likely", &fakeChecks{Links: []string{link, "dag+check://release/version"}}, jevtest.Result{Response: systemone.Response{Model: "jev-1.13.0", Answers: map[string]systemone.Answer{"check-0": jevtest.Noul(0.1), "check-1": jevtest.Noul(0.05)}}}, string(jev.ReasonDeclined), true},
		{"timeout", &fakeChecks{Links: []string{link}}, jevtest.Result{Err: &systemone.Error{Kind: systemone.KindTimeout, Message: "deadline"}}, string(jev.ReasonTimeout), true},
		{"unusable", &fakeChecks{Links: []string{link}}, jevtest.Result{Err: &systemone.Error{Kind: systemone.KindMalformed, Message: "invalid answers"}}, string(jev.ReasonUnusable), true},
		{"no scored candidates", &fakeChecks{Links: []string{link}}, jevtest.Result{Response: systemone.Response{Model: "jev-test"}}, string(jev.ReasonDeclined), true},
		{"no checks", &fakeChecks{}, jevtest.Result{}, checkrun.SelectionNoChecks, false},
		{"unlisted", &fakeChecks{ListErr: errors.New("engine unreachable")}, jevtest.Result{}, checkrun.SelectionUnlisted, false},
		{"too many checks", &fakeChecks{Links: many}, jevtest.Result{}, checkrun.SelectionTooMany, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.checks.Outcomes = passing()
			f, stream, repository := newChecksFixture(t, "fallback", c.checks)
			p := &jevtest.Provider{Results: []jevtest.Result{c.result}}
			useJevProvider(f.s, p)
			if c.name != "no check likely" {
				configured := f.s.Jev.Config()
				configured.CheckFallbackPicks = 2
				f.s.Jev.Config = func() config.Jev { return configured }
			}
			runChecks(t, f.s, repository, stream)
			if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
				t.Fatalf("unit is %s, want reviewing", got)
			}
			run := onlyRun(t, repository, stream)
			if ran := c.checks.Runs(); len(ran) != 1 || ran[0] != nil || run.Selection.Mode != checkrun.SelectionFull || run.Selection.Reason != c.reason {
				t.Fatalf("checks ran %q with selection %+v, want every check for %s", ran, run.Selection, c.reason)
			}
			if c.checks.ListErr != nil {
				if run.Selection.Listed != nil || run.Selection.Total != nil {
					t.Fatalf("failed listing has a total: %+v", run.Selection)
				}
			} else if run.Selection.Listed == nil || *run.Selection.Listed != len(c.checks.Links) || run.Selection.Total == nil || *run.Selection.Total != checkselect.Leaves(c.checks.Links) {
				t.Fatalf("fallback lost listed total: %+v", run.Selection)
			}
			if asked := len(p.Requests()) > 0; asked != c.asked {
				t.Fatalf("Jev asked: %t, want %t", asked, c.asked)
			}
		})
	}
}

func TestFailedChecksReturnTheUnitToItsMason(t *testing.T) {
	t.Parallel()
	failing := "dag://go/packages/tests/test?go-package=internal/trace"
	rawOutput := failedReport(failing) + "✔ dag://passing 1s OK\n" + strings.Repeat("    passing detail\n", 5000) + "RUN LOCALLY\n" + strings.Repeat("rerun command ", 10000)
	checks := &fakeChecks{Outcomes: []checkOutcome{{Result: api.CheckResult{ExitCode: 1, Output: rawOutput}}, {Result: api.CheckResult{Output: passedReport}}}}
	f, stream, repository := newChecksFixture(t, "checks-fail", checks)
	failed := currentReport(t, repository, stream, "resume")
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitImplementing {
		t.Fatalf("unit is %s, want implementing", got)
	}
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksFailed || !slices.Equal(run.Failed, []string{failing}) || run.ExitCode != 1 {
		t.Fatalf("check run %+v", run)
	}
	outputDocs := streamDocuments(t, repository, stream, CheckDocumentID("resume", 1)+"-output")
	if len(outputDocs) != 1 || outputDocs[0].Content != rawOutput || outputDocs[0].Path != run.OutputPath || run.OutputPath != "units/resume/checks-1-output.txt" || strings.Contains(run.Output, "passing detail") {
		t.Fatal("complete check output or extracted diagnostics were not recorded")
	}
	r := &reviewers{masons: f.controller()}
	result, ok, err := r.StoredResult(stream, "resume", trace.WorkflowState{Value: UnitImplementing})
	must(t, err)
	if !ok || result.Checks != 1 || result.Bounces != 1 || result.Verdict.Decision != "material_findings" || len(result.Verdict.Findings) != 1 || !strings.Contains(result.Verdict.Findings[0].Evidence, failing) || result.Identity.Candidate.Revision != failed.Candidate {
		t.Fatalf("send-back %+v", result)
	}
	th, err := repository.Thread(stream, masonAgent("resume"))
	must(t, err)
	revise := th.Turns[len(th.Turns)-1].Request
	if revise.TurnID != masonAgent("resume")+"-revise-checks-1" || revise.Actor != ChecksActor || !strings.Contains(revise.Prompt, "The project's checks failed on candidate "+failed.Candidate) || !strings.Contains(revise.Prompt, "built_test.go:9: wrong chunk") || !strings.Contains(revise.Prompt, run.OutputPath) || strings.Contains(revise.Prompt, "passing detail") {
		t.Fatalf("revise turn %+v", revise)
	}

	must(t, r.Pass(context.Background()))
	if again, err := repository.Thread(stream, masonAgent("resume")); err != nil || len(again.Turns) != len(th.Turns) {
		t.Fatalf("mason turns %d, want %d: %v", len(again.Turns), len(th.Turns), err)
	}

	w, _, err := NewUnitWorkspaces(f.cfg, repository).open(context.Background(), stream, "resume")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(w.Path, masonWrote), []byte("package trace\n\n// Fixed.\n"), 0644))
	completeMasonTurn(t, f, repository, stream, "resume", "fixed the chunk")
	m := f.controller()
	b, _, err := m.read(stream)
	must(t, err)
	if moved, blocked, err := m.finish(context.Background(), b, "resume"); err != nil || !moved || blocked {
		t.Fatalf("revised unit did not reach checking: %t %t %v", moved, blocked, err)
	}
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
	runs, err := CheckRuns(repository, stream)
	must(t, err)
	revised := currentReport(t, repository, stream, "resume")
	if len(runs) != 2 || runs[1].Run != 2 || runs[1].Status != ChecksPassed || runs[1].Candidate != revised.Candidate || revised.Candidate == failed.Candidate || checks.Files[1] != "package trace\n\n// Fixed.\n" {
		t.Fatalf("check runs %+v", runs)
	}
}

func TestRepeatedCheckFailuresContestTheUnit(t *testing.T) {
	t.Parallel()
	failing := "dag://go/packages/tests/test?go-package=internal/trace"
	checks := &fakeChecks{Outcomes: []checkOutcome{{Result: api.CheckResult{ExitCode: 1, Output: failedReport(failing)}}}}
	f, stream, repository := newChecksFixture(t, "checks-contest", checks)
	f.cfg.Shed.MaxBounces = 1
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitContested {
		t.Fatalf("unit is %s, want contested", got)
	}
	contest, _, err := MasonContest(repository, stream, "resume")
	must(t, err)
	if !BounceContest(contest, "resume") || FailedReview(contest, "resume") || !strings.Contains(contest.Reason, "1 send-backs reached shed.max_bounces") {
		t.Fatalf("contest %+v", contest)
	}

	if _, apiErr := f.s.RecordContestedRuling(context.Background(), repository, stream, "resume", ContestedRulingRequest{Decision: "review", Note: "the failing test is a known flake"}, ownerActor); apiErr != nil {
		t.Fatal(apiErr)
	}
	r := &reviewers{masons: f.controller()}
	must(t, r.Pass(context.Background()))
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
	req := reviewTurn(t, f, repository, stream)
	if !strings.Contains(req.Prompt, "Check run 1 failed") || !strings.Contains(req.Prompt, "Failed: "+failing) || !strings.Contains(req.Prompt, "known flake") {
		t.Fatalf("review prompt:\n%s", req.Prompt)
	}
	if ran := checks.Runs(); len(ran) != 1 {
		t.Fatalf("the ruling ran the checks again: %q", ran)
	}
}

func TestIncompleteChecksHoldTheUnitAndRunAgain(t *testing.T) {
	t.Parallel()
	checks := &fakeChecks{Outcomes: []checkOutcome{{Err: errors.New("engine unreachable")}, {Result: api.CheckResult{ExitCode: 1, Output: "Error: no checks matched\n"}}, {Result: api.CheckResult{Output: passedReport}}}}
	f, stream, repository := newChecksFixture(t, "checks-incomplete", checks)
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitChecking {
		t.Fatalf("unit is %s, want checking", got)
	}
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksIncomplete || run.Error != "engine unreachable" {
		t.Fatalf("check run %+v", run)
	}
	subject, err := repository.Workflow(stream, ChecksSubject("resume"))
	must(t, err)
	if subject.Value != "incomplete-1" {
		t.Fatalf("checks subject %+v", subject)
	}
	outbox, err := repository.Outbox(stream)
	must(t, err)
	i := slices.IndexFunc(outbox, func(e trace.OutboxEntry) bool {
		return e.TransitionID == CheckDocumentID("resume", 1)+"-incomplete" && e.Event.Kind == trace.NoticeKind
	})
	if i < 0 || !strings.Contains(outbox[i].Event.Body, "held in checking") || !strings.Contains(outbox[i].Event.Body, "engine unreachable") {
		t.Fatalf("manager notices %+v", outbox)
	}

	runChecks(t, f.s, repository, stream)
	if ran := checks.Runs(); len(ran) != 1 {
		t.Fatalf("checks ran again at once: %q", ran)
	}
	advance := func() {
		f.clock.Mu.Lock()
		f.clock.At = f.clock.At.Add(CheckRetryDelay + time.Minute)
		f.clock.Mu.Unlock()
	}

	advance()
	runChecks(t, f.s, repository, stream)
	runs, err := CheckRuns(repository, stream)
	must(t, err)
	if len(runs) != 2 || runs[1].Status != ChecksIncomplete || !strings.Contains(runs[1].Error, "without reporting a failed check") || unitState(t, repository, stream, "resume") != UnitChecking {
		t.Fatalf("check runs %+v", runs)
	}
	advance()
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing {
		t.Fatalf("unit is %s, want reviewing", got)
	}
}

func TestChecksOutlastingTheirTimeoutAreIncomplete(t *testing.T) {
	t.Parallel()
	checks := &fakeChecks{Outcomes: []checkOutcome{{Block: true}}}
	f, stream, repository := newChecksFixture(t, "checks-timeout", checks)
	f.cfg.Project.ChecksTimeout = "50ms"
	runChecks(t, f.s, repository, stream)
	run := onlyRun(t, repository, stream)
	if run.Status != ChecksIncomplete || run.Error != "checks did not finish within checks_timeout 50ms" || unitState(t, repository, stream, "resume") != UnitChecking {
		t.Fatalf("check run %+v", run)
	}
}

func TestStoppedChecksRunAgain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	checks := &fakeChecks{Outcomes: []checkOutcome{{Cancel: cancel}, {Result: api.CheckResult{Output: passedReport}}}}
	f, stream, repository := newChecksFixture(t, "checks-stopped", checks)
	c := &checkers{masons: f.controller()}
	must(t, c.Pass(context.Background()))
	ops, err := repository.Operations(stream)
	must(t, err)
	i := slices.IndexFunc(ops, func(op trace.OperationRecord) bool { return op.Operation.Action == CheckAction })
	if _, err := c.Apply(ctx, ops[i].Operation); !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped run returned %v", err)
	}
	if runs, err := CheckRuns(repository, stream); err != nil || len(runs) != 0 {
		t.Fatalf("a stopped run was recorded: %+v %v", runs, err)
	}
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing || onlyRun(t, repository, stream).Run != 1 {
		t.Fatalf("unit is %s after the run was resumed", got)
	}
}

func TestARunThatCompletesDuringAPassIsNotRequestedAgain(t *testing.T) {
	t.Parallel()
	const link = "dag://go/packages/tests/test?go-test=TestFlaky"
	checks := &fakeChecks{Outcomes: []checkOutcome{{Result: api.CheckResult{Output: passedReport, Flaky: []string{link}}}}}
	f, stream, repository := newChecksFixture(t, "checks-overlap", checks)
	c := &checkers{masons: f.controller()}
	must(t, c.Pass(context.Background()))
	requested := func() []trace.OperationRecord {
		ops, err := repository.Operations(stream)
		must(t, err)
		return slices.DeleteFunc(ops, func(op trace.OperationRecord) bool { return op.Operation.Action != CheckAction })
	}
	ops := requested()
	if len(ops) != 1 || ops[0].Result != nil {
		t.Fatalf("the first pass requested %+v", ops)
	}
	c.operationsRead = func() {
		c.operationsRead = nil
		if _, err := attemptOperation(t, f.s, repository, stream, ops[0].Operation, c); err != nil {
			t.Fatal(err)
		}
	}
	must(t, c.Pass(context.Background()))
	must(t, c.Pass(context.Background()))
	if got := requested(); len(got) != 1 || got[0].Result == nil || len(checks.Runs()) != 1 {
		t.Fatalf("%d check runs were requested and %d ran: %+v", len(got), len(checks.Runs()), got)
	}
	run := onlyRun(t, repository, stream)
	if run.Run != 1 || run.Status != ChecksPassed || !slices.Equal(run.Flaky, []string{link}) || unitState(t, repository, stream, "resume") != UnitReviewing {
		t.Fatalf("check run %+v left the unit %s", run, unitState(t, repository, stream, "resume"))
	}
}

func TestChecksOfAReplacedCandidateDoNotRun(t *testing.T) {
	t.Parallel()
	checks := &fakeChecks{Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, "checks-superseded", checks)
	c := &checkers{masons: f.controller()}
	must(t, c.Pass(context.Background()))
	state, err := repository.Workflow(stream, trace.UnitSubject("resume"))
	must(t, err)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "resume-returned", Revision: 1, Project: repository.Project(), Workstream: stream, Unit: "resume", At: f.s.Now(), Actor: foremanActor, Cause: ReportDocument("resume")}
	_, err = repository.Transact(context.Background(), trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: trace.UnitSubject("resume"), From: UnitChecking, To: UnitImplementing, Reason: "returned to its mason"}})
	must(t, err)
	runChecks(t, f.s, repository, stream)
	if run := onlyRun(t, repository, stream); run.Status != ChecksSuperseded || len(checks.Runs()) != 0 {
		t.Fatalf("check run %+v after %d runs", run, len(checks.Runs()))
	}
}

func TestReviewWithoutAMatchingCheckRunReturnsToChecking(t *testing.T) {
	t.Parallel()
	checks := &fakeChecks{Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, "checks-recheck", checks)
	runChecks(t, f.s, repository, stream)

	docs, err := trace.Read[trace.Document](repository, stream)
	must(t, err)
	i := slices.IndexFunc(docs, func(d trace.Document) bool { return d.ID == CheckDocumentID("resume", 1) })
	var run UnitCheckRun
	must(t, json.Unmarshal([]byte(docs[i].Content), &run))
	run.Candidate = strings.Repeat("0", 40)
	data, err := json.Marshal(run)
	must(t, err)
	doc := docs[i]
	doc.Revision, doc.Content = 2, string(data)
	must(t, repository.RecordDocuments(context.Background(), []trace.Document{doc}))

	r := &reviewers{masons: f.controller()}
	must(t, r.Pass(context.Background()))
	if got := unitState(t, repository, stream, "resume"); got != UnitChecking {
		t.Fatalf("unit is %s, want checking", got)
	}
	if _, err := repository.Thread(stream, reviewerAgent("resume")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a review turn was queued without a check run: %v", err)
	}
	runChecks(t, f.s, repository, stream)
	if got := unitState(t, repository, stream, "resume"); got != UnitReviewing || len(checks.Runs()) != 2 {
		t.Fatalf("unit is %s after %d check runs", got, len(checks.Runs()))
	}
}

func TestQuoteLinksKeepsRunSeparatorsReadableAsACommand(t *testing.T) {
	t.Parallel()
	got := strings.Join(QuoteLinks([]string{"dagger", "check", "dag://?check=test&go-package=a", "&&", "dagger", "check", "dag+check://release/version"}), " ")
	want := `dagger check "dag://?check=test&go-package=a" && dagger check dag+check://release/version`
	if got != want {
		t.Fatalf("command %s, want %s", got, want)
	}
}

func TestChecksApplyLoadedFallbackPicks(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "check_fallback_picks = 0", "check_fallback_picks = 2", "check_fallback_picks = 9"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			links := []string{"dag+check://a", "dag+check://b", "dag+check://c"}
			checks := &fakeChecks{Links: links, Outcomes: passing()}
			f, stream, repository := newChecksFixture(t, "loaded-picks", checks)
			path := filepath.Join(f.cfg.Root.String(), "config.toml")
			top, err := os.ReadFile(path)
			must(t, err)
			must(t, os.WriteFile(path, append(top, []byte("\n[jev]\n"+value+"\n")...), 0600))
			loaded, err := projectstore.LoadConfig(config.Options{Root: f.cfg.Root.String()})
			must(t, err)
			settings := loaded.Jev
			response := systemone.Response{Model: "jev-test", Answers: map[string]systemone.Answer{"check-0": jevtest.Noul(.1), "check-1": jevtest.Noul(.4), "check-2": jevtest.Noul(.3)}}
			p := &jevtest.Provider{Results: []jevtest.Result{{Response: response}}}
			newJudge := func() *jev.Judge {
				return &jev.Judge{Config: func() config.Jev { return settings }, Provider: p.Factory(), Getenv: func(string) string { return "key" }, Now: f.s.Now}
			}
			f.s.Jev = newJudge()
			runChecks(t, f.s, repository, stream)
			run := onlyRun(t, repository, stream)
			selection := *run.Selection
			want := []string(nil)
			if settings.CheckFallbackPicks > 0 {
				want = []string{links[1], links[2]}
				if settings.CheckFallbackPicks > 2 {
					want = append(want, links[0])
				}
			}
			if ran := checks.Runs(); len(ran) != 1 || !slices.Equal(ran[0], want) || !slices.Equal(selection.Links, want) || selection.FallbackPicks != settings.CheckFallbackPicks || selection.Candidates != 3 || selection.Listed == nil || *selection.Listed != 3 {
				t.Fatalf("ran %v, selection %+v, want %v", ran, selection, want)
			}
			if len(want) == 0 && (selection.Mode != checkrun.SelectionFull || selection.Reason != string(jev.ReasonDeclined)) {
				t.Fatalf("zero picks: %+v", selection)
			}
			if len(want) > 0 && (selection.Mode != checkrun.SelectionSelected || !strings.Contains(checkrun.DescribeSelection(selection), "no check reached the threshold") || !strings.Contains(checkrun.DescribeSelection(selection), "highest-scored checks ran")) {
				t.Fatalf("picks: %+v", selection)
			}
			docs := streamDocuments(t, repository, stream, selection.Judgment)
			var record jev.Record
			must(t, json.Unmarshal([]byte(docs[len(docs)-1].Content), &record))
			acceptance := "threshold=0.5"
			if settings.CheckFallbackPicks > 0 {
				acceptance += fmt.Sprintf(" fallback_picks=%d", settings.CheckFallbackPicks)
			}
			if record.Acceptance != acceptance || len(record.Answers) != 3 {
				t.Fatalf("record %+v", record)
			}
			if settings.CheckFallbackPicks == 0 {
				parts, _ := json.Marshal([]any{checkRequestID("resume", 1), checkselect.Task, checkselect.Version, record.Digest, "threshold=0.5"})
				if wantID := fmt.Sprintf("judgment_%x", sha256.Sum256(parts)); selection.Judgment != wantID {
					t.Fatalf("identity %s, want %s", selection.Judgment, wantID)
				}
			}
			c := &checkers{masons: f.controller()}
			ops, err := checkOperations(repository, stream)
			must(t, err)
			g, err := NewUnitWorkspaces(f.cfg, repository).Of(stream)
			must(t, err)
			diff, err := g.Diff(t.Context(), run.Base, run.Candidate)
			must(t, err)
			f.s.Jev = newJudge()
			again := c.selectChecks(t.Context(), ops[0].input, t.TempDir(), diff, checks)
			if again.Judgment != selection.Judgment || again.FallbackPicks != selection.FallbackPicks || !slices.Equal(again.Links, want) || len(p.Requests()) != 1 {
				t.Fatalf("reused %+v after %d requests", again, len(p.Requests()))
			}
			settings.CheckFallbackPicks++
			restored := UnitCheckRun{Operation: run.Operation}
			found, err := c.restoreSelection(ops[0].input, &restored)
			must(t, err)
			if !found || restored.Selection.Judgment != selection.Judgment || restored.Selection.FallbackPicks != selection.FallbackPicks || !slices.Equal(restored.Selection.Links, want) || len(p.Requests()) != 1 {
				t.Fatalf("restored %+v", restored.Selection)
			}
			changed := c.selectChecks(t.Context(), ops[0].input, t.TempDir(), diff, checks)
			if changed.Judgment == selection.Judgment || len(p.Requests()) != 2 {
				t.Fatalf("changed %+v after %d requests", changed, len(p.Requests()))
			}
		})
	}
}

func unitReviewRequest(t *testing.T, name string) trace.TurnRequest {
	t.Helper()
	checks := &fakeChecks{Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, name, checks)
	runChecks(t, f.s, repository, stream)
	return reviewTurn(t, f, repository, stream)
}

func requireContains(t *testing.T, label, text string, wants []string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s lacks %q:\n%s", label, want, text)
		}
	}
}

func TestUnitReviewSystemPromptCarriesTheProtocol(t *testing.T) {
	t.Parallel()
	req := unitReviewRequest(t, "review-protocol")
	requireContains(t, "system prompt", req.SystemPrompt, []string{
		"You are the unit reviewer",
		"Review the exact candidate identity your prompt gives",
		"the project's checks on this exact candidate", "as evidence rather than re-deriving",
		"Test passing is decided by the service-owned check gate",
		"read-only", "workstream_diff",
		"factory_context", "record_discovery",
		"ask puts a question to the manager when a decision is needed", "review resumes when the answer arrives",
		"verdict records your decision",
	})
}

func TestUnitReviewPromptNamesTheCandidateIdentity(t *testing.T) {
	t.Parallel()
	req := unitReviewRequest(t, "review-identity")
	requireContains(t, "review prompt", req.Prompt, []string{"The candidate identity is:", "Review this exact candidate"})
}

func TestUnitReviewSystemPromptStatesWhenAFindingIsMaterial(t *testing.T) {
	t.Parallel()
	req := unitReviewRequest(t, "review-materiality")
	requireContains(t, "system prompt", req.SystemPrompt, []string{
		"when the task or an acceptance item does not hold",
		"when the change reaches beyond what the task needs",
		"when it breaks a written rule",
		"the project's charter, its AGENTS.md and contributor documents, and any instructions loaded for your role",
		"never blocks", "decide satisfactory and note the call in the summary",
		"Formatting and lint belong to the checks",
		"report the breach as a failing part of the task, naming the rule and where it is written",
	})
}

func TestUnitReviewPromptTreatsAWrittenRuleBreachAsAFailingTask(t *testing.T) {
	t.Parallel()
	req := unitReviewRequest(t, "review-rules")
	requireContains(t, "review prompt", req.Prompt, []string{
		"A candidate that breaks a written rule (the charter, AGENTS.md or contributor documents, or instructions loaded for your role) does not do its task",
		"names the rule and where it is written",
		"Code-smell calls that break no written rule do not block; note them in a satisfactory verdict's summary",
	})
}

func TestUnitReviewSystemPromptKeepsItsProtocolOverLoadedInstructions(t *testing.T) {
	t.Parallel()
	req := unitReviewRequest(t, "review-precedence")
	requireContains(t, "system prompt", req.SystemPrompt, []string{
		"Instructions loaded for your role add to this prompt",
		"this prompt wins", "the service reads only the verdict format",
		"you cannot wait for a person inside a turn",
	})
	lower := strings.ToLower(req.SystemPrompt + req.Prompt)
	for _, name := range []string{"skill", "pr-review", "simple-code", "no-deltas", "behavioral-testing", "hill-climb-evaluator"} {
		if strings.Contains(lower, name) {
			t.Errorf("the review turn names %q", name)
		}
	}
}

func TestUnitReviewSystemPromptHasEveryPart(t *testing.T) {
	t.Parallel()
	req := unitReviewRequest(t, "review-parts")
	requireContains(t, "system prompt", req.SystemPrompt, []string{
		"## Your role", "## Your setting", "## Your tools and gates", "## The check gate",
		"## What makes a finding material", "## Where you act in the state machine",
		"## Your verdict", "## When you are done",
		"A material_findings verdict returns the unit to its mason",
	})
}

func TestVerdictToolDescriptionNamesTheUnmetPartOfTheTask(t *testing.T) {
	t.Parallel()
	scope := coreadapter.Scope{Workstream: "stream", Unit: "resume", Thread: "reviewer-resume", Turn: "review-1", Role: reviewerRole}
	requireContains(t, "verdict tool description", (&reviewerReports{}).tool(scope).Description, []string{
		"every acceptance item holds", "names the acceptance item or part of the task that does not hold", "Call verdict once per turn",
	})
}
