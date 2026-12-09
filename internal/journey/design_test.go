package journey

import (
	"github.com/kpenfound/osmia/internal/flow"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	f.post("/design/"+session+"/start", map[string]int{"revision": 2}, http.StatusAccepted)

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

func TestADesignerReadsEveryRegisteredProjectAndIsToldOfOneItCannot(t *testing.T) {
	f := newFactory(t, nil)
	f.gadgets()
	f.post("/projects", server.ProjectRequest{Name: "lost", ProjectData: flow.ProjectData{Upstream: "acme/lost", Clone: f.clone, BaseBranch: "main"}}, http.StatusCreated)
	read := make(chan map[string]string, 1)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		found := map[string]string{"prompt": req.Prompt}
		for _, name := range []string{"widgets", "gadgets", "lost"} {
			data, err := os.ReadFile(filepath.Join(req.View, name, "README"))
			if err != nil {
				data = []byte("unreadable")
			}
			found[name] = strings.TrimSpace(string(data))
		}
		read <- found
		return "Read both.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Which projects does resumable upload touch?"}, http.StatusAccepted)

	found := <-read
	if found["widgets"] != "widgets" || found["gadgets"] != "gadgets" {
		t.Fatalf("the designer's view of the two projects: widgets %q, gadgets %q", found["widgets"], found["gadgets"])
	}
	if found["lost"] != "unreadable" || !strings.Contains(found["prompt"], "`lost`: could not be read") {
		t.Fatalf("the designer was not told that lost could not be read; its view of it is %q and its task says:\n%s", found["lost"], found["prompt"])
	}
	if !strings.Contains(found["prompt"], "This session's project is `widgets`") {
		t.Fatalf("the designer was not told which project is the session's:\n%s", found["prompt"])
	}
}
