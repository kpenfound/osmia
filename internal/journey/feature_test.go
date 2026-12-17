package journey

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func reviewSkills(c *config.Config) {
	c.Roles["reviewer"] = config.Role{Profile: "default", Skills: []string{"review"}}
	c.Turns = map[string]config.Turn{
		"review-unit":  {Skills: []string{"unit"}},
		"review-final": {Skills: []string{"writing", "prose"}},
	}
}

func TestAFeatureGoesFromHandInToAMergedPullRequestAndLeavesNothingBehind(t *testing.T) {
	f := newFactory(t, reviewSkills)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	const body = "An interrupted upload resumes from its last acknowledged chunk.\n\nCloses #123\n\n1. Send a chunk twice.\n2. Check that only **1** copy was stored.\n"
	f.agents.on("review-final", func(t *testing.T, req turns.Request) (string, error) {
		draft := f.host.pull(1)
		if draft.Title != "Resumable uploads" || draft.Body != `This branch contains 2 commits for "Resumable uploads".` {
			t.Errorf("first draft %q:\n%s", draft.Title, draft.Body)
		}
		if !slices.Equal(req.Skills, []string{"review", "writing", "prose"}) {
			t.Errorf("final review skills %v", req.Skills)
		}
		for _, mapping := range []string{"Add resume (criteria 1)", "Add dedupe (criteria 2)"} {
			if !strings.Contains(req.Prompt, mapping) {
				t.Errorf("final review lacks %q:\n%s", mapping, req.Prompt)
			}
		}
		call(t, req, "final_report", map[string]string{"summary": "Uploads resume and duplicates are dropped.", "title": "Resume interrupted uploads", "body": body})
		return "Reviewed.", nil
	})

	handed := f.post("/handin", flow.HandIn{Key: "uploads-1", Projects: []string{f.project}, Brief: "# Resumable uploads\n\nUploads should survive a dropped connection."}, http.StatusAccepted)
	workstream := handed["workstreams"].([]any)[0].(string)
	workgroup := handed["workgroup"].(string)

	ratify := f.card("ratify")
	if ratify.Subject != workgroup || !strings.Contains(ratify.Recommendation, "covers both criteria") {
		t.Fatalf("ratify card %+v", ratify)
	}
	if _, built := subject(f.board(), "unit", ""); built {
		t.Fatal("units exist before the owner ratified")
	}
	f.answer(ratify, "ratify", "")

	deliver := f.card("deliver")
	for _, built := range f.agents.turnsOf("implement") {
		own := built.Turn.Thread[strings.LastIndex(built.Turn.Thread, "/")+1:]
		other := map[string]string{"resume": "dedupe", "dedupe": "resume"}[own]
		if !strings.Contains(built.Prompt, "## The other units of the plan") || !strings.Contains(built.Prompt, "- "+other+" (") || strings.Contains(built.Prompt, "- "+own+" (") {
			t.Fatalf("the builder of %s was not shown the plan's other unit, %s:\n%s", own, other, built.Prompt)
		}
	}
	if deliver.Subject != workstream || !strings.Contains(deliver.Recommendation, "Uploads resume after a dropped connection") {
		t.Fatalf("deliver card %+v", deliver)
	}
	f.eventually("the draft pull request carrying the final reviewer's title and description", func(server.Board) bool {
		return f.host.pull(1).Title == "Resume interrupted uploads"
	})
	pr := f.host.pull(1)
	if pr.Number != 1 || !pr.Draft || pr.Base != "main" {
		t.Fatalf("draft pull request %+v", pr)
	}
	if pr.Body != body {
		t.Fatalf("pull request body %q", pr.Body)
	}
	if final := f.agents.turnsOf("review-final"); len(final) != 1 || final[0].Turn.Role != "reviewer" {
		t.Fatalf("the final review ran as %+v, not as one reviewer turn", final)
	}
	log := git(t, "-C", f.upstream, "log", "--format=%s", "main.."+pr.Head)
	if log != "Add dedupe\nAdd resume" {
		t.Fatalf("pushed commits:\n%s", log)
	}
	for _, file := range []string{"resume.txt", "dedupe.txt"} {
		if out := git(t, "-C", f.upstream, "show", pr.Head+":"+file); !strings.Contains(out, "built by") {
			t.Fatalf("%s on the pushed branch: %q", file, out)
		}
	}
	if f.checks.runs != 2 {
		t.Fatalf("%d check runs for two units", f.checks.runs)
	}
	reviews := f.agents.turnsOf("review-unit")
	if len(reviews) != 2 {
		t.Fatalf("%d unit reviews", len(reviews))
	}
	for _, review := range reviews {
		if !slices.Equal(review.Skills, []string{"review", "unit"}) {
			t.Errorf("unit review skills %v", review.Skills)
		}
	}
	if diff, err := os.ReadFile(filepath.Join(reviews[0].View, "diff.patch")); err == nil {
		t.Fatalf("a reviewer's view outlived its turn: %s", diff)
	}

	if err := os.MkdirAll(filepath.Join(f.root, "sessions", reviews[0].Turn.ID+"-1"), 0700); err != nil {
		t.Fatal(err)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	if ready := f.host.pull(1); ready.Title != pr.Title || ready.Body != pr.Body {
		t.Fatalf("marking the pull request ready changed its text to %q:\n%s", ready.Title, ready.Body)
	}
	var answers struct {
		Events []struct {
			Body struct{ Decision, By, Question, Label string }
		}
	}
	if err := json.Unmarshal(f.request(http.MethodGet, "/history/"+workstream+"?kind=decision-answered", nil, http.StatusOK), &answers); err != nil {
		t.Fatal(err)
	}
	recorded := false
	for _, e := range answers.Events {
		if e.Body.Decision == deliver.ID && e.Body.By == "owner" {
			recorded = e.Body.Question == deliver.Question && e.Body.Label != ""
		}
	}
	if !recorded {
		t.Fatalf("the history does not say what the owner was asked and chose at delivery: %+v", answers.Events)
	}

	f.host.merge(1)
	f.eventually("the workstream deleted after its pull request merged", func(b server.Board) bool {
		for _, s := range b.Subjects {
			if s.Kind != "project" {
				return false
			}
		}
		return len(b.Decisions)+len(b.Turns)+len(b.Operations) == 0
	})
	for _, scope := range []string{workstream, workgroup} {
		if history := string(f.request(http.MethodGet, "/history/"+scope, nil, http.StatusOK)); !strings.Contains(history, `"events":[]`) {
			t.Fatalf("history of %s after deletion: %s", scope, history)
		}
	}
	f.eventually("the deleted workstream's files removed", func(server.Board) bool {
		for _, dir := range []string{filepath.Join(f.root, "blobs"), filepath.Join(f.root, "workspaces", f.project), filepath.Join(f.root, "views"), filepath.Join(f.root, "sessions")} {
			entries, err := os.ReadDir(dir)
			if err == nil && len(entries) != 0 {
				return false
			}
		}
		return true
	})
	if branches := git(t, "-C", f.upstream, "branch", "--list", "osmia/*"); branches == "" {
		t.Fatal("the owner's branch was removed from the remote")
	}
}
