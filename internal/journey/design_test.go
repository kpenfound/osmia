package journey

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestADesignSessionsBriefStartsTheWorkAndLeavesWithIt(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, "Uploads keep failing on trains.") {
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

	stale := string(f.request(http.MethodPost, "/design/"+session+"/start", map[string]int{"revision": 7}, http.StatusConflict))
	if !strings.Contains(stale, "revision 1, not the revision 7 you saw") {
		t.Fatalf("starting from a brief the owner did not see: %s", stale)
	}
	f.post("/design/"+session+"/start", map[string]int{"revision": 1}, http.StatusAccepted)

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
