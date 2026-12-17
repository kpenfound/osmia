package journey

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestADesignSessionsBriefStartsTheWorkAndLeavesWithIt(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt+req.History, "Uploads keep failing on trains.") {
			t.Errorf("the designer was not given the owner's message:\n%s", req.Prompt)
		}
		call(t, req, "draft_brief", map[string]any{"title": "Uploads survive a dropped connection", "brief": "# Uploads survive a dropped connection\n\nResume from the last acknowledged chunk. Rejected: restarting the upload.", "projects": []string{"widgets"}})
		return "I drafted a brief: resume from the last acknowledged chunk.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Uploads keep failing on trains."}, http.StatusAccepted)
	f.eventually("the designer's reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I drafted a brief")
	})

	f.post("/design/"+session+"/message", map[string]string{"text": "Keep the chunk size too."}, http.StatusAccepted)
	f.eventually("the designer's second turn knows the first exchange", func(server.Board) bool {
		turns := f.agents.turnsOf("design")
		return len(turns) == 2 && strings.Contains(turns[1].Prompt, "Keep the chunk size too.") &&
			strings.Contains(turns[1].History, "Uploads keep failing on trains.") && strings.Contains(turns[1].History, "I drafted a brief")
	})
	f.eventually("the designer's second reply", func(server.Board) bool {
		return strings.Count(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I drafted a brief") == 2
	})

	stale := string(f.request(http.MethodPost, "/design/"+session+"/start", map[string]int{"revision": 7}, http.StatusConflict))
	if !strings.Contains(stale, "revision 2, not the revision 7 you saw") {
		t.Fatalf("starting from a brief the owner did not see: %s", stale)
	}
	f.post("/design/"+session+"/start", map[string]any{"revision": 2, "plan": true}, http.StatusAccepted)

	ratify := f.card("ratify")
	drafts := f.agents.turnsOf("draft")
	if len(drafts) == 0 || !strings.Contains(drafts[0].Prompt, "Rejected: restarting the upload.") {
		t.Fatal("the architect did not draft from the session's brief")
	}
	if group, _ := subject(f.board(), "workgroup", ""); group.Name != "Uploads survive a dropped connection" {
		t.Fatalf("the started workgroup is titled %q", group.Name)
	}
	transcript := string(f.request(http.MethodGet, "/documents/"+ratify.Workgroup+"/design-transcript.md", nil, http.StatusOK))
	if !strings.Contains(transcript, "Owner: Uploads keep failing on trains.") {
		t.Fatalf("the workgroup's design transcript: %s", transcript)
	}
	f.answer(ratify, "ratify", "")
	f.answer(f.card("deliver"), "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.host.merge(1)
	f.eventually("the design session deleted with its workgroup", func(b server.Board) bool {
		_, session := subject(b, "design", "")
		_, group := subject(b, "workgroup", "")
		return !session && !group
	})
}

func TestTheDesignersBriefTitleIsTrimmedAndHoldsNoLineFeed(t *testing.T) {
	f := newFactory(t, nil)
	type answer struct{ title, reply string }
	answers := make(chan []answer, 2)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		titles := []string{"  Spaced title \t", "Two\nlines", strings.Repeat("a", 201)}
		if len(f.agents.turnsOf("design")) > 1 {
			titles = []string{" Carriage\rreturn\r\n"}
		}
		var got []answer
		for _, title := range titles {
			got = append(got, answer{title, call(t, req, "draft_brief", map[string]any{"title": title, "brief": "# Resumable uploads"})})
		}
		answers <- got
		return "Drafted.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	named := func(want string) {
		t.Helper()
		f.eventually("the session named "+want, func(b server.Board) bool { s, _ := subject(b, "design", ""); return s.ID == session && s.Name == want })
	}

	f.post("/design/"+session+"/message", map[string]string{"text": "Name it."}, http.StatusAccepted)
	first := <-answers
	for i, recorded := range []bool{true, false, false} {
		if got := strings.Contains(first[i].reply, "recorded as revision"); got != recorded {
			t.Errorf("the title %q was answered %q", first[i].title, first[i].reply)
		}
	}
	named("Spaced title")

	f.post("/design/"+session+"/message", map[string]string{"text": "Rename it."}, http.StatusAccepted)
	if second := <-answers; !strings.Contains(second[0].reply, "recorded as revision 2") {
		t.Errorf("the title %q was answered %q", second[0].title, second[0].reply)
	}
	named("Carriage\rreturn")
}

