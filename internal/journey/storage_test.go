package journey

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func TestAPrivateProjectDeliversSignedCommitsToItsFork(t *testing.T) {
	f := newFactory(t, nil)
	f.stop()
	fork := filepath.Join(f.remotes, "owner", "widgets.git")
	git(t, "clone", "--quiet", "--bare", f.upstream, fork)
	git(t, "-C", f.upstream, "branch", "release", "main")
	f.upstreamCommit("only-main", "not in release")
	const token = "private-delivery-token"
	backend := cgi.Handler{Path: filepath.Join(git(t, "--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + f.remotes, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=owner"}}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, ok := r.BasicAuth()
		if !ok || password != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "private repository", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer remote.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, "signing-key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("signing key: %v %s", err, out)
	}
	global := filepath.Join(home, ".gitconfig")
	for k, v := range map[string]string{"user.name": "Service", "user.email": "service@example.test", "user.signingkey": key, "gpg.format": "ssh"} {
		git(t, "config", "--file", global, k, v)
	}
	git(t, "config", "--file", global, "url.ssh://invalid/.insteadOf", remote.URL+"/acme/")
	system := filepath.Join(home, "system.gitconfig")
	git(t, "config", "--file", system, "url.ssh://invalid/.pushInsteadOf", remote.URL+"/owner/")
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_SSH_COMMAND", "false")
	f.sign = nil
	f.gitHost = workspace.Host{BaseURL: remote.URL, Token: token}
	f.start(journeyConfig(nil))
	project := flow.ProjectData{Upstream: "acme/widgets", Fork: "owner/widgets", BaseBranch: "release", CI: provider, Delivery: "jev"}
	f.project = f.post("/projects", server.ProjectRequest{Name: "private", ProjectData: project}, http.StatusCreated)["id"].(string)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.handIn("private")
	f.answer(f.card("ratify"), "ratify", "")
	card := f.card("deliver")
	for _, option := range card.Options {
		if option.Name == "land" {
			t.Fatal("a fork was offered direct landing")
		}
	}
	pr := f.host.pull(1)
	if pr.Base != "release" || pr.HeadRepository != project.Fork || !strings.Contains(pr.URL, "/"+project.Upstream+"/pull/") {
		t.Fatalf("pull request %+v", pr)
	}
	if got := git(t, "-C", f.upstream, "branch", "--list", pr.Head); got != "" {
		t.Fatalf("pushed to upstream: %s", got)
	}
	public, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(home, "allowed")
	if err := os.WriteFile(allowed, append([]byte("service@example.test "), public...), 0600); err != nil {
		t.Fatal(err)
	}
	commits := strings.Fields(git(t, "-C", fork, "rev-list", "main.."+pr.Head))
	if len(commits) != 2 {
		t.Fatalf("pushed %v", commits)
	}
	for i, commit := range commits {
		git(t, "-C", fork, "-c", "gpg.ssh.allowedSignersFile="+allowed, "verify-commit", commit)
		want := []string{"Add dedupe", "Add resume"}[i] + "\n\nSigned-off-by: Service <service@example.test>"
		if message := git(t, "-C", fork, "show", "-s", "--format=%B", commit); message != want {
			t.Errorf("pushed message %q, want %q", message, want)
		}
		if identity := git(t, "-C", fork, "show", "-s", "--format=%an <%ae>", commit); identity != "Service <service@example.test>" {
			t.Fatalf("signed by %s", identity)
		}
	}
	f.stop()
	for _, credential := range []string{"", "refused"} {
		host := workspace.Host{BaseURL: remote.URL, Token: credential}
		repo := host.Project(f.root, f.project, project.Upstream, project.Fork)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, fetchErr := repo.Fetch(ctx, "upstream", "release")
		_, _, readErr := repo.RemoteBranch(ctx, "fork", pr.Head)
		pushErr := repo.Push(ctx, "fork", commits[0], "denied", "")
		if fetchErr == nil || readErr == nil || pushErr == nil || ctx.Err() != nil {
			t.Errorf("without valid credentials: fetch %v, ls-remote %v, push %v, deadline %v", fetchErr, readErr, pushErr, ctx.Err())
		}
		cancel()
	}
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	if err := filepath.WalkDir(f.root, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte(auth)) {
			t.Errorf("delivery credential in %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAFreshDesignLeavesSealedWorkIntactAfterUpstreamRewritesHistory(t *testing.T) {
	f := newFactory(t, nil)
	gadgets := f.gadgets()
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.post("/handin", flow.HandIn{Key: "pinned", Projects: []string{f.project}, References: []string{gadgets}, Brief: "# Resumable uploads"}, http.StatusAccepted)
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")
	ws, _ := subject(f.board(), "workstream", "")
	data, err := flow.Workstream(ws)
	if err != nil || data.Seal == nil {
		t.Fatalf("seal: %+v, %v", data.Seal, err)
	}
	f.stop()
	widgetsRepo := filepath.Join(f.root, "repositories", f.project+".git")
	gadgetsRepo := filepath.Join(f.root, "repositories", gadgets+".git")
	work := filepath.Join(f.root, "workspaces", f.project, ws.ID)
	stray := filepath.Join(filepath.Dir(work), "w_abandoned")
	git(t, "-C", widgetsRepo, "worktree", "add", "--detach", stray, data.Head)
	readme := filepath.Join(work, "README")
	if err := os.WriteFile(readme, []byte("staged"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", work, "add", "README")
	if err := os.WriteFile(readme, []byte("unstaged"), 0600); err != nil {
		t.Fatal(err)
	}
	branches := git(t, "-C", widgetsRepo, "for-each-ref", "refs/heads/")
	git(t, "-C", widgetsRepo, "config", "url."+filepath.Join(f.remotes, "redirected")+".insteadOf", f.upstream)
	git(t, "-C", widgetsRepo, "remote", "set-url", "upstream", filepath.Join(f.remotes, "missing"))
	git(t, "-C", widgetsRepo, "remote", "set-url", "--push", "upstream", filepath.Join(f.remotes, "wrong"))
	for name, scratch := range map[string]string{"widgets": f.scratch, "gadgets": filepath.Join(filepath.Dir(f.root), "gadgets-scratch")} {
		if err := os.WriteFile(filepath.Join(scratch, "README"), []byte("new "+name), 0600); err != nil {
			t.Fatal(err)
		}
		git(t, "-C", scratch, "commit", "--amend", "--quiet", "-am", "replace history")
		git(t, "-C", scratch, "push", "--force", filepath.Join(f.remotes, "acme", name+".git"), "main")
	}

	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, "`gadgets` (upstream `acme/gadgets`, repository host github, CI setting scripted) is not open. About it: gadgets") {
			t.Errorf("summary did not use the last fetched README: %s", req.Prompt)
		}
		call(t, req, "open_project", map[string]string{"project": "gadgets"})
		for _, name := range []string{"widgets", "gadgets"} {
			dir := filepath.Join(req.View, name)
			if content, err := os.ReadFile(filepath.Join(dir, "README")); err != nil || string(content) != "new "+name {
				t.Errorf("fresh %s: %q %v", name, content, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
				t.Errorf("Git metadata in %s: %v", name, err)
			}
		}
		return "Read both projects.", nil
	})
	f.start(journeyConfig(nil))
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Check current project files."}, http.StatusAccepted)
	f.eventually("the design reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "Read both projects.")
	})
	f.eventually("the abandoned worktree removed", func(server.Board) bool {
		_, err := os.Stat(stray)
		return os.IsNotExist(err) && !strings.Contains(git(t, "-C", widgetsRepo, "worktree", "list", "--porcelain"), stray)
	})
	f.stop()
	if got := git(t, "-C", widgetsRepo, "remote", "get-url", "--push", "upstream"); got != f.upstream {
		t.Errorf("push URL %q", got)
	}
	if got := git(t, "-C", widgetsRepo, "for-each-ref", "refs/heads/"); got != branches {
		t.Errorf("branches changed from %s to %s", branches, got)
	}
	if got := git(t, "-C", work, "show", ":README"); got != "staged" {
		t.Errorf("index has %q", got)
	}
	if got, err := os.ReadFile(readme); err != nil || string(got) != "unstaged" {
		t.Errorf("working file has %q: %v", got, err)
	}
	for _, repo := range []string{widgetsRepo, gadgetsRepo} {
		git(t, "-C", repo, "reflog", "expire", "--expire=now", "--all")
		git(t, "-C", repo, "gc", "--prune=now")
	}
	f.start(journeyConfig(nil))
	if got := git(t, "-C", widgetsRepo, "show", data.Seal.Base+":README"); got != "widgets" {
		t.Errorf("sealed base: %q", got)
	}
	if got := git(t, "-C", gadgetsRepo, "show", data.Seal.References[gadgets]+":README"); got != "gadgets" {
		t.Errorf("sealed reference: %q", got)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready after restart", func(server.Board) bool { return !f.host.pull(1).Draft })
}
