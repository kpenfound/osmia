package journey

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestARegisteredProjectGoesFromDesignToADraftPullRequestFromItsFork(t *testing.T) {
	f := emptyFactory(t)
	f.upstream = filepath.Join(f.remotes, "sam_acme", "widgets.git")
	git(t, "init", "--quiet", "--bare", "-b", "release", f.upstream)
	blob := gitWithInput(t, "Widgets\n", "-C", f.upstream, "hash-object", "-w", "--stdin")
	tree := gitWithInput(t, "100644 blob "+blob+"\tREADME\n", "-C", f.upstream, "mktree")
	base := git(t, "-C", f.upstream, "commit-tree", tree, "-m", "Widgets")
	git(t, "-C", f.upstream, "update-ref", "HEAD", base)
	fork := filepath.Join(f.remotes, "alex_acme", "widgets.git")
	git(t, "init", "--quiet", "--bare", fork)

	f.start(journeyConfig(nil))
	project := f.post("/projects", map[string]string{
		"name": "widgets", "upstream": "sam_acme/widgets", "fork": "alex_acme/widgets", "base_branch": "release",
	}, http.StatusCreated)
	if _, ok := project["data"].(map[string]any)["clone"]; ok {
		t.Fatalf("project includes a checkout: %v", project)
	}
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		if readme, err := os.ReadFile(filepath.Join(req.View, "widgets", "README")); err != nil || string(readme) != "Widgets\n" {
			t.Errorf("designer's upstream README: %q, %v", readme, err)
		}
		call(t, req, "draft_brief", map[string]string{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nResume uploads without duplicating chunks."})
		return "Drafted the brief.", nil
	})
	f.agents.on("check-unit", func(t *testing.T, req turns.Request) (string, error) {
		if _, err := os.Stat(filepath.Join(req.View, "resume.txt")); err != nil {
			t.Error(err)
		}
		call(t, req, "check_result", map[string]any{"state": "passed", "commands": []map[string]any{{"command": "test -f resume.txt", "exit_code": 0}}})
		return "Checked.", nil
	})
	session := f.post("/design", map[string]any{"project": project["id"]}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Uploads keep failing."}, http.StatusAccepted)
	f.eventually("the designer's brief", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "Drafted the brief.")
	})
	f.post("/design/"+session+"/start", map[string]any{"revision": 1, "plan": true}, http.StatusAccepted)
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")
	pr := f.host.pull(1)
	if !pr.Draft || pr.HeadRepository != "alex_acme/widgets" || pr.Base != "release" || pr.URL != "https://github.test/sam_acme/widgets/pull/1" {
		t.Fatalf("draft pull request: %+v", pr)
	}
	if branches := git(t, "-C", f.upstream, "branch", "--format=%(refname:short)"); branches != "release" {
		t.Errorf("upstream branches: %s", branches)
	}
	if files := git(t, "-C", fork, "ls-tree", "-r", "--name-only", pr.Head); files != "README\ndedupe.txt\nresume.txt" {
		t.Errorf("files pushed to the fork: %s", files)
	}
	if checks := len(f.agents.turnsOf("check-unit")); checks != 2 {
		t.Errorf("got %d checks for two units", checks)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
}

func TestRegistrationRequiresGitHubNamesAndABaseBranchAndRefusesCheckouts(t *testing.T) {
	f := emptyFactory(t)
	f.start(journeyConfig(nil))
	for _, tc := range []struct{ body, reason string }{
		{`{"name":"widgets","upstream":"acme/widgets"}`, "base_branch"},
		{`{"name":"widgets","upstream":"acme/widgets","base_branch":"main","clone":"/src/widgets"}`, "no longer takes a checkout"},
		{`{"name":"widgets","upstream":"acme/widgets","base_branch":"main","clone":null}`, "no longer takes a checkout"},
		{`{"name":"widgets","upstream":"https://github.com/acme/widgets","base_branch":"main"}`, "owner/repository"},
		{`{"name":"widgets","upstream":"../widgets","base_branch":"main"}`, "owner/repository"},
		{`{"name":"widgets","upstream":"sam_acme/bad name","base_branch":"main"}`, "owner/repository"},
		{`{"name":"widgets","upstream":"acme/widgets","base_branch":"main","fork":"owner"}`, "owner/repository"},
		{`{"name":"widgets","upstream":"acme/widgets","base_branch":"main","fork":"owner/widgets/more"}`, "owner/repository"},
		{`{"name":"widgets","upstream":"acme/widgets","base_branch":"main","id":"p_bad-id"}`, "project id"},
	} {
		if reply := f.request(http.MethodPost, "/projects", json.RawMessage(tc.body), http.StatusBadRequest); !strings.Contains(string(reply), tc.reason) {
			t.Errorf("registration of %s: %s", tc.body, reply)
		}
	}
	if projects := f.board().Subjects; len(projects) != 0 {
		t.Fatalf("refused registrations created %+v", projects)
	}
}