func TestADesignerOpensAProjectToReadItBeforeNamingItInTheBrief(t *testing.T) {
	f := newFactory(t, nil)
	f.gadgets()
	f.post("/projects", server.ProjectRequest{Name: "lost", ProjectData: flow.ProjectData{Upstream: "acme/lost", BaseBranch: "main"}}, http.StatusCreated)
	readme := func(req turns.Request, project string) string {
		data, err := os.ReadFile(filepath.Join(req.View, project, "README"))
		if err != nil {
			return "absent"
		}
		return strings.TrimSpace(string(data))
	}
	type seen struct{ prompt, widgets, before, unopened, opened, after, lost, brief string }
	turnsSeen := make(chan seen, 2)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		s := seen{prompt: req.Prompt, widgets: readme(req, "widgets"), before: readme(req, "gadgets")}
		if s.before == "absent" {
			s.unopened = call(t, req, "draft_brief", map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads", "projects": []string{"widgets", "gadgets"}})
			s.opened = call(t, req, "open_project", map[string]string{"project": "gadgets"})
			s.lost = call(t, req, "open_project", map[string]string{"project": "lost"})
		}
		s.after = readme(req, "gadgets")
		s.brief = call(t, req, "draft_brief", map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nBoth projects store chunks.", "projects": []string{"widgets", "gadgets"}})
		turnsSeen <- s
		return "Read gadgets: it stores chunks too.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Which projects does resumable upload touch?"}, http.StatusAccepted)

	first := <-turnsSeen
	if first.widgets != "widgets" || first.before != "absent" || !strings.Contains(first.prompt, "`gadgets` (`acme/gadgets`) is not open") {
		t.Fatalf("at the start the designer sees widgets %q and gadgets %q, and its task says:\n%s", first.widgets, first.before, first.prompt)
	}
	if !strings.Contains(first.unopened, "gadgets is not open") {
		t.Fatalf("naming a project the designer had not opened was answered: %s", first.unopened)
	}
	if !strings.Contains(first.opened, "gadgets is open") || first.after != "gadgets" {
		t.Fatalf("opening gadgets answered %q and its README then read %q", first.opened, first.after)
	}
	if !strings.Contains(first.lost, "lost could not be read") {
		t.Fatalf("opening a project whose upstream is missing answered: %s", first.lost)
	}
	if !strings.Contains(first.brief, "recorded as revision") {
		t.Fatalf("the brief naming the opened project was answered: %s", first.brief)
	}

	f.post("/design/"+session+"/message", map[string]string{"text": "Anything else?"}, http.StatusAccepted)
	second := <-turnsSeen
	if second.before != "gadgets" || !strings.Contains(second.prompt, "`gadgets` (`acme/gadgets`: gadgets) is open at `gadgets/`") {
		t.Fatalf("on the next turn the opened project reads %q and the task says:\n%s", second.before, second.prompt)
	}
}

