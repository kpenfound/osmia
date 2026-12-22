package journey

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestWorkReadsAProjectItsDesignerOpenedAtOneCommitAndDeliversNoneOfIt(t *testing.T) {
	f := newFactory(t, nil)
	gadgets := f.gadgets()
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))

	for name, in := range map[string]flow.HandIn{
		"a project the work changes":       {Key: "reads-itself", Projects: []string{f.project}, References: []string{f.project}, Brief: "# Resumable uploads"},
		"a project that is not registered": {Key: "reads-nothing", Projects: []string{f.project}, References: []string{"p_missing"}, Brief: "# Resumable uploads"},
	} {
		refused := string(f.request(http.MethodPost, "/handin", in, http.StatusConflict))
		if !strings.Contains(refused, "only reads") && !strings.Contains(refused, "not a registered project") {
			t.Fatalf("a hand-in that reads %s was answered %s", name, refused)
		}
	}

	var mu sync.Mutex
	read := map[string]string{}
	prompts := map[string]string{}
	reference := filepath.Join(flow.ReferencesDir, "gadgets")
	look := func(req turns.Request) {
		data, err := os.ReadFile(filepath.Join(req.View, reference, "README"))
		content := strings.TrimSpace(string(data))
		if err != nil {
			content = "absent"
		}
		mu.Lock()
		defer mu.Unlock()
		read[req.Turn.Type+" "+req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]] = content
		prompts[req.Turn.Type] = req.Prompt
	}
	watch := func(turnType string, then func()) {
		f.agents.mu.Lock()
		script := f.agents.scripts[turnType]
		f.agents.mu.Unlock()
		f.agents.on(turnType, func(t *testing.T, req turns.Request) (string, error) {
			if turnType == "manage" {
				status, err := os.ReadFile(filepath.Join(req.View, "status.md"))
				if err != nil {
					return "", err
				}
				mu.Lock()
				prompts[turnType] = string(status)
				mu.Unlock()
			} else {
				look(req)
			}
			if then != nil {
				then()
			}
			return script(t, req)
		})
	}
	watch("manage", nil)
	watch("draft", nil)
	watch("review-final", nil)
	var moved sync.Once
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		look(req)
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if err := os.WriteFile(filepath.Join(req.View, reference, "NOTE"), []byte("written by the builder\n"), 0600); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("built\n"), 0600); err != nil {
			return "", err
		}
		if status := git(t, "-C", req.View, "status", "--short", "--untracked-files=all"); status != "?? "+name+".txt" {
			t.Errorf("unexpected unit changes: %s", status)
		}
		moved.Do(func() {
			scratch := filepath.Join(filepath.Dir(f.root), "gadgets-scratch")
			if err := os.WriteFile(filepath.Join(scratch, "README"), []byte("gadgets, changed upstream\n"), 0600); err != nil {
				t.Error(err)
			}
			git(t, "-C", scratch, "commit", "--quiet", "-am", "upstream: README")
			git(t, "-C", scratch, "push", "--quiet", filepath.Join(f.remotes, "acme", "gadgets.git"), "main")
		})
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + ".txt."})
		return "Done.", nil
	})
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "open_project", map[string]string{"project": "gadgets"})
		call(t, req, "draft_brief", map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nWidgets resumes an upload the way gadgets' API expects.", "projects": []string{"widgets"}})
		return "Drafted against the gadgets API.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Make uploads resume against gadgets."}, http.StatusAccepted)
	f.eventually("the designer's brief", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "Drafted against the gadgets API")
	})
	sealedAt := git(t, "-C", filepath.Join(f.remotes, "acme", "gadgets.git"), "rev-parse", "main")
	f.post("/design/"+session+"/start", map[string]any{"revision": 1, "plan": true}, http.StatusAccepted)
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")

	mu.Lock()
	defer mu.Unlock()
	for _, turn := range []string{"draft architect", "implement resume", "implement dedupe", "review-final final"} {
		if read[turn] != "gadgets" {
			t.Errorf("the %s turn read the reference project's README as %q, want it as it was when the work was sealed; turns read %v", turn, read[turn], read)
		}
	}
	var pinned string
	for _, turnType := range []string{"draft", "implement", "review-final", "manage"} {
		stamp := referenceFetchTime(t, prompts[turnType], sealedAt)
		if turnType == "implement" {
			pinned = stamp
		}
		if (turnType == "review-final" || turnType == "manage") && stamp != pinned {
			t.Errorf("%s got fetch time %s, builder got %s", turnType, stamp, pinned)
		}
		if turnType != "manage" && !strings.Contains(prompts[turnType], "`"+flow.ReferencesDir+"/gadgets/`: `acme/gadgets` at commit `"+sealedAt+"`") {
			t.Errorf("the %s turn's task does not say where the reference project is and at which commit:\n%s", turnType, prompts[turnType])
		}
	}
	ws, _ := subject(f.board(), "workstream", "")
	data, err := flow.Workstream(ws)
	if err != nil || data.Seal == nil || data.Seal.References[gadgets] != sealedAt {
		t.Fatalf("the seal pins the reference project at %+v, want %s: %v", data.Seal, sealedAt, err)
	}
	pr := f.host.pull(1)
	if files := git(t, "-C", f.upstream, "ls-tree", "-r", "--name-only", pr.Head); strings.Contains(files, flow.ReferencesDir) || !strings.Contains(files, "dedupe.txt") {
		t.Fatalf("the pushed branch holds:\n%s", files)
	}
}

