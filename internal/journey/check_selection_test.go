package journey

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/systemone"
	daggerchecks "github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/kinds/hillclimb"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

const (
	suite       = "dag+check://suite"
	cliLink     = suite + "?package=cli"
	engineLink  = suite + "?package=engine"
	patchMarker = "only-in-the-hunk-27a5"
)

type selectionRequest struct {
	State     map[string]string
	Questions map[string]struct {
		Instructions struct {
			Link         string
			Descriptions struct {
				Modules map[string]string
				Checks  map[string]struct{ Module, Check string }
			}
		}
	}
	long  string
	stage string
	body  []byte
}

type selectionCase struct {
	long, noCI, bare, retry bool
	extraPackages           int
	refuse                  string
	picks                   []string
	failRuns                []int
}

type checkProbe struct {
	*factory
	dir       string
	mu        sync.Mutex
	decisions int
	calls     []selectionRequest
}

func selectionFactory(t *testing.T, scenario selectionCase) *checkProbe {
	t.Helper()
	p := &checkProbe{dir: t.TempDir()}
	ranks := 0
	jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var wire struct {
			State     json.RawMessage
			Questions map[string]json.RawMessage
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Error(err)
			return
		}
		header := r.Header.Get("TypeSafe-Danger-Zone-Long-Context")
		if wire.Questions["decision"] != nil {
			p.decisions++
			if header != "" {
				t.Error("long context on an unrelated decision")
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req := selectionRequest{long: header, body: body}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		answers := map[string]systemone.Answer{}
		total := len(wire.State)
		largest := 0
		for id, question := range req.Questions {
			stage, _, _ := strings.Cut(id, "-")
			req.stage = stage
			size := len(wire.Questions[id]) + len(id) + 5
			total += size
			largest = max(largest, len(wire.State)+size)
			link := question.Instructions.Link
			a := systemone.Answer{Kind: systemone.KindNoul}
			switch stage {
			case "breadth":
				if link == suite {
					a.Noul = 1
				}
			case "depth":
				a = systemone.Answer{Kind: systemone.KindChoice, Choice: "package", Confidence: 1, Probabilities: map[string]float64{"package": 1, "test": 0}}
			case "check":
				if slices.Contains(scenario.picks, link) {
					a.Noul = 1
				}
			default:
				t.Errorf("unexpected question %s", id)
			}
			answers[id] = a
		}
		if len(body) > 32<<20 || total > 262000 || header == "" && (largest > 32000 || total > 64000) || header != "" && (!scenario.long || header != "true" || largest <= 32000) {
			t.Errorf("%s request size %d, largest %d, header %q", req.stage, total, largest, header)
		}
		p.calls = append(p.calls, req)
		if req.stage == "check" {
			ranks++
			if scenario.retry && ranks == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		if scenario.refuse == req.stage || scenario.refuse == "batch" && ranks == 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(systemone.Response{Model: "fake", Answers: answers})
	}))
	t.Cleanup(jev.Close)
	t.Setenv("OSMIA_SELECTION_KEY", "test")
	p.factory = newFactory(t, func(cfg *config.Config) {
		cfg.Jev.APIKeyEnv, cfg.Jev.URL, cfg.Jev.CheckLongContext = "OSMIA_SELECTION_KEY", jev.URL, scenario.long
	})
	if scenario.noCI {
		p.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: flow.NoCI}, http.StatusOK)
	}
	p.server.Flow.Checks[provider] = daggerchecks.Dagger{Bin: p.dagger(scenario), Judge: p.server.Decider.Judge(), LongContext: p.server.Config.Jev.CheckLongContext}
	return p
}