func TestADesignerSearchesTheWebAndReadsAPageThroughTheService(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	exa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, r.Header.Get("x-api-key")+" "+r.URL.Path+" "+string(body))
		mu.Unlock()
		switch {
		case r.URL.Path == "/search":
			fmt.Fprint(w, `{"results":[{"title":"Backpressure for agents","url":"https://example.test/backpressure","publishedDate":"2026-03-04T00:00:00.000Z","highlights":["Checks push back on the agent."]}]}`)
		case strings.Contains(string(body), "missing"):
			fmt.Fprint(w, `{"results":[],"statuses":[{"id":"https://example.test/missing","status":"error","error":{"tag":"CRAWL_NOT_FOUND","httpStatusCode":404}}]}`)
		default:
			fmt.Fprint(w, `{"results":[{"title":"Backpressure for agents","url":"https://example.test/backpressure","text":"An agent needs a signal that pushes back."}],"statuses":[{"id":"https://example.test/backpressure","status":"success"}]}`)
		}
	}))
	t.Cleanup(exa.Close)
	t.Setenv("JOURNEY_EXA_KEY", "exa-secret")
	f := newFactory(t, func(c *config.Config) {
		c.Research = config.Research{Provider: config.ResearchExa, URL: exa.URL, APIKeyEnv: "JOURNEY_EXA_KEY"}
	})
	var found, page, missing string
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		if req.Type.Web {
			t.Error("a session that has the service's web tools was also asked for its agent's own")
		}
		found = call(t, req, "web_search", map[string]any{"query": "agent backpressure", "results": 3})
		page = call(t, req, "web_read", map[string]string{"url": "https://example.test/backpressure"})
		missing = call(t, req, "web_read", map[string]string{"url": "https://example.test/missing"})
		return "I read the source.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Research backpressure."}, http.StatusAccepted)
	f.eventually("the designer's reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I read the source.")
	})

	if !strings.Contains(found, "1. Backpressure for agents") || !strings.Contains(found, "https://example.test/backpressure") || !strings.Contains(found, "Published 2026-03-04") || !strings.Contains(found, "> Checks push back on the agent.") {
		t.Errorf("the search answered:\n%s", found)
	}
	if !strings.Contains(page, "# Backpressure for agents") || !strings.Contains(page, "An agent needs a signal that pushes back.") {
		t.Errorf("the page read answered:\n%s", page)
	}
	if !strings.Contains(missing, "The page was not read") || !strings.Contains(missing, "CRAWL_NOT_FOUND (HTTP 404)") {
		t.Errorf("a page that could not be read answered:\n%s", missing)
	}
	mu.Lock()
	sent := strings.Join(asked, "\n")
	mu.Unlock()
	if len(asked) != 3 || strings.Count(sent, "exa-secret /") != 3 || !strings.Contains(sent, `/search {"contents":{"highlights":{"maxCharacters":1200}},"numResults":3,"query":"agent backpressure","type":"auto"}`) ||
		!strings.Contains(sent, `/contents {"text":{"maxCharacters":60000},"urls":["https://example.test/backpressure"]}`) {
		t.Errorf("the service asked Exa:\n%s", sent)
	}
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"web":"exa"`) {
		t.Errorf("the health of a factory with a web key: %s", health)
	}
	history := string(f.request(http.MethodGet, "/history/"+session+"?kind=research", nil, http.StatusOK))
	for _, want := range []string{`"summary":"web_search: agent backpressure"`, `"summary":"web_read: https://example.test/backpressure"`, `CRAWL_NOT_FOUND`} {
		if !strings.Contains(history, want) {
			t.Errorf("the design session's history lacks %s:\n%s", want, history)
		}
	}
}

func TestWithTheAgentWebProviderATurnWithWebAccessIsLeftToItsAgentsOwnWebTools(t *testing.T) {
	t.Setenv("EXA_API_KEY", "an-unused-key")
	f := newFactory(t, nil)
	var web bool
	var offered []string
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		web = req.Type.Web
		for _, tool := range req.Tools {
			offered = append(offered, tool.Name)
		}
		return "Searched with my own tools.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Research backpressure."}, http.StatusAccepted)
	f.eventually("the designer's reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "Searched with my own tools.")
	})
	if !web || slices.Contains(offered, "web_search") || slices.Contains(offered, "web_read") {
		t.Fatalf("with the agent web provider the session was asked for its agent's web tools = %v and offered %v", web, offered)
	}
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"web":"agent"`) || !strings.Contains(health, `"sandbox":"confined"`) || !strings.Contains(health, `"jev":"off"`) {
		t.Fatalf("the health of a factory that sets no provider and no Jev: %s", health)
	}
}

func TestAnImmediateStartWithNoPlanIsPlannedWhenItCannotBeBuiltStraightFromTheBrief(t *testing.T) {
	cases := []struct {
		name    string
		several bool
		brief   map[string]any
		direct  bool
	}{
		{"a kind that is always planned", false, map[string]any{"title": "Faster uploads", "brief": "# Faster uploads\n\nLower upload latency.", "kind": "hill-climb"}, false},
		{"work in several projects", true, map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nBoth projects store chunks.", "projects": []string{"widgets", "gadgets"}}, false},
		{"a kind with a direct form", false, map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nUploads should survive a dropped connection."}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFactory(t, nil)
			projects := []string{f.project}
			if c.several {
				projects = append(projects, f.gadgets())
			}
			f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
				if c.several {
					call(t, req, "open_project", map[string]string{"project": "gadgets"})
				}
				call(t, req, "draft_brief", c.brief)
				return "I drafted the brief.", nil
			})
			session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
			f.post("/design/"+session+"/message", map[string]string{"text": "Uploads keep failing."}, http.StatusAccepted)
			f.eventually("the designer's reply", func(server.Board) bool {
				return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I drafted the brief.")
			})

			f.post("/design/"+session+"/start", map[string]any{"revision": 1, "plan": false}, http.StatusAccepted)
			b := f.board()
			design, _ := byID(b, session)
			id := designData(t, design).Workgroup
			group, ok := byID(b, id)
			if !ok || group.Kind != "workgroup" {
				t.Fatalf("the started design %s points to %q, which is not a workgroup on the board", session, id)
			}
			var started []string
			for _, m := range members(b, group.ID) {
				data, err := flow.Workstream(m)
				if err != nil {
					t.Fatal(err)
				}
				if data.Direct != c.direct || !c.direct && m.State != "handed" {
					t.Errorf("member %s in %s is %s with %+v, want direct %v", m.ID, m.Project, m.State, data, c.direct)
				}
				started = append(started, m.Project)
			}
			slices.Sort(started)
			slices.Sort(projects)
			if !slices.Equal(started, projects) {
				t.Fatalf("the started workgroup %q has members in %v, want one in each of %v", group.Name, started, projects)
			}
		})
	}
}
