package journey

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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
			look(req)
			if then != nil {
				then()
			}
			return script(t, req)
		})
	}
	watch("draft", nil)
	watch("review-unit", nil)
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
		moved.Do(func() {
			scratch := filepath.Join(filepath.Dir(f.clone), "gadgets-scratch")
			if err := os.WriteFile(filepath.Join(scratch, "README"), []byte("gadgets, changed upstream\n"), 0600); err != nil {
				t.Error(err)
			}
			git(t, "-C", scratch, "commit", "--quiet", "-am", "upstream: README")
			git(t, "-C", scratch, "push", "--quiet", filepath.Join(filepath.Dir(f.clone), "remotes", "acme", "gadgets.git"), "main")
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
	sealedAt := git(t, "-C", filepath.Join(filepath.Dir(f.clone), "remotes", "acme", "gadgets.git"), "rev-parse", "main")
	f.post("/design/"+session+"/start", map[string]any{"revision": 1, "plan": true}, http.StatusAccepted)
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")

	mu.Lock()
	defer mu.Unlock()
	for _, turn := range []string{"draft architect", "implement resume", "implement dedupe", "review-unit resume", "review-unit dedupe", "review-final final"} {
		if read[turn] != "gadgets" {
			t.Errorf("the %s turn read the reference project's README as %q, want it as it was when the work was sealed; turns read %v", turn, read[turn], read)
		}
	}
	for _, turnType := range []string{"draft", "implement", "review-unit"} {
		if !strings.Contains(prompts[turnType], "`"+flow.ReferencesDir+"/gadgets/`: `acme/gadgets` at commit `"+sealedAt+"`") {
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