func (p *checkProbe) dagger(scenario selectionCase) string {
	p.t.Helper()
	var items []string
	add := func(pkg, test, description string) {
		if scenario.bare {
			description = ""
		}
		items = append(items, fmt.Sprintf(`{"path":["suite"],"moduleName":"tools","description":%q,"dimensionKeys":[{"dimension":"pkg","key":%q},{"dimension":"case","key":%q}]}`, description, pkg, test))
	}
	add("cli", "Help", "Print help")
	add("cli", "Flags", "Parse flags")
	add("engine", "Cache", "Exercise cache")
	for i := range scenario.extraPackages {
		add(fmt.Sprintf("lib%03d", i), "Run", "")
	}
	modules := `[{"name":"tools","description":"Test the tools"}]`
	if scenario.bare {
		modules = "[]"
	}
	lint := `{"path":["lint"],"moduleName":"style","dimensionKeys":[]}`
	for name, rows := range map[string][]string{"all": append(slices.Clone(items), lint), "suite": items, "lint": {lint}} {
		listing := fmt.Sprintf(`{"currentWorkspace":{"checks":{"modules":%s,"definitions":[{"identifier":"pkg","name":"package","kind":"COLLECTION"},{"identifier":"case","name":"test","kind":"COLLECTION"}],"selection":{"items":[%s]}}}}`, modules, strings.Join(rows, ","))
		if err := os.WriteFile(filepath.Join(p.dir, name), []byte(listing), 0600); err != nil {
			p.t.Fatal(err)
		}
	}
	script := `#!/bin/sh
set -eu
dir=$(dirname "$0")
echo "$*" >> "$dir/log"
case "$1" in
    list) printf 'dag+check://suite\ndag+check://lint\n' ;;
    api)
        grep -q 'modules' "$5" && grep -q 'moduleName' "$5" && grep -q 'description' "$5" || exit 1
        case "$7" in
            root=dag+check://) cat "$dir/all" ;;
            root=dag+check://suite) cat "$dir/suite" ;;
            root=dag+check://lint) cat "$dir/lint" ;;
            *) exit 1 ;;
        esac ;;
    check) if [ -f "$dir/fail-$(grep -c '^check ' "$dir/log")" ]; then echo failed; exit 1; fi ;;
    *) exit 1 ;;
esac
`
	for _, run := range scenario.failRuns {
		if err := os.WriteFile(filepath.Join(p.dir, fmt.Sprintf("fail-%d", run)), nil, 0600); err != nil {
			p.t.Fatal(err)
		}
	}
	bin := filepath.Join(p.dir, "dagger")
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		p.t.Fatal(err)
	}
	return bin
}

func (p *checkProbe) build(path, content, document string, extraFiles int) flow.CheckResult {
	p.t.Helper()
	unit := unitPlan("change", 1, "**")
	unit["criteria"] = []int{1, 2}
	p.builders(plan(unit))
	p.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": document, "plan.json": plan(unit)}})
		return "Drafted.", nil
	})
	p.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		p.request(http.MethodPut, "/documents/"+req.Turn.Workstream+"/spec.md", server.DocumentRequest{Content: "unratified replacement", Revision: 1}, http.StatusOK)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(req.View, path)), 0700); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(req.View, path), []byte(content), 0600); err != nil {
			return "", err
		}
		for i := range extraFiles {
			file := fmt.Sprintf("file-%03d-%s", i, strings.Repeat("x", 180))
			if err := os.WriteFile(filepath.Join(req.View, file), []byte(patchMarker), 0600); err != nil {
				return "", err
			}
		}
		call(t, req, "done", map[string]string{"summary": "Implemented."})
		return "Done.", nil
	})
	p.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		diff, err := os.ReadFile(filepath.Join(req.View, "diff.patch"))
		if err != nil || !bytes.Contains(diff, []byte(patchMarker)) {
			t.Errorf("reviewer missing patch: %v", err)
		}
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "Ready."})
		return "Reviewed.", nil
	})
	p.handIn("selection")
	p.answer(p.card("ratify"), "ratify", "")
	p.card("deliver")
	s, _ := subject(p.board(), "unit", "change")
	var data feature.UnitData
	if err := s.Decode(&data); err != nil || data.Checks == nil {
		p.t.Fatalf("missing check result: %s, %v", s.Data, err)
	}
	result := *data.Checks
	event := string(p.request(http.MethodGet, "/history/"+s.ID+"?kind=check", nil, http.StatusOK))
	if !strings.Contains(event, fmt.Sprintf(`"selected":%t`, result.Selection != "")) || !strings.Contains(event, `"selection_details":`+fmt.Sprintf("%q", result.SelectionDetails)) {
		p.t.Errorf("check event disagrees with %+v: %s", result, event)
	}
	prompt := p.agents.turnsOf("review-unit")[0].Prompt
	if !strings.Contains(prompt, result.Selection) || !strings.Contains(prompt, result.SelectionDetails) {
		p.t.Errorf("reviewer missing check notes: %.600s", prompt)
	}
	return result
}

