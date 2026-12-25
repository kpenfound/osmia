package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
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
	if len(f.agents.turnsOf("implement")) != 2 || len(f.agents.turnsOf("review-unit")) != 0 || !strings.HasSuffix(pr.Body, builderNotice) {
		t.Fatalf("expected two builders and a branch review with verification disclosure: %s", pr.Body)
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
		{`{"name":"widgets","upstream":"group/subgroup/widgets","base_branch":"main"}`, "upstream must be an owner/repository name"},
		{`{"name":"widgets","upstream":"group/subgroup/widgets","base_branch":"main","host":"github"}`, "upstream must be an owner/repository name"},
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

type askedCI struct {
	pushed atomic.Pointer[flow.PushedCommit]
}

func (ci *askedCI) Host() string { return flow.GitLabHost }

func (ci *askedCI) Statuses(_ context.Context, pushed flow.PushedCommit) (flow.CheckResult, error) {
	ci.pushed.Store(&pushed)
	return flow.CheckResult{State: "passed"}, nil
}

func (ci *askedCI) last() flow.PushedCommit {
	if pushed := ci.pushed.Load(); pushed != nil {
		return *pushed
	}
	return flow.PushedCommit{}
}

func TestAProjectInNestedGitLabGroupsDeliversFromItsForkToItsUpstream(t *testing.T) {
	for _, tc := range []struct{ name, upstream, fork string }{
		{"the fork ends with the upstream path", "group/subgroup/widgets", "me/group/subgroup/widgets"},
		{"the upstream ends with the fork path", "group/subgroup/widgets", "subgroup/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := emptyFactory(t)
			remotes := filepath.Join(filepath.Dir(f.root), "gitlab")
			upstream, fork := filepath.Join(remotes, tc.upstream+".git"), filepath.Join(remotes, tc.fork+".git")
			git(t, "init", "--quiet", "--bare", "-b", "main", upstream)
			git(t, "init", "--quiet", "--bare", "-b", "main", fork)
			blob := gitWithInput(t, "widgets\n", "-C", upstream, "hash-object", "-w", "--stdin")
			tree := gitWithInput(t, "100644 blob "+blob+"\tREADME\n", "-C", upstream, "mktree")
			git(t, "-C", upstream, "update-ref", "HEAD", git(t, "-C", upstream, "commit-tree", tree, "-m", "Widgets"))
			ci := &askedCI{}
			f.gitlab = &gitlab{git: workspace.Host{BaseURL: remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: ci}
			f.start(journeyConfig(nil))
			registered := mustSubject(t, f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "widgets", ProjectData: flow.ProjectData{Host: flow.GitLabHost, Upstream: tc.upstream, Fork: tc.fork, BaseBranch: "main", CI: gitlabCI}}, http.StatusCreated))
			if data := projectData(t, registered); data.Upstream != tc.upstream || data.Fork != tc.fork {
				t.Fatalf("registration kept upstream %q and fork %q", data.Upstream, data.Fork)
			}

			f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
			f.post("/handin", flow.HandIn{Key: "nested", Projects: []string{registered.ID}, Brief: "# Resumable uploads"}, http.StatusAccepted)
			f.answer(f.card("ratify"), "ratify", "")
			f.card("deliver")

			repository := filepath.Join(f.root, "repositories", registered.ID+".git")
			for remote, want := range map[string]string{"upstream": upstream, "fork": fork} {
				if url := git(t, "-C", repository, "config", "remote."+remote+".url"); url != want {
					t.Errorf("the %s remote is %s, want %s", remote, url, want)
				}
			}
			pr := f.gitlab.host.pull(1)
			if pr.HeadRepository != tc.fork || !strings.Contains(pr.URL, "/"+tc.upstream+"/") {
				t.Errorf("merge request: %+v", pr)
			}
			if asked, want := ci.last(), (flow.PushedCommit{Repository: tc.fork, Upstream: tc.upstream, Commit: git(t, "-C", fork, "rev-parse", pr.Head)}); asked != want {
				t.Errorf("CI was asked about %+v, want %+v", asked, want)
			}
			if branches := git(t, "-C", fork, "branch", "--format=%(refname:short)"); branches != pr.Head {
				t.Errorf("fork branches: %s, want %s", branches, pr.Head)
			}
			if branches := git(t, "-C", upstream, "branch", "--format=%(refname:short)"); branches != "main" {
				t.Errorf("upstream branches: %s", branches)
			}
		})
	}
}

func TestRepositoryPathsAreCheckedByTheSelectedHost(t *testing.T) {
	f := emptyFactory(t)
	f.start(journeyConfig(nil))
	register := func(host, upstream, fork string, status int) string {
		t.Helper()
		return string(f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "widgets", ProjectData: flow.ProjectData{Host: host, Upstream: upstream, Fork: fork, BaseBranch: "main"}}, status))
	}
	if reply := register(flow.GitLabHost, "group/subgroup/widgets", "", http.StatusConflict); !strings.Contains(reply, "host is github") {
		t.Errorf("a nested path on an unconfigured host: %s", reply)
	}
	f.stop()

	f.gitlab = &gitlab{git: workspace.Host{BaseURL: f.remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: statuses{flow.GitLabHost}}
	f.start(journeyConfig(nil))
	for _, path := range []string{"group/subgroup/widgets", "widgets", "https://gitlab.com/group/widgets"} {
		if reply := register("bitbucket", path, "", http.StatusConflict); !strings.Contains(reply, "host is github or gitlab") {
			t.Errorf("an unknown host with %s: %s", path, reply)
		}
	}
	malformed := []string{
		"https://gitlab.com/group/widgets", "git@gitlab.com:group/widgets", "widgets", "group//widgets", "/group/widgets", "group/widgets/",
		"./widgets", "group/./widgets", "group/../widgets", "../widgets", "group/.", "group/..", "group/bad name", " group/widgets", "group/widgets\n", "-group/widgets", "group/-widgets", "group/-/widgets",
		"group/subgroup/widgets.git", "group/widgets.GIT", "group/widgets?ref=main",
	}
	for _, path := range malformed {
		for field, reply := range map[string]string{
			"upstream": register("gitlab", path, "", http.StatusBadRequest),
			"fork":     register("gitlab", "group/widgets", path, http.StatusBadRequest),
		} {
			if !strings.Contains(reply, field+" must be a namespace/project path") {
				t.Errorf("%s %q: %s", field, path, reply)
			}
		}
	}
	if projects := f.board().Subjects; len(projects) != 0 {
		t.Fatalf("refused registrations created %+v", projects)
	}
	long := strings.Repeat("a", 60) + "/sub_group/.dotted/widgets-2.0"
	created := mustSubject(t, []byte(register(flow.GitLabHost, long, "", http.StatusCreated)))
	changed := mustSubject(t, f.request(http.MethodPatch, "/projects/"+created.ID, map[string]string{"fork": "me/group/widgets"}, http.StatusOK))
	if data := projectData(t, changed); data.Upstream != long || data.Fork != "me/group/widgets" {
		t.Errorf("the project's repositories are %q and %q", data.Upstream, data.Fork)
	}
	if reply := string(f.request(http.MethodPatch, "/projects/widgets", map[string]string{"fork": "widgets"}, http.StatusBadRequest)); !strings.Contains(reply, "fork must be a namespace/project path") {
		t.Errorf("changing the fork to a malformed path: %s", reply)
	}
}
