package flow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBuilderSeesTheWholeChangeAndReturnsOnlyFiles(t *testing.T) {
	ctx := context.Background()
	f := Factory{Root: t.TempDir()}
	source := t.TempDir()
	git := &workspace.Git{Repository: filepath.Join(source, ".git")}
	gitIn(t, source, "init", "-q")
	gitIn(t, source, "config", "user.name", "Owner")
	gitIn(t, source, "config", "user.email", "owner@example.test")
	if err := writeFiles(source, map[string]string{"old": "delete", "file": "original\n", ".gitignore": "ignored\n"}); err != nil {
		t.Fatal(err)
	}
	gitIn(t, source, "add", ".")
	gitIn(t, source, "commit", "-qm", "base")
	base := gitIn(t, source, "rev-parse", "HEAD")
	gitIn(t, source, "remote", "add", "service", "https://example.test/private")
	gitIn(t, source, "config", "user.signingkey", "private-key")
	gitIn(t, source, "config", "include.path", filepath.Join(source, "outside"))
	gitIn(t, source, "config", "core.hooksPath", filepath.Join(source, "private-hooks"))
	var tree string
	for _, mode := range []string{"files", "staged", "committed", "stashed"} {
		t.Run(mode, func(t *testing.T) {
			w := workspace.Worktree{Path: filepath.Join(t.TempDir(), "work"), Branch: mode}
			gitIn(t, source, "worktree", "add", "-qb", mode, w.Path, base)
			if err := writeFiles(w.Path, map[string]string{"file": "earlier attempt\n"}); err != nil {
				t.Fatal(err)
			}
			gitIn(t, w.Path, "commit", "-qam", "earlier")
			if err := os.Remove(filepath.Join(w.Path, "old")); err != nil {
				t.Fatal(err)
			}
			metadata, err := os.ReadFile(filepath.Join(w.Path, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			view, capture, release, err := f.WritableGitView(ctx, git, store.Turn{ID: mode}, w, base)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if got := gitIn(t, view, "rev-parse", "osmia-base", "HEAD"); got != base+"\n"+base {
				t.Fatalf("revisions %q", got)
			}
			if got := gitIn(t, view, "for-each-ref", "--format=%(refname)"); got != "refs/tags/osmia-base" {
				t.Errorf("refs %s", got)
			}
			config := gitIn(t, view, "config", "--local", "--list")
			for _, private := range []string{"remote.", "signing", "include", "hooks", source} {
				if strings.Contains(config, private) {
					t.Errorf("private config in view: %s", config)
				}
			}
			if err := writeFiles(view, map[string]string{"new": "added", "ignored": "ignored", ReferencesDir + "/other/file": "reference"}); err != nil {
				t.Fatal(err)
			}
			status := gitIn(t, view, "status", "--porcelain")
			if !strings.Contains(status, "M file") || !strings.Contains(status, "D old") || !strings.Contains(status, "?? new") || strings.Contains(status, ReferencesDir) || strings.Contains(status, "ignored") {
				t.Fatalf("status: %s", status)
			}
			if mode != "files" {
				gitIn(t, view, "add", "-A")
			}
			if err := writeFiles(view, map[string]string{"file": "earlier attempt\nresolution\n"}); err != nil {
				t.Fatal(err)
			}
			if mode == "committed" || mode == "stashed" {
				gitIn(t, view, "switch", "-qc", "local")
				gitIn(t, view, "commit", "-qm", "partial")
			}
			if mode == "stashed" {
				gitIn(t, view, "stash", "push")
				gitIn(t, view, "stash", "apply")
			}
			diff := gitIn(t, view, "diff", "osmia-base", "--")
			for _, part := range []string{"+earlier attempt", "+resolution", "-delete"} {
				if !strings.Contains(diff, part) {
					t.Errorf("missing %q from diff: %s", part, diff)
				}
			}
			gitIn(t, view, "remote", "add", "untrusted", "https://example.test/no")
			if err := writeFiles(view, map[string]string{".git/hooks/pre-commit": "untrusted"}); err != nil {
				t.Fatal(err)
			}
			if err := capture(); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(filepath.Join(w.Path, ".git"))
			if err != nil || string(after) != string(metadata) {
				t.Fatalf("worktree link changed: %s, %v", after, err)
			}
			candidate, err := git.Snapshot(ctx, w, base)
			if err != nil {
				t.Fatal(err)
			}
			if got := gitIn(t, source, "ls-tree", "-r", "--name-only", candidate); got != ".gitignore\nfile\nnew" {
				t.Errorf("candidate files %q", got)
			}
			if got := gitIn(t, source, "show", candidate+":file"); got != "earlier attempt\nresolution" {
				t.Errorf("candidate content %q", got)
			}
			got := gitIn(t, source, "rev-parse", candidate+"^{tree}")
			if tree != "" && got != tree {
				t.Errorf("candidate tree %s, want %s", got, tree)
			}
			tree = got
			if got := gitIn(t, source, "remote"); got != "service" {
				t.Errorf("service remotes %q", got)
			}
		})
	}
}

func TestConflictResolutionIsComparedToTheReplayBase(t *testing.T) {
	ctx := t.Context()
	source := t.TempDir()
	git := &workspace.Git{Repository: filepath.Join(source, ".git")}
	gitIn(t, source, "init", "-q")
	gitIn(t, source, "config", "user.name", "Owner")
	gitIn(t, source, "config", "user.email", "owner@example.test")
	commit := func(dir, text string) string {
		if err := writeFiles(dir, map[string]string{"file": text + "\n"}); err != nil {
			t.Fatal(err)
		}
		gitIn(t, dir, "add", "file")
		gitIn(t, dir, "commit", "-qm", text)
		return gitIn(t, dir, "rev-parse", "HEAD")
	}
	commit(source, "original")
	w := workspace.Worktree{Path: filepath.Join(t.TempDir(), "work"), Branch: "unit"}
	gitIn(t, source, "worktree", "add", "-qb", w.Branch, w.Path)
	commit(w.Path, "unit")
	base := commit(source, "landed")
	if _, conflicts, err := git.ReplayIn(ctx, w, base, time.Now()); err != nil || len(conflicts) != 1 {
		t.Fatalf("conflicts %v: %v", conflicts, err)
	}
	f := Factory{Root: t.TempDir()}
	view, capture, release, err := f.WritableGitView(ctx, git, store.Turn{ID: "resolution"}, w, base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if diff := gitIn(t, view, "diff", "osmia-base"); !strings.Contains(diff, "<<<<<<<") {
		t.Errorf("no conflict markers: %s", diff)
	}
	if err := writeFiles(view, map[string]string{"file": "resolved\n"}); err != nil {
		t.Fatal(err)
	}
	if diff := gitIn(t, view, "diff", "osmia-base"); !strings.Contains(diff, "-landed\n+resolved") {
		t.Errorf("resolution diff: %s", diff)
	}
	if err := capture(); err != nil {
		t.Fatal(err)
	}
	head, conflicts, err := git.ContinueReplay(ctx, w, time.Now())
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("continue: %v, %v", conflicts, err)
	}
	if got := gitIn(t, source, "show", head+":file"); got != "resolved" {
		t.Errorf("replayed file: %s", got)
	}
}

func TestProjectAllowlistDoesNotAdmitReferenceFiles(t *testing.T) {
	source := t.TempDir()
	gitIn(t, source, "init", "-q")
	if err := writeFiles(source, map[string]string{".gitignore": "*\n!*/\n!*.go\n"}); err != nil {
		t.Fatal(err)
	}
	gitIn(t, source, "add", "-f", ".gitignore")
	gitIn(t, source, "-c", "user.name=Owner", "-c", "user.email=owner@localhost", "commit", "-qm", "base")
	base := gitIn(t, source, "rev-parse", "HEAD")
	f := Factory{Root: t.TempDir()}
	view, _, release, err := f.WritableGitView(t.Context(), &workspace.Git{Repository: filepath.Join(source, ".git")}, store.Turn{ID: "build"}, workspace.Worktree{Path: source}, base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := writeFiles(view, map[string]string{"src/project.go": "project", "src/ignored": "ignored", ReferencesDir + "/other/ref.go": "reference"}); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, view, "status", "--porcelain", "-uall"); got != "?? src/project.go" {
		t.Errorf("status: %s", got)
	}
	gitIn(t, view, "add", "-A")
	if got := gitIn(t, view, "diff", "--name-only", "osmia-base"); got != "src/project.go" {
		t.Errorf("diff: %s", got)
	}
}

type limitedSession func(turns.Request) error

func (run limitedSession) Run(_ context.Context, req turns.Request) (turns.Result, error) {
	return turns.Result{}, run(req)
}

func TestFallbackHasCleanGitAndKeepsOnlyBuilderEdits(t *testing.T) {
	for _, kind := range []turns.Type{{Name: "implement", Role: "builder", Writable: true, Git: true}, {Name: "review-final", Role: "reviewer", Commands: true}} {
		t.Run(kind.Name, func(t *testing.T) {
			ctx := t.Context()
			source := t.TempDir()
			gitIn(t, source, "init", "-q")
			gitIn(t, source, "config", "user.name", "Owner")
			gitIn(t, source, "config", "user.email", "owner@localhost")
			if err := writeFiles(source, map[string]string{"file": "original"}); err != nil {
				t.Fatal(err)
			}
			gitIn(t, source, "add", ".")
			gitIn(t, source, "commit", "-qm", "base")
			base := gitIn(t, source, "rev-parse", "HEAD")
			git := &workspace.Git{Repository: filepath.Join(source, ".git")}
			f := Factory{Root: t.TempDir()}
			kind.Prepare = func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
				if kind.Writable {
					dir, capture, release, err := f.WritableGitView(ctx, git, turn, workspace.Worktree{Path: source}, base)
					return turns.Prepared{View: dir, Capture: func(context.Context) error { return capture() }, Release: release}, err
				}
				dir, release, err := f.ReviewGitView(ctx, git, turn, base, base, "")
				return turns.Prepared{View: dir, Release: release}, err
			}
			st, err := store.Open(ctx, f.Root, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cfg := config.Default()
			cfg.Profiles["default"] = config.Profile{Fallback: "backup"}
			cfg.Profiles["backup"] = config.Profile{Model: "backup"}
			fellBack := false
			sessions := limitedSession(func(req turns.Request) error {
				dir := req.View
				if req.Profile.Model != "backup" {
					if err := writeFiles(dir, map[string]string{"file": "edited", ".git/hooks/post-commit": "untrusted"}); err != nil {
						return err
					}
					gitIn(t, dir, "commit", "-qam", "local")
					gitIn(t, dir, "tag", "-f", "osmia-base")
					gitIn(t, dir, "remote", "add", "untrusted", "https://example.test/no")
					return &turns.Limited{Why: "limit"}
				}
				fellBack = true
				if got := gitIn(t, dir, "rev-parse", "HEAD", "osmia-base"); got != base+"\n"+base {
					t.Errorf("fallback revisions: %s, want %s", got, base)
				}
				if got := gitIn(t, dir, "diff", "--cached", "--name-only"); got != "" {
					t.Errorf("fallback index includes %s", got)
				}
				if got := gitIn(t, dir, "remote"); got != "" {
					t.Errorf("fallback remote: %s", got)
				}
				if _, err := os.Stat(filepath.Join(dir, ".git/hooks/post-commit")); !os.IsNotExist(err) {
					t.Errorf("fallback hook: %v", err)
				}
				want := ""
				if kind.Writable {
					want = "M file"
				}
				if got := gitIn(t, dir, "status", "--porcelain"); got != want {
					t.Errorf("fallback status %q, want %q", got, want)
				}
				return nil
			})
			r := turns.Runner{Store: st, Config: cfg}
			r.Register(kind)
			turn := store.Turn{ID: "test", Thread: "test", Subject: "test", Type: kind.Name, Role: kind.Role}
			if err := st.Update(ctx, func(tx *store.Tx) error {
				if _, err := tx.QueueTurn(turn); err != nil {
					return err
				}
				return r.Claim(tx, &turn)
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.Run(ctx, turn, sessions); err != nil {
				t.Fatal(err)
			}
			if !fellBack {
				t.Fatal("fallback did not run")
			}
			want := "original"
			if kind.Writable {
				want = "edited"
			}
			if data, err := os.ReadFile(filepath.Join(source, "file")); err != nil || string(data) != want {
				t.Errorf("source file %q: %v", data, err)
			}
		})
	}
}