func (p *checkProbe) requests(wantListings int, wantRuns ...string) []selectionRequest {
	p.t.Helper()
	log, err := os.ReadFile(filepath.Join(p.dir, "log"))
	if err != nil {
		p.t.Fatal(err)
	}
	var runs []string
	listings := 0
	for line := range strings.Lines(string(log)) {
		if run, ok := strings.CutPrefix(line, "check --progress=report"); ok {
			runs = append(runs, strings.TrimSpace(run))
		} else {
			listings++
		}
	}
	if listings != wantListings || !slices.Equal(runs, wantRuns) {
		p.t.Fatalf("wanted %d listings and runs %q; got\n%s", wantListings, wantRuns, log)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.decisions == 0 {
		p.t.Error("no ordinary decision reached Jev")
	}
	for _, r := range p.calls {
		for _, forbidden := range []string{patchMarker, "@@", "diff --git", "unratified replacement", "unrelated charter"} {
			if bytes.Contains(r.body, []byte(forbidden)) {
				p.t.Errorf("%s request disclosed %q", r.stage, forbidden)
			}
		}
	}
	return slices.Clone(p.calls)
}

func TestCheckSelectionUsesTheSealedSpecAndCurrentCharterForCLIFeedback(t *testing.T) {
	p := selectionFactory(t, selectionCase{long: true, retry: true, picks: []string{cliLink}})
	p.reviseCharter(firstCharter, charter)
	p.request(http.MethodPut, "/documents/"+p.gadgets()+"/charter.md", server.DocumentRequest{Content: "unrelated charter"}, http.StatusOK)
	result := p.build("cli/flags.go", patchMarker+"\n", spec, 0)
	if !strings.Contains(result.Selection, "selected for this change") || !strings.Contains(result.Selection, cliLink) || result.SelectionDetails != "" {
		t.Fatalf("CLI selection %+v", result)
	}
	calls := p.requests(4, cliLink)
	var stages []string
	for _, r := range calls {
		stages = append(stages, r.stage)
		if r.long != "" || r.State["changed_files"] != "- cli/flags.go (+1 -0)\n" || r.State["spec"] != spec || r.State["charter"] != charter {
			t.Fatalf("%s: wrong change or documents %+v", r.stage, r.State)
		}
		for _, phrase := range []string{"smallest useful set", "directly exercise", "cost", "cannot run", "engine checks", "even when expensive"} {
			if !strings.Contains(r.State["policy"], phrase) {
				t.Errorf("%s policy missing %q", r.stage, phrase)
			}
		}
		for _, q := range r.Questions {
			link := q.Instructions.Link
			d := q.Instructions.Descriptions.Checks
			switch link {
			case "dag+check://lint":
				if len(d) != 0 {
					t.Errorf("unrelated descriptions on lint: %+v", d)
				}
			case suite, cliLink, engineLink:
				if link != engineLink && (d[cliLink+"&test=Help"].Check != "Print help" || d[cliLink+"&test=Flags"].Check != "Parse flags" || q.Instructions.Descriptions.Modules[d[cliLink+"&test=Flags"].Module] != "Test the tools") {
					t.Errorf("%s: CLI descriptions on %s: %+v", r.stage, link, d)
				}
				if link != cliLink && d[engineLink+"&test=Cache"].Check != "Exercise cache" || link == cliLink && len(d) != 2 || link == engineLink && len(d) != 1 {
					t.Errorf("%s: descriptions on %s: %+v", r.stage, link, d)
				}
			default:
				t.Errorf("unexpected link %s", link)
			}
		}
	}
	if !slices.Equal(stages, []string{"breadth", "depth", "check", "check"}) {
		t.Fatalf("stages and retry %v", stages)
	}
}

func TestEngineChecksUseLongContextWithoutSendingTheLargePatch(t *testing.T) {
	p := selectionFactory(t, selectionCase{long: true, retry: true, picks: []string{engineLink}})
	document := spec + strings.Repeat("engine details ", 2600)
	p.build("engine/cache.go", strings.Repeat(patchMarker+"\n", 5000), document, 180)
	calls := p.requests(4, engineLink)
	if len(calls) != 4 {
		t.Fatalf("got %d requests", len(calls))
	}
	for _, r := range calls {
		files := r.State["changed_files"]
		if r.long != "true" || r.State["spec"] != document || !strings.Contains(files, "engine/cache.go (+5000 -0)") || strings.Count(files, "(+1 -0)") != 180 {
			t.Errorf("%s request: header %q, spec %d bytes, files %.100s", r.stage, r.long, len(r.State["spec"]), files)
		}
	}
}

func TestCheckSelectionCombinesBatchesWithoutDescriptionsOrObservedCI(t *testing.T) {
	p := selectionFactory(t, selectionCase{long: true, noCI: true, bare: true, extraPackages: 250, picks: []string{cliLink, suite + "?package=lib097"}})
	p.build("README", strings.Repeat(patchMarker+"\n", 5000), spec, 0)
	calls := p.requests(4, cliLink+"&package=lib097")
	ranks := 0
	ranked := map[string]bool{}
	for _, r := range calls {
		if _, ok := r.State["charter"]; ok || r.long != "" || r.State["spec"] != spec || r.State["changed_files"] != "- README (+5000 -1)\n" || !strings.Contains(r.State["policy"], "observes no CI") || !strings.Contains(r.State["policy"], "every check the change can affect") {
			t.Fatalf("wrong state on %s: %+v", r.stage, r.State)
		}
		if r.stage == "check" {
			if !maps.Equal(r.State, calls[0].State) {
				t.Error("ranking batches disagree on selection context")
			}
			ranks++
		}
		for _, q := range r.Questions {
			if len(q.Instructions.Descriptions.Checks) > 0 {
				t.Fatal("invented descriptions")
			}
			if r.stage == "check" {
				ranked[q.Instructions.Link] = true
			}
		}
	}
	if ranks < 2 || len(ranked) != 252 {
		t.Fatalf("ranked %d links across %d requests", len(ranked), ranks)
	}
}

func TestCheckSelectionDropsSupplementaryContextBeforeFallingBack(t *testing.T) {
	for _, n := range []int{0, 180} {
		t.Run(fmt.Sprintf("extra files %d", n), func(t *testing.T) {
			p := selectionFactory(t, selectionCase{picks: []string{cliLink}})
			p.reviseCharter(charter)
			result := p.build("cli/help.go", patchMarker, spec+strings.Repeat("long spec ", 4000), n)
			if !strings.Contains(result.SelectionDetails, "descriptions, spec") {
				t.Fatalf("missing omissions: %+v", result)
			}
			if n > 0 {
				if len(p.requests(4, "")) != 0 || result.Selection != "" || !strings.Contains(result.SelectionDetails, "descriptions, spec, charter") || !strings.Contains(result.SelectionDetails, "content too large") {
					t.Fatalf("oversized change: %+v", result)
				}
				return
			}
			calls := p.requests(4, cliLink)
			if len(calls) != 3 || result.Selection == "" {
				t.Fatalf("%d requests: %+v", len(calls), result)
			}
			for _, r := range calls {
				if r.long != "" || r.State["spec"] != "" || r.State["charter"] != charter || r.State["changed_files"] != "- cli/help.go (+1 -0)\n" || bytes.Contains(r.body, []byte("Print help")) {
					t.Errorf("unexpected %s content: %.500s", r.stage, r.body)
				}
			}
		})
	}
}

func TestARefusedRankingBatchRunsEveryCheckAndRecordsTheFlakeWithoutSelection(t *testing.T) {
	p := selectionFactory(t, selectionCase{extraPackages: 250, bare: true, refuse: "batch", failRuns: []int{1}, picks: []string{cliLink}})
	result := p.build("cli/help.go", patchMarker, spec, 0)
	calls := p.requests(4, "", "")
	if len(calls) != 4 || result.Selection != "" || !strings.Contains(result.SelectionDetails, "ran every check") || !strings.Contains(result.SelectionDetails, "rejected") {
		t.Fatalf("%d requests: %+v", len(calls), result)
	}
	if flakes := p.flakes(p.project, time.Time{}); len(flakes) != 1 || flakes[0].Selection != "" {
		t.Fatalf("flakes %+v", flakes)
	}
}

func TestARefusedPrefilterLeavesItsInputForRanking(t *testing.T) {
	for _, stage := range []string{"breadth", "depth"} {
		t.Run(stage, func(t *testing.T) {
			pick := cliLink + "&test=Help"
			p := selectionFactory(t, selectionCase{refuse: stage, picks: []string{pick}})
			result := p.build("cli/help.go", patchMarker, spec, 0)
			calls := p.requests(4, pick)
			rank := calls[len(calls)-1]
			want := 3
			if stage == "breadth" {
				want = 4
			}
			if rank.stage != "check" || len(rank.Questions) != want || !strings.Contains(result.SelectionDetails, "rejected") {
				t.Fatalf("ranking after %s rejection: %+v, result %+v", stage, rank.Questions, result)
			}
		})
	}
}

func (p *checkProbe) guardrail() flow.CheckResult {
	p.t.Helper()
	p.builders(plan())
	p.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		document := strings.Replace(climbSpec, `"stop":{"max_attempts":4}`, `"guardrails":{"checks":true},"stop":{"max_attempts":1}`, 1)
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"climb-spec.json": document}})
		return "Drafted.", nil
	})
	for turn, score := range map[string]string{"climb-evaluator": "100\n", "climb-attempt": "90\n"} {
		p.agents.on(turn, func(t *testing.T, req turns.Request) (string, error) {
			if err := os.WriteFile(filepath.Join(req.View, "score.txt"), []byte(score), 0600); err != nil {
				return "", err
			}
			if turn == "climb-attempt" {
				if err := os.WriteFile(filepath.Join(req.View, "engine.txt"), []byte(patchMarker), 0600); err != nil {
					return "", err
				}
			}
			call(t, req, "done", map[string]string{"summary": "Updated latency."})
			return "Done.", nil
		})
	}
	p.post("/handin", flow.HandIn{Key: "guardrail", Projects: []string{p.project}, Brief: "# Faster uploads", Kind: "hill-climb"}, http.StatusAccepted)
	p.answer(p.card("ratify"), "ratify", "")
	p.answer(p.card("climb-approval"), "approve", "")
	p.card("deliver")
	climb, _ := subject(p.board(), "climb", "climb")
	var data hillclimb.Data
	if err := climb.Decode(&data); err != nil || len(data.Attempts) != 1 || data.Attempts[0].Checks == nil {
		p.t.Fatalf("missing guardrail result: %s, %v", climb.Data, err)
	}
	result := *data.Attempts[0].Checks
	history := string(p.request(http.MethodGet, "/history/"+climb.ID+"?kind=check", nil, http.StatusOK))
	prompt := p.agents.turnsOf("review-final")[0].Prompt
	for key, value := range map[string]string{"selection": result.Selection, "selection_details": result.SelectionDetails} {
		encoded, _ := json.Marshal(value)
		if !strings.Contains(history, `"`+key+`":`+string(encoded)) || !strings.Contains(prompt, value) {
			p.t.Errorf("guardrail %s missing from check event or final review: %s", key, value)
		}
	}
	return result
}