func referenceFetchTime(t *testing.T, prompt, commit string) string {
	t.Helper()
	_, tail, ok := strings.Cut(prompt, "`acme/gadgets` at commit `"+commit+"`, fetched as the tip of `refs/heads/main` at ")
	if !ok {
		t.Fatalf("no upstream branch and fetch time for %s in %s", commit, prompt)
	}
	stamp, _, _ := strings.Cut(tail, " ")
	if at, err := time.Parse(time.RFC3339Nano, stamp); err != nil || at.IsZero() {
		t.Fatalf("invalid reference fetch time %q", stamp)
	}
	return stamp
}

func TestABuilderEndsItsTurnToReadAProjectAndStartsAgainWithIt(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	gadgets := f.gadgets()
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	type seen struct{ prompt, readme, unknown, opened string }
	var mu sync.Mutex
	var builds []seen
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		data, err := os.ReadFile(filepath.Join(req.View, flow.ReferencesDir, "gadgets", "README"))
		s := seen{prompt: req.Prompt, readme: strings.TrimSpace(string(data))}
		if err != nil {
			s.readme = "absent"
			if err := os.WriteFile(filepath.Join(req.View, "notes.txt"), []byte("written before asking\n"), 0600); err != nil {
				return "", err
			}
			s.unknown = call(t, req, "open_project", map[string]string{"project": "sprockets"})
			s.opened = call(t, req, "open_project", map[string]string{"project": "gadgets"})
			mu.Lock()
			builds = append(builds, s)
			mu.Unlock()
			return "I need the gadgets API.", nil
		}
		mu.Lock()
		builds = append(builds, s)
		mu.Unlock()
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("built\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + ".txt."})
		return "Done.", nil
	})
	_, workstream := f.handIn("uploads-open-project")
	f.answer(f.card("ratify"), "ratify", "")
	sealedAt := git(t, "-C", filepath.Join(f.remotes, "acme", "gadgets.git"), "rev-parse", "main")
	f.card("deliver")

	mu.Lock()
	defer mu.Unlock()
	if len(builds) != 3 {
		t.Fatalf("the builders had %d turns, want three: one that asked for the project, the same one again, and the second unit's", len(builds))
	}
	first, again, later := builds[0], builds[1], builds[2]
	if first.readme != "absent" || !strings.Contains(first.prompt, "## Projects you can ask to read") || !strings.Contains(first.prompt, "- `gadgets` (`acme/gadgets`)") {
		t.Fatalf("the first builder read gadgets as %q and its task says:\n%s", first.readme, first.prompt)
	}
	if !strings.Contains(first.unknown, "Refused: ") || !strings.Contains(first.unknown, "the ones you can are gadgets") {
		t.Fatalf("opening a project that is not registered was answered: %s", first.unknown)
	}
	if !strings.Contains(first.opened, "End your turn now") {
		t.Fatalf("opening gadgets was answered: %s", first.opened)
	}
	for which, turn := range map[string]seen{"asked again": again, "of the second unit": later} {
		referenceFetchTime(t, turn.prompt, sealedAt)
		if turn.readme != "gadgets" || !strings.Contains(turn.prompt, "`"+flow.ReferencesDir+"/gadgets/`: `acme/gadgets` at commit `"+sealedAt+"`") || strings.Contains(turn.prompt, "## Projects you can ask to read") {
			t.Fatalf("the builder turn %s read gadgets as %q and its task says:\n%s", which, turn.readme, turn.prompt)
		}
	}
	b := f.board()
	group, _ := subject(b, "workgroup", "")
	var held flow.WorkgroupData
	if err := group.Decode(&held); err != nil || len(held.References) != 1 || held.References[0] != gadgets {
		t.Fatalf("the workgroup's references are %v, want gadgets: %v", held.References, err)
	}
	if data, err := flow.Workstream(findSubject(b, workstream)); err != nil || data.Seal.References[gadgets] != sealedAt {
		t.Fatalf("the seal pins gadgets at %+v, want %s: %v", data.Seal, sealedAt, err)
	}
	for _, d := range b.Decisions {
		if d.Kind != "deliver" {
			t.Fatalf("opening a project opened a %s decision: %s", d.Kind, d.Question)
		}
	}
	if managed := f.agents.turnsOf("manage"); len(managed) != 2 {
		t.Fatalf("the manager had %d turns, want the two that recommend ratification and delivery", len(managed))
	}
	opened := string(f.request(http.MethodGet, "/history/"+workstream+"?kind=reference-opened", nil, http.StatusOK))
	if strings.Count(opened, `"kind":"reference-opened"`) != 1 || !strings.Contains(opened, `"reference":"gadgets"`) || !strings.Contains(opened, `"commit":"`+sealedAt+`"`) || !strings.Contains(opened, `"role":"builder"`) {
		t.Fatalf("the history of opened references: %s", opened)
	}
	boundary := f.timingSpans(collector, "decision-timing", map[string]string{
		"event": "gate-applies", "gate_kind": "storage-repair", "timing_bounds": "event",
		"subject_kind": "workgroup", "subject": group.ID, "workgroup": group.ID, "project": gadgets,
	}, 1)[0]
	reference := f.timingSpans(collector, "reference-opened", map[string]string{"workstream": workstream, "reference_project": gadgets}, 1)[0]
	if boundary.EndTimeUnixNano != reference.EndTimeUnixNano {
		t.Fatalf("reference gate applicability was not recorded when the project was opened: %+v", boundary)
	}
	ended := string(f.request(http.MethodGet, "/history/"+workstream+"?kind=turn", nil, http.StatusOK))
	if strings.Count(ended, `"outcome":"opened"`) != 1 {
		t.Fatalf("the history does not show one turn that ended by opening a project: %s", ended)
	}
	pr := f.host.pull(1)
	if files := git(t, "-C", f.upstream, "ls-tree", "-r", "--name-only", pr.Head); strings.Contains(files, flow.ReferencesDir) || !strings.Contains(files, "notes.txt") {
		t.Fatalf("the pushed branch does not keep what the builder wrote before it asked, or holds the reference:\n%s", files)
	}
}

func TestAnArchitectEndsItsDraftToReadAProjectAndDraftsWithIt(t *testing.T) {
	f := newFactory(t, nil)
	f.gadgets()
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.mu.Lock()
	draft := f.agents.scripts["draft"]
	f.agents.mu.Unlock()
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		if _, err := os.Stat(filepath.Join(req.View, flow.ReferencesDir, "gadgets", "README")); err != nil {
			call(t, req, "open_project", map[string]string{"project": "gadgets"})
			return "I need the gadgets API to plan this.", nil
		}
		return draft(t, req)
	})
	f.handIn("uploads-architect-opens")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	if drafts := f.agents.turnsOf("draft"); len(drafts) != 2 || !strings.Contains(drafts[1].Prompt, "`"+flow.ReferencesDir+"/gadgets/`: `acme/gadgets` at commit `") {
		t.Fatalf("the architect had %d draft turns, want one that asked and one that drafted with gadgets in its view", len(drafts))
	}
	for _, build := range f.agents.turnsOf("implement") {
		if !strings.Contains(build.Prompt, "`"+flow.ReferencesDir+"/gadgets/`: `acme/gadgets` at commit `") {
			t.Fatalf("a builder was not given the project the architect opened:\n%s", build.Prompt)
		}
	}
}
