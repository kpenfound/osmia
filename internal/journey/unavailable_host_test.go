package journey

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

type gitServer struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func serveGit(t *testing.T, root, user, token string) *gitServer {
	t.Helper()
	backend := cgi.Handler{Path: filepath.Join(git(t, "--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=owner"}}
	s := &gitServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		if name, password, _ := r.BasicAuth(); name != user || password != token {
			http.Error(w, "wrong credential", http.StatusForbidden)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *gitServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.paths)
}

type pipeline struct{ passed atomic.Bool }

func (p *pipeline) Host() string { return flow.GitLabHost }

func (p *pipeline) Statuses(context.Context, flow.PushedCommit) (flow.CheckResult, error) {
	if p.passed.Load() {
		return flow.CheckResult{State: "passed"}, nil
	}
	return flow.CheckResult{State: "pending"}, nil
}

func TestAGitLabProjectWaitsUntouchedWhileTheServiceRunsWithoutItsHost(t *testing.T) {
	f := newFactory(t, nil)
	f.stop()
	gitlabRemotes := filepath.Join(filepath.Dir(f.root), "gitlab")
	labs, fork := filepath.Join(gitlabRemotes, "labs", "uploads.git"), filepath.Join(gitlabRemotes, "owner", "uploads.git")
	for _, repository := range []string{labs, fork} {
		if err := os.MkdirAll(filepath.Dir(repository), 0700); err != nil {
			t.Fatal(err)
		}
		git(t, "clone", "--quiet", "--bare", f.upstream, repository)
	}
	github := serveGit(t, f.remotes, workspace.GitHubUser, "github-token")
	gitlabServer := serveGit(t, gitlabRemotes, workspace.GitLabUser, "gitlab-token")
	f.gitHost = workspace.Host{BaseURL: github.URL, Token: "github-token"}
	ci := &pipeline{}
	configured := &gitlab{git: workspace.Host{BaseURL: gitlabServer.URL, Token: "gitlab-token", User: workspace.GitLabUser}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: ci}

	f.gitlab = configured
	f.start(journeyConfig(nil))
	project := flow.ProjectData{Host: flow.GitLabHost, Upstream: "labs/uploads", Fork: "owner/uploads", BaseBranch: "main", CI: gitlabCI}
	uploads := f.post("/projects", server.ProjectRequest{Name: "uploads", ProjectData: project}, http.StatusCreated)["id"].(string)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	handIn := func(key, project string, references ...string) string {
		return f.post("/handin", flow.HandIn{Key: key, Projects: []string{project}, References: references, Brief: "# " + key}, http.StatusAccepted)["workstreams"].([]any)[0].(string)
	}
	published := handIn("published", uploads)
	f.answer(f.card("ratify"), "ratify", "")
	checking := func(b server.Board) *store.Operation {
		for _, op := range b.Operations {
			if op.Action == "watch-checks" && op.Workstream == published && op.State == store.OperationPending {
				return &op
			}
		}
		return nil
	}
	f.eventually("the GitLab pipeline watched", func(b server.Board) bool { return checking(b) != nil })
	if err := f.server.SetPaused(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	queued := handIn("queued", uploads)
	reading := handIn("reading", f.project, uploads)
	f.stop()

	repository := filepath.Join(f.root, "repositories", uploads+".git")
	workspaces := filepath.Join(f.root, "workspaces", uploads)
	stray := filepath.Join(workspaces, "w_abandoned")
	git(t, "-C", repository, "worktree", "add", "--quiet", "--detach", stray, "refs/remotes/upstream/main")
	remotes := func() string { return git(t, "-C", repository, "config", "--get-regexp", `^remote\..*url$`) }
	saved := remotes()
	for _, url := range []string{gitlabServer.URL + "/labs/uploads.git", gitlabServer.URL + "/owner/uploads.git"} {
		if !strings.Contains(saved, url) {
			t.Fatalf("the saved remotes lack %s:\n%s", url, saved)
		}
	}
	savedRepository, savedWorkspaces := snapshotCheckout(t, repository), snapshotCheckout(t, workspaces)
	asked := len(gitlabServer.requests())

	var log bytes.Buffer
	f.gitlab, f.log = nil, &log
	f.start(journeyConfig(nil))
	if err := f.server.SetPaused(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	running := handIn("running", f.project)
	f.answer(f.card("ratify"), "ratify", "")
	if d := f.card("deliver"); d.Workstream != running {
		t.Fatalf("a deliver card on %s, want the GitHub project's %s", d.Workstream, running)
	}
	time.Sleep(300 * time.Millisecond)
	b := f.board()
	for _, d := range b.Decisions {
		if d.Workstream != running {
			t.Errorf("work that waits opened a %s decision on %s: %s %s", d.Kind, d.Subject, d.Question, d.Detail)
		}
	}
	if op := checking(b); op == nil || op.Attempts != 0 {
		t.Errorf("the check watch did not wait: %+v\n%s", op, f.describe())
	}
	for _, workstream := range []string{queued, reading} {
		at := slices.IndexFunc(b.Turns, func(turn store.Turn) bool { return turn.Workstream == workstream })
		if at < 0 || b.Turns[at].State != store.TurnQueued || b.Turns[at].Attempt != 0 {
			t.Errorf("the turn of %s did not wait:\n%s", workstream, f.describe())
		}
	}
	for name, use := range map[string]func(*workspace.Git) error{
		"fetch": func(g *workspace.Git) error { _, err := g.Fetch(t.Context(), "upstream", "main"); return err },
		"push": func(g *workspace.Git) error {
			return g.Push(t.Context(), "fork", strings.Repeat("0", 40), "refused", "")
		},
		"setup": func(g *workspace.Git) error { return g.Setup(t.Context()) },
		"prune": func(g *workspace.Git) error { return g.Prune(t.Context()) },
	} {
		for _, id := range []string{uploads, "p_new"} {
			if err := use(f.server.Flow.Git(id, project)); err == nil || !strings.Contains(err.Error(), "gitlab is not configured") {
				t.Errorf("%s on %s answered %v", name, id, err)
			}
		}
	}
	f.stop()
	if _, err := os.Lstat(filepath.Join(f.root, "repositories", "p_new.git")); !os.IsNotExist(err) {
		t.Errorf("a refused command created a repository: %v", err)
	}
	if got := remotes(); got != saved {
		t.Errorf("the remotes changed from\n%s\nto\n%s", saved, got)
	}
	if !maps.Equal(savedRepository, snapshotCheckout(t, repository)) || !maps.Equal(savedWorkspaces, snapshotCheckout(t, workspaces)) {
		t.Error("the repository or the workspaces of the waiting project changed")
	}
	if got := gitlabServer.requests(); len(got) != asked {
		t.Errorf("GitLab was asked for %v", got[asked:])
	}
	f.host.mu.Lock()
	all := append(github.requests(), f.host.asked...)
	f.host.mu.Unlock()
	if !slices.ContainsFunc(all, func(path string) bool { return strings.Contains(path, "acme/widgets") }) {
		t.Errorf("GitHub was not asked for its own project: %v", all)
	}
	for _, path := range all {
		if strings.Contains(path, "uploads") {
			t.Errorf("GitHub was asked for %s", path)
		}
	}
	if text := log.String(); strings.Count(text, "project waits for its repository host") != 1 || !strings.Contains(text, "name=uploads host=gitlab") {
		t.Errorf("the log does not say once that uploads waits for gitlab:\n%s", text)
	}

	read := make(chan string, 1)
	f.agents.mu.Lock()
	draft := f.agents.scripts["draft"]
	f.agents.mu.Unlock()
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		if req.Turn.Workstream == reading {
			content, err := os.ReadFile(filepath.Join(req.View, flow.ReferencesDir, "uploads", "README"))
			if err != nil {
				t.Error(err)
			}
			read <- string(content)
		}
		return draft(t, req)
	})
	ci.passed.Store(true)
	f.gitlab, f.log = configured, nil
	f.start(journeyConfig(nil))
	ratified := map[string]bool{}
	f.eventually("the waiting work delivered", func(b server.Board) bool {
		delivering := map[string]bool{}
		for _, d := range b.Decisions {
			switch {
			case d.Kind == "ratify" && d.Answerer == "owner" && !ratified[d.ID]:
				ratified[d.ID] = true
				f.answer(d, "ratify", "")
			case d.Kind == "deliver" && d.Answerer == "owner":
				delivering[d.Workstream] = true
			}
		}
		return delivering[published] && delivering[queued] && delivering[reading]
	})
	if content := <-read; content != "widgets\n" {
		t.Errorf("the reference project's README reads %q", content)
	}
	for number := 1; number <= 2; number++ {
		pr := configured.host.pull(number)
		if pr.HeadRepository != project.Fork || git(t, "-C", fork, "branch", "--list", pr.Head) == "" {
			t.Errorf("merge request %d is not on a branch of the fork: %+v", number, pr)
		}
	}
	f.eventually("the abandoned worktree removed", func(server.Board) bool {
		_, err := os.Stat(stray)
		return os.IsNotExist(err) && !strings.Contains(git(t, "-C", repository, "worktree", "list", "--porcelain"), stray)
	})
	if got := remotes(); got != saved {
		t.Errorf("the remotes changed after the host came back:\n%s", got)
	}
}

func TestABuilderWaitsWhileASiblingItReadsHasNoRepositoryHost(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.mu.Lock()
	implement := f.agents.scripts["implement"]
	f.agents.mu.Unlock()
	stopped := make(chan struct{})
	f.agents.on("implement", func(*testing.T, turns.Request) (string, error) {
		<-stopped
		return "", context.Canceled
	})
	_, first, second := f.sibling("uploads-hosts")
	f.answer(f.card("ratify"), "ratify", "")
	f.eventually("both members building", func(server.Board) bool {
		return f.sessions("implement", first) == 1 && f.sessions("implement", second) == 1
	})
	f.stop()
	close(stopped)
	f.agents.on("implement", implement)

	st, err := store.Open(t.Context(), f.root, f.now)
	if err != nil {
		t.Fatal(err)
	}
	attempts := map[string]int{}
	err = st.Update(t.Context(), func(tx *store.Tx) error {
		active, err := tx.Reader().ActiveTurns()
		if err != nil {
			return err
		}
		for _, turn := range active {
			attempts[turn.ID] = turn.Attempt
			if turn.State == store.TurnRunning {
				attempts[turn.ID]--
			}
		}
		ws, err := tx.Reader().Subject(second)
		if err != nil {
			return err
		}
		project, err := tx.Reader().Subject(ws.Project)
		if err != nil {
			return err
		}
		var data map[string]any
		if err := project.Decode(&data); err != nil {
			return err
		}
		data["host"] = flow.GitLabHost
		_, err = tx.SetData(project, data)
		return err
	})
	st.Close()
	if err != nil {
		t.Fatal(err)
	}

	f.start(journeyConfig(nil))
	time.Sleep(300 * time.Millisecond)
	b := f.board()
	if len(b.Decisions) != 0 {
		t.Errorf("work that waits opened decisions: %+v", b.Decisions)
	}
	for _, workstream := range []string{first, second} {
		at := slices.IndexFunc(b.Turns, func(turn store.Turn) bool { return turn.Workstream == workstream && turn.Type == "implement" })
		if at < 0 || b.Turns[at].State != store.TurnQueued || b.Turns[at].Attempt != attempts[b.Turns[at].ID] {
			t.Errorf("the builder of %s did not wait:\n%s", workstream, f.describe())
		}
	}
	f.stop()

	f.gitlab = &gitlab{git: workspace.Host{BaseURL: f.remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: statuses{flow.GitLabHost}}
	f.start(journeyConfig(nil))
	f.eventually("both members built", func(b server.Board) bool {
		built := []string{"assembled", "delivered"}
		return slices.Contains(built, state(b, first)) && slices.Contains(built, state(b, second))
	})
}

func TestAStorageUpgradeWaitsForItsRepositoryHost(t *testing.T) {
	f := checkoutProject(t)
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		project, err := tx.Reader().Subject(f.project)
		if err != nil {
			return err
		}
		var data map[string]any
		if err := project.Decode(&data); err != nil {
			return err
		}
		data["host"] = flow.GitLabHost
		_, err = tx.SetData(project, data)
		return err
	})
	before := snapshotCheckout(t, f.checkout)
	for range 2 {
		f.start(journeyConfig(nil))
		time.Sleep(200 * time.Millisecond)
		b := f.board()
		project, _ := subject(b, "project", "widgets")
		repair := slices.ContainsFunc(b.Decisions, func(d store.Decision) bool { return d.Kind == "storage-repair" })
		if data := projectData(t, project); repair || data.Storage.State != "upgrading" {
			t.Fatalf("the upgrade did not wait: %+v\n%s", data.Storage, f.describe())
		}
		f.stop()
		if _, err := os.Lstat(f.repo); !os.IsNotExist(err) {
			t.Fatalf("a repository was created without its host: %v", err)
		}
	}
	f.gitlab = &gitlab{git: workspace.Host{BaseURL: f.remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: statuses{flow.GitLabHost}}
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	if !maps.Equal(before, snapshotCheckout(t, f.checkout)) {
		t.Fatal("the owner's checkout changed")
	}
}