func TestAFlakeIncludesChecksReachedOnlyOnRetry(t *testing.T) {
	const lint = "dag+check://lint"
	const cache = engineLink + "&test=Cache"
	p := selectionFactory(t, selectionCase{refuse: "breadth", picks: []string{lint, cache}, failRuns: []int{1}})
	result := p.build("engine/cache.go", patchMarker, spec, 0)
	p.requests(4, lint, lint, cache)
	if result.State != "passed" || !strings.Contains(result.Selection, "2 of 4 listed checks, "+lint+", "+cache) || strings.Contains(result.Selection, "did not reach") {
		t.Fatalf("selection on retry: %+v", result)
	}
	if flakes := p.flakes(p.project, time.Time{}); len(flakes) != 1 || flakes[0].Selection != result.Selection {
		t.Fatalf("recorded flakes: %+v", flakes)
	}
}

func TestFailedChecksRecordOnlyInvocationsReachedAcrossBothAttempts(t *testing.T) {
	const lint = "dag+check://lint"
	const flags, help = cliLink + "&test=Flags", cliLink + "&test=Help"
	const cli = flags + "&test=Help"
	const cache = engineLink + "&test=Cache"
	for _, tc := range []struct {
		name string
		fail []int
		runs []string
		ran  string
		left string
	}{
		{"both stop at lint", []int{1, 2}, []string{lint, lint}, "1 of 5 listed checks, " + lint, flags + ", " + help + ", " + cache},
		{"first gets farther", []int{2, 3}, []string{lint, cli, lint}, "3 of 5 listed checks, " + lint + ", " + flags + ", " + help, cache},
		{"retry gets farther", []int{1, 3}, []string{lint, lint, cli}, "3 of 5 listed checks, " + lint + ", " + flags + ", " + help, cache},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := selectionFactory(t, selectionCase{refuse: "breadth", extraPackages: 1, picks: []string{lint, flags, help, cache}, failRuns: tc.fail})
			result := p.guardrail()
			p.requests(4, tc.runs...)
			if result.State != "failed" || !strings.Contains(result.Selection, "("+tc.ran+").") || !strings.Contains(result.Selection, "did not reach these selected links ("+tc.left+").") {
				t.Errorf("wrong selection after %v: %+v", tc.runs, result)
			}
		})
	}
}

func TestHillClimbChecksKeepEveryAffectedCheckPolicyWithoutUnitDocuments(t *testing.T) {
	p := selectionFactory(t, selectionCase{picks: []string{engineLink + "&test=Cache"}, refuse: "depth"})
	p.reviseCharter(charter)
	result := p.guardrail()
	calls := p.requests(4, engineLink+"&test=Cache")
	if len(calls) != 3 {
		t.Fatalf("got %d requests", len(calls))
	}
	for _, r := range calls {
		if !strings.Contains(r.State["policy"], "every check the change can affect") || r.State["charter"] != "" || r.State["spec"] != "" || !strings.Contains(r.State["changed_files"], "score.txt (+1 -1)") || !bytes.Contains(r.body, []byte("Exercise cache")) {
			t.Errorf("guardrail %s: %.800s", r.stage, r.body)
		}
	}
	if !strings.Contains(result.SelectionDetails, "rejected") || !strings.Contains(result.Selection, engineLink) {
		t.Errorf("missing guardrail details: %+v", result)
	}
}

func TestAllChecksRunWhenSelectionIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		reason   string
		listings int
	}{
		{"Jev is off", 0},
		{"listing failed", 1},
		{"no check reached", 4},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			p := selectionFactory(t, selectionCase{})
			switch tc.listings {
			case 0:
				p.server.Flow.Checks[provider] = daggerchecks.Dagger{Bin: filepath.Join(p.dir, "dagger")}
			case 1:
				if err := os.Remove(filepath.Join(p.dir, "all")); err != nil {
					t.Fatal(err)
				}
			}
			result := p.build("cli/help.go", patchMarker, spec, 0)
			if result.Selection != "" || !strings.Contains(result.SelectionDetails, tc.reason) || !strings.Contains(result.SelectionDetails, "ran every check") {
				t.Fatalf("fallback result %+v", result)
			}
			if calls := p.requests(tc.listings, ""); tc.listings < 4 && len(calls) != 0 {
				t.Fatal("unexpected selection request")
			}
		})
	}
}
