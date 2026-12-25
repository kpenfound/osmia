package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/vcs"
	gitvcs "github.com/kpenfound/agentcore/vcs/git"
)

func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_AUTHOR_NAME=Owner", "GIT_AUTHOR_EMAIL=owner@example.invalid", "GIT_COMMITTER_NAME=Owner", "GIT_COMMITTER_EMAIL=owner@example.invalid"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type fixture struct {
	clone, upstream, scratch string
	provider                 *Git
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	home, err := os.MkdirTemp("", "ws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	f := fixture{clone: filepath.Join(home, "clone"), upstream: filepath.Join(home, "remotes", "acme", "widgets.git"), scratch: filepath.Join(home, "scratch")}
	if err := os.MkdirAll(filepath.Join(home, "remotes", "acme"), 0700); err != nil {
		t.Fatal(err)
	}
	git(t, "init", "--quiet", "-b", "main", f.scratch)
	if err := os.WriteFile(filepath.Join(f.scratch, "README"), []byte("widgets\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "add", "README")
	git(t, "-C", f.scratch, "commit", "--quiet", "-m", "base")
	git(t, "clone", "--quiet", "--bare", f.scratch, f.upstream)
	git(t, "clone", "--quiet", f.upstream, filepath.Join(home, "remotes", "owner", "widgets.git"))
	git(t, "clone", "--quiet", "--origin", "fork", filepath.Join(home, "remotes", "owner", "widgets.git"), f.clone)
	git(t, "-C", f.clone, "remote", "add", "upstream", f.upstream)
	git(t, "-C", f.scratch, "remote", "add", "origin", f.upstream)
	f.provider = &Git{Repository: filepath.Join(f.clone, ".git"), Directory: filepath.Join(home, "branches")}
	return f
}

func TestChangedPathsUsesRecordedCommits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.clone, "rev-parse", "HEAD")
	first := f.advance(t, "first.txt")
	second := f.advance(t, "second.txt")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	paths, err := f.provider.ChangedPaths(ctx, base, first)
	if err != nil || !slices.Equal(paths, []string{"first.txt"}) {
		t.Fatalf("paths %v: %v; later commit %s", paths, err, second)
	}
}

func (f fixture) advance(t *testing.T, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.scratch, name), []byte(name+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "add", name)
	git(t, "-C", f.scratch, "commit", "--quiet", "-m", name)
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	return git(t, "-C", f.scratch, "rev-parse", "HEAD")
}

func (f fixture) project() *Git {
	root := filepath.Dir(f.scratch)
	host := Host{BaseURL: filepath.Join(root, "remotes")}
	return host.Project(root, "p_widgets", "acme/widgets", "owner/widgets")
}

func TestRemoteIsTheOneWhoseURLNamesTheRepository(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	remote, err := f.provider.Remote(ctx, "acme/widgets")
	if err != nil || remote != "upstream" {
		t.Fatalf("remote %q, %v", remote, err)
	}
	remote, err = f.provider.Remote(ctx, "owner/widgets")
	if err != nil || remote != "fork" {
		t.Fatalf("remote %q, %v", remote, err)
	}
	if _, err := f.provider.Remote(ctx, "acme/gadgets"); err == nil || !strings.Contains(err.Error(), "no remote whose URL names acme/gadgets") {
		t.Fatalf("a repository no remote names: %v", err)
	}
	for url, want := range map[string]bool{
		"https://github.com/acme/widgets.git":  true,
		"https://github.com/Acme/Widgets":      true,
		"git@github.com:acme/widgets.git":      true,
		"ssh://git@github.com/acme/widgets":    true,
		"/srv/git/acme/widgets.git/":           true,
		"ssh://git@github.com:22/acme/widgets": true,
		"https://github.com/acme/widgets-old":  false,
		"https://github.com/acme/gadgets.git":  false,
		"https://github.com/me/acme/widgets":   false,
		"git@github.com:me/acme/widgets.git":   false,
		"file:///srv/git/acme/widgets.git":     true,
		"https://github.com/acmewidgets":       false,
		"git@github.com:/Acme/widgets.git":     true,
		"ssh://git@host:2222/me/acme/widgets":  false,
	} {
		if got := names(url, "", "acme/widgets"); got != want {
			t.Errorf("names(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestNestedRepositoriesEachResolveToTheirOwnRemote(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"https://gitlab.com", "https://git.example.com/gitlab/", t.TempDir()} {
		for _, paths := range [][2]string{
			{"group/widgets", "me/group/widgets"},
			{"me/group/widgets", "group/widgets"},
			{"Group/Subgroup/Widgets", "subgroup/widgets"},
		} {
			g := Host{BaseURL: base}.Project(t.TempDir(), "p_widgets", paths[0], paths[1])
			for i, want := range []string{"upstream", "fork"} {
				for _, name := range []string{paths[i], strings.ToUpper(paths[i])} {
					if remote, err := g.Remote(t.Context(), name); err != nil || remote != want {
						t.Errorf("on %s, %s of %v resolves to %q, %v; want %s", base, name, paths, remote, err, want)
					}
				}
			}
			if remote, err := g.Remote(t.Context(), "other/widgets"); err == nil {
				t.Errorf("on %s, a repository that is neither of %v resolves to %q", base, paths, remote)
			}
		}
	}
}

func TestFetchReturnsTheUpstreamCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	commit, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil || commit != base {
		t.Fatalf("fetched %q, %v; want %s", commit, err, base)
	}
	moved := f.advance(t, "next")
	commit, err = f.provider.Fetch(ctx, "upstream", "main")
	if err != nil || commit != moved {
		t.Fatalf("fetched %q, %v; want %s", commit, err, moved)
	}
	if got := git(t, "-C", f.clone, "rev-parse", "refs/remotes/upstream/main"); got != moved {
		t.Fatalf("the remote-tracking ref is %s, want %s", got, moved)
	}
	if _, err := f.provider.Fetch(ctx, "upstream", "release"); err == nil {
		t.Fatal("fetching a branch upstream does not have")
	}
	var failure *Error
	if _, err := f.provider.Fetch(ctx, "nowhere", "main"); !errors.As(err, &failure) || failure.Args[0] != "fetch" || failure.Stderr == "" {
		t.Fatalf("fetching from a remote the repository does not have: %v", err)
	}
}

func TestPushMovesTheForkBranchOnlyFromTheExpectedCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.clone, "rev-parse", "HEAD")
	first := f.advance(t, "first.txt")
	second := f.advance(t, "second.txt")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	if commit, exists, err := f.provider.RemoteBranch(ctx, "fork", "osmia/w"); err != nil || exists || commit != "" {
		t.Fatalf("an absent branch reads %q %v %v", commit, exists, err)
	}
	if err := f.provider.Push(ctx, "fork", first, "osmia/w", base); err == nil {
		t.Fatal("pushed over an absent branch expected at a commit")
	}
	if err := f.provider.Push(ctx, "fork", first, "osmia/w", ""); err != nil {
		t.Fatal(err)
	}
	if commit, exists, err := f.provider.RemoteBranch(ctx, "fork", "osmia/w"); err != nil || !exists || commit != first {
		t.Fatalf("the pushed branch reads %q %v %v, want %s", commit, exists, err, first)
	}
	if err := f.provider.Push(ctx, "fork", second, "osmia/w", ""); err == nil {
		t.Fatal("pushed over an existing branch expected absent")
	}
	if err := f.provider.Push(ctx, "fork", base, "osmia/w", second); err == nil {
		t.Fatal("pushed over a branch expected at another commit")
	}
	if commit, _, err := f.provider.RemoteBranch(ctx, "fork", "osmia/w"); err != nil || commit != first {
		t.Fatalf("a refused push moved the branch to %q: %v", commit, err)
	}
	if err := f.provider.Push(ctx, "fork", base, "osmia/w", first); err != nil {
		t.Fatalf("a push from the expected commit that rewinds the branch: %v", err)
	}
	if commit, _, err := f.provider.RemoteBranch(ctx, "fork", "osmia/w"); err != nil || commit != base {
		t.Fatalf("the branch is at %q, want %s: %v", commit, base, err)
	}
	if _, _, err := f.provider.RemoteBranch(ctx, "nowhere", "osmia/w"); err == nil {
		t.Fatal("asked a remote the repository does not have")
	}
}

func TestAcquireCreatesTheBranchAndTheWorktreeOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	if _, found, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || found {
		t.Fatalf("branch before: %v %v", found, err)
	}
	if _, found, err := f.provider.Workspace(ctx, "w1"); err != nil || found {
		t.Fatalf("workspace before: %v %v", found, err)
	}
	ws, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: base, Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(f.provider.Directory, "w1")
	if ws.Directory() != want || ws.VCS() == nil || ws.VCS().Mounts[0] != filepath.Join(f.clone, ".git") {
		t.Fatalf("workspace %+v", ws)
	}
	if data, err := os.ReadFile(filepath.Join(want, "README")); err != nil || string(data) != "widgets\n" {
		t.Fatalf("the worktree's files: %q %v", data, err)
	}
	tip, found, err := f.provider.Branch(ctx, "osmia/w1")
	if err != nil || !found || tip != base {
		t.Fatalf("branch after: %q %v %v", tip, found, err)
	}
	if got := git(t, "-C", want, "rev-parse", "--abbrev-ref", "HEAD"); got != "osmia/w1" {
		t.Fatalf("the worktree is on %s", got)
	}
	again, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: "0000000000000000000000000000000000000000", Branch: "osmia/w1"})
	if err != nil || again.Directory() != want {
		t.Fatalf("acquiring again: %+v %v", again, err)
	}
	if out := git(t, "-C", f.clone, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 2 {
		t.Fatalf("worktrees:\n%s", out)
	}
	if _, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: base, Branch: "osmia/w2"}); err == nil || !strings.Contains(err.Error(), `is on branch "osmia/w1", not "osmia/w2"`) {
		t.Fatalf("a worktree on another branch: %v", err)
	}
	for _, req := range []vcs.Request{{Ref: base, Branch: "osmia/w3"}, {Name: "w3", Ref: base}} {
		if _, err := f.provider.Acquire(ctx, req); err == nil || !strings.Contains(err.Error(), "needs a name and a branch") {
			t.Fatalf("acquiring %+v: %v", req, err)
		}
	}
	if _, err := f.provider.Acquire(ctx, vcs.Request{Name: "w3", Branch: "osmia/w3"}); err == nil || !strings.Contains(err.Error(), "names no ref to create it from") {
		t.Fatalf("a new branch with no ref: %v", err)
	}
}

func TestAcquireRecoversWhatAnInterruptionLeft(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	git(t, "-C", f.clone, "branch", "osmia/w1", base)
	ws, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: "", Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, "-C", ws.Directory(), "rev-parse", "--abbrev-ref", "HEAD"); got != "osmia/w1" {
		t.Fatalf("the worktree is on %s", got)
	}
	mine := filepath.Join(filepath.Dir(f.clone), "mine")
	git(t, "-C", f.clone, "worktree", "add", "--quiet", "-b", "mine", mine, base)
	if err := os.RemoveAll(mine); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(ws.Directory()); err != nil {
		t.Fatal(err)
	}
	if _, found, err := f.provider.Workspace(ctx, "w1"); err != nil || found {
		t.Fatalf("a worktree whose directory is gone: %v %v", found, err)
	}
	ws, err = f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: base, Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Directory(), "README")); err != nil {
		t.Fatal(err)
	}
	if out := git(t, "-C", f.clone, "worktree", "list", "--porcelain"); !strings.Contains(out, "worktree "+mine+"\n") || !strings.Contains(out, "prunable") {
		t.Fatalf("the owner's worktree was forgotten:\n%s", out)
	}
	if err := f.provider.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if out := git(t, "-C", f.clone, "worktree", "list", "--porcelain"); !strings.Contains(out, "worktree "+mine+"\n") {
		t.Fatalf("Prune forgot the owner's worktree:\n%s", out)
	}
	if err := os.RemoveAll(ws.Directory()); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if out := git(t, "-C", f.clone, "worktree", "list", "--porcelain"); strings.Contains(out, "osmia/w1") || !strings.Contains(out, "worktree "+mine+"\n") {
		t.Fatalf("after Prune:\n%s", out)
	}
	stray := filepath.Join(f.provider.Directory, "w2")
	if err := os.MkdirAll(stray, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stray, "keep"), []byte("mine\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.provider.Acquire(ctx, vcs.Request{Name: "w2", Ref: base, Branch: "osmia/w2"}); err == nil || !strings.Contains(err.Error(), stray+" exists and is no workspace of the repository") {
		t.Fatalf("a directory in the way: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stray, "keep")); err != nil {
		t.Fatalf("the directory in the way was touched: %v", err)
	}
}

func TestAcquireMakesAgainAWorktreeWhoseAdditionWasStopped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	ws, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: base, Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	admin := git(t, "-C", ws.Directory(), "rev-parse", "--absolute-git-dir")
	if err := os.WriteFile(filepath.Join(admin, "HEAD"), []byte(strings.Repeat("0", 40)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(ws.Directory(), "README")); err != nil {
		t.Fatal(err)
	}
	if _, found, err := f.provider.Workspace(ctx, "w1"); err != nil || found {
		t.Fatalf("a worktree stopped while it was added: %v %v", found, err)
	}
	again, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: base, Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, "-C", again.Directory(), "rev-parse", "--abbrev-ref", "HEAD"); got != "osmia/w1" {
		t.Fatalf("the worktree is on %s", got)
	}
	if data, err := os.ReadFile(filepath.Join(again.Directory(), "README")); err != nil || string(data) != "widgets\n" {
		t.Fatalf("the worktree's files: %q %v", data, err)
	}
	if out := git(t, "-C", f.clone, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 2 {
		t.Fatalf("worktrees:\n%s", out)
	}
}

func TestAncestorAndRelease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	moved := f.advance(t, "next")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		commit, tip string
		want        bool
	}{{base, moved, true}, {moved, base, false}, {base, base, true}} {
		if got, err := f.provider.Ancestor(ctx, tc.commit, tc.tip); err != nil || got != tc.want {
			t.Fatalf("ancestor(%s, %s) = %v, %v; want %v", tc.commit, tc.tip, got, err, tc.want)
		}
	}
	if _, err := f.provider.Ancestor(ctx, "0000000000000000000000000000000000000000", base); err == nil {
		t.Fatal("an unknown commit is an error, not an answer")
	}
	ws, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1", Ref: base, Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Directory(), "dirty"), []byte("x\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.Release(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.Directory()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the released worktree: %v", err)
	}
	if _, found, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || !found {
		t.Fatalf("the branch after release: %v %v", found, err)
	}
	if err := f.provider.Release(ctx, nil); err == nil {
		t.Fatal("releasing nothing")
	}
}

func TestFetchPutsSSHInBatchModeUnlessTheOwnerConfiguredIt(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, name := range []string{"GIT_SSH_COMMAND", "GIT_SSH"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	env, err := f.provider.sshEnvironment(ctx)
	if err != nil || !slices.Equal(env, []string{"GIT_SSH_COMMAND=ssh -o BatchMode=yes"}) {
		t.Fatalf("with nothing configured: %q %v", env, err)
	}
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatalf("a local fetch in batch mode: %v", err)
	}
	git(t, "-C", f.clone, "config", "core.sshCommand", "ssh -i mine")
	if env, err := f.provider.sshEnvironment(ctx); err != nil || env != nil {
		t.Fatalf("with core.sshCommand: %q %v", env, err)
	}
	git(t, "-C", f.clone, "config", "--unset", "core.sshCommand")
	for _, name := range []string{"GIT_SSH_COMMAND", "GIT_SSH"} {
		t.Setenv(name, "ssh -i mine")
		if env, err := f.provider.sshEnvironment(ctx); err != nil || env != nil {
			t.Fatalf("with %s: %q %v", name, env, err)
		}
		os.Unsetenv(name)
	}
}

func TestSnapshotCommitsExactlyTheWorktreeOnTopOfItsBase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	git(t, "-C", f.clone, "branch", "osmia/w1", base)
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1/u1", Ref: "osmia/w1", Branch: "osmia-unit/w1/u1"})
	if err != nil {
		t.Fatal(err)
	}
	ws := acquired.(Worktree)
	excludes := filepath.Join(t.TempDir(), "excludes")
	put := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws.Path, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws.Path, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(excludes, []byte("mine\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.clone, "config", "core.excludesFile", excludes)
	put("README", "widgets, changed\n")
	put("src/added.go", "package src\n")
	put(".gitignore", "build/\n")
	put("build/out", "ignored\n")
	put("mine", "the owner's excludes do not apply\n")
	changes := func(from, to string) string {
		t.Helper()
		return git(t, "-C", f.clone, "diff-tree", "-r", "--name-status", "--no-renames", from, to)
	}
	first, err := f.provider.Snapshot(ctx, ws, "osmia/w1")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := changes(base, first), "A\t.gitignore\nM\tREADME\nA\tmine\nA\tsrc/added.go"; got != want {
		t.Fatalf("the snapshot's changes:\n%s\nwant\n%s", got, want)
	}
	if got := git(t, "-C", f.clone, "log", "-1", "--format=%P %an <%ae> %cn <%ce>", first); got != base+" Osmia <osmia@localhost> Osmia <osmia@localhost>" {
		t.Fatalf("the snapshot's parent and identity: %s", got)
	}
	if descends, err := f.provider.Ancestor(ctx, "osmia/w1", first); err != nil || !descends {
		t.Fatalf("the snapshot descends from the feature branch: %v %v", descends, err)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia-unit/w1/u1"); err != nil || tip != first {
		t.Fatalf("the unit branch is at %s, %v; want %s", tip, err, first)
	}
	if status := git(t, "-C", ws.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("the worktree after its snapshot:\n%s", status)
	}
	if data, err := os.ReadFile(filepath.Join(ws.Path, "build/out")); err != nil || string(data) != "ignored\n" {
		t.Fatalf("the ignored file after the snapshot: %q %v", data, err)
	}
	again, err := f.provider.Snapshot(ctx, ws, "osmia/w1")
	if err != nil || again != first {
		t.Fatalf("a snapshot of an unchanged worktree: %s %v; want %s", again, err, first)
	}
	if err := os.Remove(filepath.Join(ws.Path, "src/added.go")); err != nil {
		t.Fatal(err)
	}
	second, err := f.provider.Snapshot(ctx, ws, base)
	if err != nil {
		t.Fatal(err)
	}
	if got := changes(first, second); got != "D\tsrc/added.go" {
		t.Fatalf("the second snapshot's changes:\n%s", got)
	}
	if parent := git(t, "-C", f.clone, "rev-parse", second+"^"); parent != first {
		t.Fatalf("the second snapshot's parent is %s, want %s", parent, first)
	}
}

func TestSnapshotRefusesAWorktreeThatDoesNotDescendFromItsBase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	moved := f.advance(t, "next")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1/u1", Ref: base, Branch: "osmia-unit/w1/u1"})
	if err != nil {
		t.Fatal(err)
	}
	ws := acquired.(Worktree)
	if err := os.WriteFile(filepath.Join(ws.Path, "added"), []byte("x\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.provider.Snapshot(ctx, ws, moved); err == nil || !strings.Contains(err.Error(), "at "+base+", which does not descend from "+moved) {
		t.Fatalf("a snapshot against a base the worktree does not descend from: %v", err)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia-unit/w1/u1"); err != nil || tip != base {
		t.Fatalf("the branch after a refused snapshot is at %s, %v", tip, err)
	}
	if status := git(t, "-C", ws.Path, "status", "--porcelain"); status != "?? added" {
		t.Fatalf("the worktree after a refused snapshot:\n%s", status)
	}
	if _, err := f.provider.Snapshot(ctx, Worktree{}, base); err == nil || !strings.Contains(err.Error(), "no workspace to snapshot") {
		t.Fatalf("a snapshot of no workspace: %v", err)
	}
}

func TestSquashAndAdvanceLandOneCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.scratch, "rev-parse", "HEAD")
	git(t, "-C", f.clone, "branch", "osmia/w1", base)
	feature, err := f.provider.Acquire(ctx, vcs.Request{Name: "feature-w1", Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "w1/u1", Ref: "osmia/w1", Branch: "osmia-unit/w1/u1"})
	if err != nil {
		t.Fatal(err)
	}
	unit := acquired.(Worktree)
	for _, name := range []string{"first.go", "second.go"} {
		if err := os.WriteFile(filepath.Join(unit.Path, name), []byte(name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.provider.Snapshot(ctx, unit, base); err != nil {
			t.Fatal(err)
		}
	}
	candidate := git(t, "-C", f.clone, "rev-parse", "osmia-unit/w1/u1")
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	message := "Uploads resume\n\nOsmia-Operation: op-1"
	commit, err := f.provider.Squash(ctx, base, candidate, message, at)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.provider.Squash(ctx, base, candidate, message, at)
	if err != nil || again != commit {
		t.Fatalf("a second squash made %s, %v; want %s", again, err, commit)
	}
	got, err := f.provider.Commit(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	if want := git(t, "-C", f.clone, "rev-parse", candidate+"^{tree}"); got.Tree != want || !slices.Equal(got.Parents, []string{base}) || got.Message != message {
		t.Fatalf("the squash %+v, want tree %s on %s with %q", got, want, base, message)
	}
	if who := git(t, "-C", f.clone, "log", "-1", "--format=%an <%ae> %cn <%ce> %at", commit); who != "Osmia <osmia@localhost> Osmia <osmia@localhost> "+fmt.Sprint(at.Unix()) {
		t.Fatalf("the squash's identity and date: %s", who)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || tip != base {
		t.Fatalf("a squash moved the feature branch to %s, %v", tip, err)
	}
	w := feature.(Worktree)
	if err := f.provider.Advance(ctx, w, candidate, commit); err == nil || !strings.Contains(err.Error(), "is at "+base+", not "+candidate) {
		t.Fatalf("an advance from another commit: %v", err)
	}
	for range 2 {
		if err := f.provider.Advance(ctx, w, base, commit); err != nil {
			t.Fatal(err)
		}
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || tip != commit {
		t.Fatalf("the feature branch is at %s, %v; want %s", tip, err, commit)
	}
	if count := git(t, "-C", f.clone, "rev-list", "--count", base+"..osmia/w1"); count != "1" {
		t.Fatalf("%s commits landed", count)
	}
	if status := git(t, "-C", w.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("the feature worktree after the advance:\n%s", status)
	}
	if data, err := os.ReadFile(filepath.Join(w.Path, "second.go")); err != nil || string(data) != "second.go\n" {
		t.Fatalf("the feature worktree's files: %q %v", data, err)
	}
	if _, err := f.provider.Squash(ctx, candidate, base, message, at); err == nil || !strings.Contains(err.Error(), "does not descend from") {
		t.Fatalf("a squash of a candidate not on its base: %v", err)
	}
}

func rebaseFixture(t *testing.T, f fixture) (base string, feature, unit Worktree) {
	t.Helper()
	ctx := context.Background()
	base = git(t, "-C", f.scratch, "rev-parse", "HEAD")
	git(t, "-C", f.clone, "branch", "osmia/w1", base)
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "feature-w1", Branch: "osmia/w1"})
	if err != nil {
		t.Fatal(err)
	}
	feature = acquired.(Worktree)
	acquired, err = f.provider.Acquire(ctx, vcs.Request{Name: "w1/u1", Ref: "osmia/w1", Branch: "osmia-unit/w1/u1"})
	if err != nil {
		t.Fatal(err)
	}
	return base, feature, acquired.(Worktree)
}

func (f fixture) commitFiles(t *testing.T, w Worktree, base string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(w.Path, name)
		if content == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	commit, err := f.provider.Snapshot(context.Background(), w, base)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func TestMoveRetriesPreservePendingEdits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.provider = f.project()
	base, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "feature", Branch: "attempt", Ref: base})
	if err != nil {
		t.Fatal(err)
	}
	w := acquired.(Worktree)
	attempt := f.commitFiles(t, w, base, map[string]string{"README": "attempt\n"})
	writeFiles(t, w.Path, map[string]string{"README": "pending\n"})
	if err := f.provider.Move(ctx, w, attempt, base); err == nil {
		t.Fatal("discard overwrote an overlapping edit")
	}
	if head, _, err := f.provider.Branch(ctx, w.Branch); err != nil || head != attempt {
		t.Errorf("refused discard left branch at %s, want %s: %v", head, attempt, err)
	}
	if got := readFile(t, filepath.Join(w.Path, "README")); got != "pending\n" {
		t.Fatalf("refused discard left README %q", got)
	}
	git(t, "-C", w.Path, "restore", "README")
	if err := f.project().Move(ctx, w, attempt, base); err != nil {
		t.Fatal(err)
	}
	if head, _, err := f.provider.Branch(ctx, w.Branch); err != nil || head != base {
		t.Fatalf("discard left branch at %s, want %s: %v", head, base, err)
	}
	if got := readFile(t, filepath.Join(w.Path, "README")); got != "widgets\n" {
		t.Fatalf("discard left README %q", got)
	}
	git(t, "-C", w.Path, "restore", "--source="+attempt, "--staged", "--worktree", "README")
	if err := f.project().Move(ctx, w, attempt, base); err != nil {
		t.Fatal(err)
	}
	if got := git(t, "-C", w.Path, "show", ":README"); got != "attempt" {
		t.Errorf("retry replaced the staged edit with %q", got)
	}
	if got := readFile(t, filepath.Join(w.Path, "README")); got != "attempt\n" {
		t.Errorf("retry replaced the worktree edit with %q", got)
	}
}

func TestRebaseMergesTheUnitsChangeOntoTheNewTip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, unit := rebaseFixture(t, f)
	landed := f.commitFiles(t, feature, base, map[string]string{"landed.go": "landed\n"})
	snapshot := f.commitFiles(t, unit, base, map[string]string{"unit.go": "unit\n"})
	if err := os.WriteFile(filepath.Join(unit.Path, "build.log"), []byte("ignored\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.clone, ".git", "info", "exclude"), []byte("build.log\n"), 0600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	message := "Rebase unit u1\n\nOsmia-Operation: op-1"
	commit, conflicts, err := f.provider.Rebase(ctx, landed, snapshot, message, at)
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("rebase %s %v: %v", commit, conflicts, err)
	}
	again, _, err := f.provider.Rebase(ctx, landed, snapshot, message, at)
	if err != nil || again != commit {
		t.Fatalf("a second rebase made %s, %v; want %s", again, err, commit)
	}
	got, err := f.provider.Commit(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Parents, []string{landed}) || got.Message != message {
		t.Fatalf("the rebased commit %+v", got)
	}
	if files := git(t, "-C", f.clone, "ls-tree", "-r", "--name-only", commit); files != "README\nlanded.go\nunit.go" {
		t.Fatalf("the rebased tree holds %q", files)
	}
	if who := git(t, "-C", f.clone, "log", "-1", "--format=%an <%ae> %at", commit); who != "Osmia <osmia@localhost> "+fmt.Sprint(at.Unix()) {
		t.Fatalf("the rebase's identity and date: %s", who)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia-unit/w1/u1"); err != nil || tip != snapshot {
		t.Fatalf("a rebase moved the unit branch to %s, %v", tip, err)
	}

	if err := f.provider.Move(ctx, unit, landed, commit); err == nil || !strings.Contains(err.Error(), "is at "+snapshot+", not "+landed) {
		t.Fatalf("a move from another commit: %v", err)
	}
	if err := f.provider.Move(ctx, unit, snapshot, commit); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		if head := git(t, "-C", unit.Path, "rev-parse", "HEAD"); head != commit {
			t.Fatalf("the unit worktree is at %s, not %s", head, commit)
		}
		if tip, _, err := f.provider.Branch(ctx, "osmia-unit/w1/u1"); err != nil || tip != commit {
			t.Fatalf("the unit branch is at %s, %v", tip, err)
		}
		if status := git(t, "-C", unit.Path, "status", "--porcelain"); status != "" {
			t.Fatalf("the unit worktree after the move:\n%s", status)
		}
		for name, want := range map[string]string{"landed.go": "landed\n", "unit.go": "unit\n", "build.log": "ignored\n"} {
			if data, err := os.ReadFile(filepath.Join(unit.Path, name)); err != nil || string(data) != want {
				t.Fatalf("%s holds %q, %v", name, data, err)
			}
		}
	}
	check()
	if err := f.provider.Move(ctx, unit, snapshot, commit); err != nil {
		t.Fatal(err)
	}
	check()
	git(t, "-C", unit.Path, "reset", "--hard", "--quiet", snapshot)
	git(t, "-C", unit.Path, "read-tree", "-u", "-m", snapshot, commit)
	restarted := &Git{Repository: f.provider.Repository, Directory: f.provider.Directory}
	if err := restarted.Move(ctx, unit, snapshot, commit); err != nil {
		t.Fatal(err)
	}
	check()
	writeFiles(t, unit.Path, map[string]string{"README": "staged"})
	git(t, "-C", unit.Path, "add", "README")
	writeFiles(t, unit.Path, map[string]string{"README": "unstaged"})
	if err := f.provider.Move(ctx, unit, snapshot, commit); err != nil {
		t.Fatal(err)
	}
	if got := git(t, "-C", unit.Path, "show", ":README"); got != "staged" {
		t.Errorf("a repeated move replaced the index with %q", got)
	}
	if got := readFile(t, filepath.Join(unit.Path, "README")); got != "unstaged" {
		t.Errorf("a repeated move replaced the pending edit with %q", got)
	}
}

func TestRebaseReportsConflictsAndMarkersFindsThem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, unit := rebaseFixture(t, f)
	base = f.commitFiles(t, feature, base, map[string]string{"gone.txt": "one\n"})
	git(t, "-C", unit.Path, "reset", "--hard", "--quiet", base)
	landed := f.commitFiles(t, feature, base, map[string]string{"README": "feature\n", "gone.txt": ""})
	snapshot := f.commitFiles(t, unit, base, map[string]string{"README": "unit\n", "gone.txt": "two\n", "clean.go": "clean\n"})
	commit, conflicts, err := f.provider.Rebase(ctx, landed, snapshot, "Rebase unit u1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(conflicts, []string{"README", "gone.txt"}) {
		t.Fatalf("conflicts %v", conflicts)
	}
	if parents := git(t, "-C", f.clone, "log", "-1", "--format=%P", commit); parents != landed {
		t.Fatalf("the conflicted commit's parents %s", parents)
	}
	readme := git(t, "-C", f.clone, "show", commit+":README")
	if !strings.HasPrefix(readme, "<<<<<<< "+landed+"\nfeature\n=======\nunit\n>>>>>>> "+snapshot) {
		t.Fatalf("the conflicted README:\n%s", readme)
	}
	if kept := git(t, "-C", f.clone, "show", commit+":gone.txt"); kept != "two" {
		t.Fatalf("the changed file the feature deleted holds %q", kept)
	}
	marked, err := f.provider.Markers(ctx, commit, []string{"README", "gone.txt", "missing.txt"})
	if err != nil || !slices.Equal(marked, []string{"README"}) {
		t.Fatalf("markers %v: %v", marked, err)
	}
	if err := f.provider.Move(ctx, unit, snapshot, commit); err != nil {
		t.Fatal(err)
	}
	resolved := f.commitFiles(t, unit, landed, map[string]string{"README": "feature and unit\n<<<<<<<< not a marker\n"})
	if marked, err := f.provider.Markers(ctx, resolved, conflicts); err != nil || len(marked) != 0 {
		t.Fatalf("markers after resolving %v: %v", marked, err)
	}
}

func (f fixture) replayLeftovers(t *testing.T) {
	t.Helper()
	if list := git(t, "-C", f.clone, "worktree", "list", "--porcelain"); strings.Contains(list, ".replay-") {
		t.Fatalf("the replay worktree is still listed:\n%s", list)
	}
	if paths, err := filepath.Glob(filepath.Join(f.provider.Directory, ".replay*")); err != nil || len(paths) != 0 {
		t.Fatalf("the replay left scratch directories %v: %v", paths, err)
	}
}

func TestReplayAppliesEachCommitOntoUpstream(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	first := f.commitFiles(t, feature, base, map[string]string{"a.go": "a\n"})
	second := f.commitFiles(t, feature, first, map[string]string{"a.go": "a2\n", "b.go": "b\n"})
	upstream := f.advance(t, "upstream.txt")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	commit, conflicts, err := f.provider.Replay(ctx, second, upstream, at)
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("replay %s %v: %v", commit, conflicts, err)
	}
	f.replayLeftovers(t)
	again, _, err := f.provider.Replay(ctx, second, upstream, at)
	if err != nil || again != commit {
		t.Fatalf("a second replay made %s, %v; want %s", again, err, commit)
	}
	if replayed := git(t, "-C", f.clone, "rev-list", "--reverse", upstream+".."+commit); len(strings.Fields(replayed)) != 2 {
		t.Fatalf("the replay holds %q on upstream", replayed)
	}
	if parent := git(t, "-C", f.clone, "rev-parse", commit+"~2"); parent != upstream {
		t.Fatalf("the replay starts from %s, not upstream %s", parent, upstream)
	}
	for i, original := range []string{second, first} {
		replayed := fmt.Sprintf("%s~%d", commit, i)
		for _, format := range []string{"%B", "%an <%ae> %at", "%cn <%ce> %ct"} {
			if got, want := git(t, "-C", f.clone, "log", "-1", "--format="+format, replayed), git(t, "-C", f.clone, "log", "-1", "--format="+format, original); got != want {
				t.Fatalf("replayed %s %s is %q, original %q", replayed, format, got, want)
			}
		}
	}
	if a := git(t, "-C", f.clone, "show", commit+":a.go"); a != "a2" {
		t.Fatalf("a.go holds %q", a)
	}
	if files := git(t, "-C", f.clone, "ls-tree", "-r", "--name-only", commit); files != "README\na.go\nb.go\nupstream.txt" {
		t.Fatalf("the replayed tree holds %q", files)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || tip != second {
		t.Fatalf("a replay moved the feature branch to %s, %v", tip, err)
	}
	if same, conflicts, err := f.provider.Replay(ctx, commit, upstream, at.Add(time.Hour)); err != nil || same != commit || len(conflicts) != 0 {
		t.Fatalf("a head on upstream replayed to %s %v: %v", same, conflicts, err)
	}
}

func TestReplayReportsConflictsAndLeavesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	head := f.commitFiles(t, feature, base, map[string]string{"README": "feature\n", "clean.go": "clean\n"})
	if err := os.WriteFile(filepath.Join(f.scratch, "README"), []byte("upstream\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "commit", "--quiet", "-am", "upstream README")
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	upstream, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	commit, conflicts, err := f.provider.Replay(ctx, head, upstream, time.Now())
	if err != nil || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("replay %q %v: %v", commit, conflicts, err)
	}
	f.replayLeftovers(t)
	if tip, _, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || tip != head {
		t.Fatalf("a conflicted replay moved the feature branch to %s, %v", tip, err)
	}
	if _, conflicts, err := f.provider.Replay(ctx, head, upstream, time.Now()); err != nil || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("a second replay %v: %v", conflicts, err)
	}
}

func TestExportWritesTheCommitsTrackedFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	if err := os.MkdirAll(filepath.Join(feature.Path, "cmd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(feature.Path, "cmd", "run.sh"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("README", filepath.Join(feature.Path, "link")); err != nil {
		t.Fatal(err)
	}
	commit := f.commitFiles(t, feature, base, map[string]string{"main.go": "package main\n"})
	if err := os.WriteFile(filepath.Join(feature.Path, "main.go"), []byte("uncommitted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "branch")
	if err := f.provider.Export(ctx, commit, dir); err != nil {
		t.Fatal(err)
	}
	var files []string
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(files, []string{"README", "cmd/run.sh", "link", "main.go"}) {
		t.Fatalf("exported %v", files)
	}
	if target, err := os.Readlink(filepath.Join(dir, "link")); err != nil || target != "README" {
		t.Fatalf("link points to %q, %v", target, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "main.go")); err != nil || string(data) != "package main\n" {
		t.Fatalf("main.go holds %q, %v", data, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "cmd", "run.sh")); err != nil || info.Mode().Perm()&0100 == 0 {
		t.Fatalf("run.sh lost its executable bit: %v %v", info, err)
	}
}

func TestReplayInStopsAtEachConflictAndContinuesFromTheResolvedFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	first := f.commitFiles(t, feature, base, map[string]string{"README": "feature\n", "clean.go": "clean\n"})
	second := f.commitFiles(t, feature, first, map[string]string{"NOTES": "feature notes\n"})
	if err := os.WriteFile(filepath.Join(f.scratch, "README"), []byte("upstream\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.scratch, "NOTES"), []byte("upstream notes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "add", "README", "NOTES")
	git(t, "-C", f.scratch, "commit", "--quiet", "-m", "upstream README and NOTES")
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	upstream, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: second, Branch: "osmia-drift/w1/1"})
	if err != nil {
		t.Fatal(err)
	}
	w := acquired.(Worktree)
	if _, _, replaying, err := f.provider.Replaying(ctx, w); err != nil || replaying {
		t.Fatalf("a fresh worktree is replaying: %t %v", replaying, err)
	}
	at := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	commit, conflicts, err := f.provider.ReplayIn(ctx, w, upstream, at)
	if err != nil || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("replay %q %v: %v", commit, conflicts, err)
	}
	stop, unmerged, replaying, err := f.provider.Replaying(ctx, w)
	if err != nil || !replaying || stop != first || !slices.Equal(unmerged, []string{"README"}) {
		t.Fatalf("the first stop %s %v %t: %v", stop, unmerged, replaying, err)
	}
	if stopped, found, err := f.provider.Workspace(ctx, "drift/w1"); err != nil || !found || stopped.Branch != "osmia-drift/w1/1" {
		t.Fatalf("the stopped worktree %+v %t: %v", stopped, found, err)
	}
	if again, err := f.provider.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: second, Branch: "osmia-drift/w1/1"}); err != nil || again.Directory() != w.Path {
		t.Fatalf("the stopped worktree acquired again %+v: %v", again, err)
	}
	if marked, err := f.provider.MarkedFiles(w, []string{"README", "clean.go", "missing"}); err != nil || !slices.Equal(marked, []string{"README"}) {
		t.Fatalf("marked files %v: %v", marked, err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "README"), []byte("upstream and feature\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if marked, err := f.provider.MarkedFiles(w, []string{"README"}); err != nil || len(marked) != 0 {
		t.Fatalf("a resolved file is marked %v: %v", marked, err)
	}
	commit, conflicts, err = f.provider.ContinueReplay(ctx, w, at)
	if err != nil || commit != "" || !slices.Equal(conflicts, []string{"NOTES"}) {
		t.Fatalf("continue %q %v: %v", commit, conflicts, err)
	}
	if stop, _, _, err := f.provider.Replaying(ctx, w); err != nil || stop != second {
		t.Fatalf("the second stop %s, want %s: %v", stop, second, err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "NOTES"), []byte("upstream and feature notes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	commit, conflicts, err = f.provider.ContinueReplay(ctx, w, at)
	if err != nil || commit == "" || len(conflicts) != 0 {
		t.Fatalf("the last continue %q %v: %v", commit, conflicts, err)
	}
	if _, _, replaying, err := f.provider.Replaying(ctx, w); err != nil || replaying {
		t.Fatalf("a finished replay is replaying: %t %v", replaying, err)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip != commit {
		t.Fatalf("the worktree's branch is at %s, not %s: %v", tip, commit, err)
	}
	if parent := git(t, "-C", f.clone, "rev-parse", commit+"~2"); parent != upstream {
		t.Fatalf("the replay starts from %s, not upstream %s", parent, upstream)
	}
	for i, original := range []string{second, first} {
		replayed := fmt.Sprintf("%s~%d", commit, i)
		if got, want := git(t, "-C", f.clone, "log", "-1", "--format=%B%an", replayed), git(t, "-C", f.clone, "log", "-1", "--format=%B%an", original); got != want {
			t.Fatalf("replayed %s is %q, original %q", replayed, got, want)
		}
	}
	for path, want := range map[string]string{"README": "upstream and feature", "NOTES": "upstream and feature notes", "clean.go": "clean"} {
		if got := git(t, "-C", f.clone, "show", commit+":"+path); got != want {
			t.Fatalf("%s holds %q, want %q", path, got, want)
		}
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia/w1"); err != nil || tip != second {
		t.Fatalf("the replay moved the feature branch to %s, %v", tip, err)
	}
}

func TestReplayInFromResumesAfterARestartAndRefusesLingeringMarkers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	head := f.commitFiles(t, feature, base, map[string]string{"README": "feature\n"})
	if err := os.WriteFile(filepath.Join(f.scratch, "README"), []byte("upstream\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "commit", "--quiet", "-am", "upstream README")
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	upstream, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: head, Branch: "osmia-drift/w1/1"})
	if err != nil {
		t.Fatal(err)
	}
	w := acquired.(Worktree)
	at := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	commit, conflicts, err := f.provider.ReplayIn(ctx, w, upstream, at)
	if err != nil || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("replay %q %v: %v", commit, conflicts, err)
	}

	restarted := &Git{Repository: f.provider.Repository, Directory: f.provider.Directory}
	stop, unmerged, replaying, err := restarted.Replaying(ctx, w)
	if err != nil || !replaying || stop != head || !slices.Equal(unmerged, []string{"README"}) {
		t.Fatalf("the restarted provider's view of the stop %s %v %t: %v", stop, unmerged, replaying, err)
	}

	if err := os.WriteFile(filepath.Join(w.Path, "README"), []byte("<<<<<<< mine\nupstream and feature\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if commit, conflicts, err := restarted.ContinueReplay(ctx, w, at); err == nil || !errors.Is(err, vcs.ErrUnresolved) || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("continuing with a marker left %q %v: %v", commit, conflicts, err)
	}
	if stop, _, replaying, err := restarted.Replaying(ctx, w); err != nil || !replaying || stop != head {
		t.Fatalf("a refused continue left the replay %s %t: %v", stop, replaying, err)
	}

	if err := os.WriteFile(filepath.Join(w.Path, "README"), []byte("upstream and feature\n"), 0600); err != nil {
		t.Fatal(err)
	}
	commit, conflicts, err = restarted.ContinueReplay(ctx, w, at)
	if err != nil || commit == "" || len(conflicts) != 0 {
		t.Fatalf("the resolved continue %q %v: %v", commit, conflicts, err)
	}
	if _, _, replaying, err := restarted.Replaying(ctx, w); err != nil || replaying {
		t.Fatalf("a finished replay is replaying: %t %v", replaying, err)
	}
	if tip, _, err := restarted.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip != commit {
		t.Fatalf("the worktree's branch is at %s, not %s: %v", tip, commit, err)
	}
	if got := git(t, "-C", f.clone, "show", commit+":README"); got != "upstream and feature" {
		t.Fatalf("README holds %q", got)
	}
	if parent := git(t, "-C", f.clone, "rev-parse", commit+"^"); parent != upstream {
		t.Fatalf("the replay starts from %s, not upstream %s", parent, upstream)
	}
}

func TestReplayInFromRecoversAStopBeforeTheFirstReattach(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	head := f.commitFiles(t, feature, base, map[string]string{"README": "feature\n"})
	if err := os.WriteFile(filepath.Join(f.scratch, "README"), []byte("upstream\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "commit", "--quiet", "-am", "upstream README")
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	upstream, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: head, Branch: "osmia-drift/w1/1"})
	if err != nil {
		t.Fatal(err)
	}
	w := acquired.(Worktree)

	boundary, err := f.provider.MergeBase(ctx, upstream, head)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.provider.saveReplayRecord(ctx, w, ReplayRecord{Branch: w.Branch, Head: head, Onto: upstream}); err != nil {
		t.Fatal(err)
	}
	if result, err := (gitvcs.Replayer{}).Replay(ctx, w, vcs.ReplayRequest{OldBase: boundary, Head: head, Onto: upstream}); err != nil || !result.InProgress {
		t.Fatalf("the seeded conflict %+v: %v", result, err)
	}

	restarted := &Git{Repository: f.provider.Repository, Directory: f.provider.Directory}
	stopped, found, err := restarted.Workspace(ctx, "drift/w1")
	if err != nil || !found || stopped.Branch != "osmia-drift/w1/1" {
		t.Fatalf("the restarted provider's view of the detached worktree %+v %t: %v", stopped, found, err)
	}
	if _, err := restarted.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: head, Branch: "osmia-drift/w1/1"}); err != nil {
		t.Fatalf("acquiring the detached worktree: %v", err)
	}

	at := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	if commit, conflicts, err := restarted.ContinueReplay(ctx, w, at); err == nil || !errors.Is(err, vcs.ErrUnresolved) || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("continuing before resolving %q %v: %v", commit, conflicts, err)
	}
	if tip, _, err := restarted.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip != upstream {
		t.Fatalf("the branch after the recovered reattach is %s, want %s: %v", tip, upstream, err)
	}
	if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != "refs/heads/osmia-drift/w1/1" {
		t.Fatalf("HEAD is %s, not attached to the branch", got)
	}

	if err := os.WriteFile(filepath.Join(w.Path, "README"), []byte("upstream and feature\n"), 0600); err != nil {
		t.Fatal(err)
	}
	commit, conflicts, err := restarted.ContinueReplay(ctx, w, at)
	if err != nil || commit == "" || len(conflicts) != 0 {
		t.Fatalf("the resolved continue %q %v: %v", commit, conflicts, err)
	}
	if tip, _, err := restarted.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip != commit {
		t.Fatalf("the worktree's branch is at %s, not %s: %v", tip, commit, err)
	}
	if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != "refs/heads/osmia-drift/w1/1" {
		t.Fatalf("HEAD is %s, not attached to the branch", got)
	}
	if _, _, replaying, err := restarted.Replaying(ctx, w); err != nil || replaying {
		t.Fatalf("a finished replay is replaying: %t %v", replaying, err)
	}
}

func TestReplayInFromRecoversAFinishedReplayNeverReattached(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	head := f.commitFiles(t, feature, base, map[string]string{"feature.go": "feature\n"})
	upstream := f.advance(t, "upstream.txt")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: head, Branch: "osmia-drift/w1/1"})
	if err != nil {
		t.Fatal(err)
	}
	w := acquired.(Worktree)

	boundary, err := f.provider.MergeBase(ctx, upstream, head)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.provider.saveReplayRecord(ctx, w, ReplayRecord{Branch: w.Branch, Head: head, Onto: upstream}); err != nil {
		t.Fatal(err)
	}
	result, err := (gitvcs.Replayer{}).Replay(ctx, w, vcs.ReplayRequest{OldBase: boundary, Head: head, Onto: upstream})
	if err != nil || result.InProgress {
		t.Fatalf("the seeded replay %+v: %v", result, err)
	}
	expected := result.Candidate

	restarted := &Git{Repository: f.provider.Repository, Directory: f.provider.Directory}
	stopped, found, err := restarted.Workspace(ctx, "drift/w1")
	if err != nil || !found || stopped.Branch != "osmia-drift/w1/1" {
		t.Fatalf("the restarted provider's view of the finished worktree %+v %t: %v", stopped, found, err)
	}
	if _, err := restarted.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: head, Branch: "osmia-drift/w1/1"}); err != nil {
		t.Fatalf("acquiring the finished worktree: %v", err)
	}

	at := time.Date(2026, 10, 9, 13, 0, 0, 0, time.UTC)
	commit, conflicts, err := restarted.ReplayInFrom(ctx, w, "", upstream, at)
	if err != nil || commit != expected || len(conflicts) != 0 {
		t.Fatalf("the retried replay %q %v: %v, want %s", commit, conflicts, err, expected)
	}
	if tip, _, err := restarted.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip != expected {
		t.Fatalf("the worktree's branch is at %s, not %s: %v", tip, expected, err)
	}
	if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != "refs/heads/osmia-drift/w1/1" {
		t.Fatalf("HEAD is %s, not attached to the branch", got)
	}
	if head := git(t, "-C", w.Path, "rev-parse", "HEAD"); head != expected {
		t.Fatalf("the worktree's HEAD is %s, not %s", head, expected)
	}
	if got := git(t, "-C", f.clone, "show", expected+":feature.go"); got != "feature" {
		t.Fatalf("feature.go holds %q", got)
	}
	if _, _, replaying, err := restarted.Replaying(ctx, w); err != nil || replaying {
		t.Fatalf("a finished replay is replaying: %t %v", replaying, err)
	}
}

func TestAbortReplayRestoresThePreReplayTip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	base, feature, _ := rebaseFixture(t, f)
	first := f.commitFiles(t, feature, base, map[string]string{"clean.go": "clean\n"})
	second := f.commitFiles(t, feature, first, map[string]string{"README": "feature\n"})
	if err := os.WriteFile(filepath.Join(f.scratch, "README"), []byte("upstream\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "commit", "--quiet", "-am", "upstream README")
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	upstream, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(ctx, vcs.Request{Name: "drift/w1", Ref: second, Branch: "osmia-drift/w1/1"})
	if err != nil {
		t.Fatal(err)
	}
	w := acquired.(Worktree)
	at := time.Date(2026, 10, 9, 14, 0, 0, 0, time.UTC)
	commit, conflicts, err := f.provider.ReplayIn(ctx, w, upstream, at)
	if err != nil || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("replay %q %v: %v", commit, conflicts, err)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip == second || tip == upstream {
		t.Fatalf("the branch before the abort is %s: %v", tip, err)
	}

	if err := f.provider.AbortReplay(ctx, w); err != nil {
		t.Fatalf("aborting: %v", err)
	}
	if tip, _, err := f.provider.Branch(ctx, "osmia-drift/w1/1"); err != nil || tip != second {
		t.Fatalf("the worktree's branch is at %s, not its pre-replay tip %s: %v", tip, second, err)
	}
	if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != "refs/heads/osmia-drift/w1/1" {
		t.Fatalf("HEAD is %s, not attached to the branch", got)
	}
	if head := git(t, "-C", w.Path, "rev-parse", "HEAD"); head != second {
		t.Fatalf("the worktree's HEAD is %s, not its pre-replay tip %s", head, second)
	}
	if status := git(t, "-C", w.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("the aborted worktree is not clean:\n%s", status)
	}
	if data, err := os.ReadFile(filepath.Join(w.Path, "README")); err != nil || string(data) != "feature\n" {
		t.Fatalf("README holds %q, %v", data, err)
	}
	if _, _, replaying, err := f.provider.Replaying(ctx, w); err != nil || replaying {
		t.Fatalf("an aborted replay is still replaying: %t %v", replaying, err)
	}

	commit, conflicts, err = f.provider.ReplayIn(ctx, w, upstream, at)
	if err != nil || commit != "" || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("replaying again after the abort %q %v: %v", commit, conflicts, err)
	}
}

func TestReplayFromDropsSquashedDependencyHistory(t *testing.T) {
	for _, backend := range []string{"git"} {
		t.Run(backend, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			base, feature, _ := rebaseFixture(t, f)
			parent1 := f.commitFiles(t, feature, base, map[string]string{"parent.go": "one\n"})
			parent2 := f.commitFiles(t, feature, parent1, map[string]string{"parent.go": "two\n"})
			child1 := f.commitFiles(t, feature, parent2, map[string]string{"child.go": "one\n"})
			child2 := f.commitFiles(t, feature, child1, map[string]string{"child.go": "two\n"})
			at := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
			squashed, err := f.provider.Squash(ctx, base, parent2, "Integrate dependency", at)
			if err != nil {
				t.Fatal(err)
			}
			var g Provider = f.provider
			commit, conflicts, err := g.ReplayFrom(ctx, parent2, child2, squashed, at)
			if err != nil || len(conflicts) != 0 {
				t.Fatalf("replay %s %v %v", commit, conflicts, err)
			}
			if commits := strings.Fields(git(t, "-C", f.clone, "rev-list", squashed+".."+commit)); len(commits) != 2 {
				t.Fatalf("replayed dependency history: %v", commits)
			}
			if got := git(t, "-C", f.clone, "show", commit+":parent.go"); got != "two" {
				t.Fatalf("parent content %q", got)
			}
			if got := git(t, "-C", f.clone, "show", commit+":child.go"); got != "two" {
				t.Fatalf("child content %q", got)
			}
			again, _, err := g.ReplayFrom(ctx, parent2, child2, squashed, at)
			if err != nil || again != commit {
				t.Fatalf("retry %s %v", again, err)
			}
		})
	}
}

func TestReplayInFromResumesAfterSquashedDependencyConflict(t *testing.T) {
	for _, backend := range []string{"git"} {
		t.Run(backend, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			base, feature, _ := rebaseFixture(t, f)
			parent1 := f.commitFiles(t, feature, base, map[string]string{"parent.go": "one\n"})
			parent2 := f.commitFiles(t, feature, parent1, map[string]string{"parent.go": "two\n"})
			child := f.commitFiles(t, feature, parent2, map[string]string{"parent.go": "child\n", "child.go": "child\n"})
			at := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
			squashed, err := f.provider.Squash(ctx, base, parent2, "Integrate parent", at)
			if err != nil {
				t.Fatal(err)
			}
			upstreamWork, err := f.provider.Acquire(ctx, vcs.Request{Name: "upstream-edit", Ref: squashed, Branch: "upstream-edit"})
			if err != nil {
				t.Fatal(err)
			}
			upstream := f.commitFiles(t, upstreamWork.(Worktree), squashed, map[string]string{"parent.go": "upstream\n"})
			var g Provider = f.provider
			acquired, err := g.Acquire(ctx, vcs.Request{Name: "resolve-child", Ref: child, Branch: "resolve-child"})
			if err != nil {
				t.Fatal(err)
			}
			w := acquired.(Worktree)
			_, conflicts, err := g.ReplayInFrom(ctx, w, parent2, upstream, at)
			if err != nil || !slices.Equal(conflicts, []string{"parent.go"}) {
				t.Fatalf("conflict %v %v", conflicts, err)
			}
			switch p := g.(type) {
			case *Git:
				g = &Git{Repository: p.Repository, Directory: p.Directory, host: p.host, upstream: p.upstream, fork: p.fork}
			}
			_, paths, running, err := g.Replaying(ctx, w)
			if err != nil || !running || !slices.Equal(paths, conflicts) {
				t.Fatalf("recovered %v %v %v", paths, running, err)
			}
			if err := os.WriteFile(filepath.Join(w.Path, "parent.go"), []byte("combined\n"), 0600); err != nil {
				t.Fatal(err)
			}
			commit, conflicts, err := g.ContinueReplay(ctx, w, at)
			if err != nil || len(conflicts) != 0 {
				t.Fatalf("continue %s %v %v", commit, conflicts, err)
			}
			if count := len(strings.Fields(git(t, "-C", f.clone, "rev-list", upstream+".."+commit))); count != 1 {
				t.Fatalf("replayed %d commits; dependency leaked", count)
			}
			if got := git(t, "-C", f.clone, "show", commit+":parent.go"); got != "combined" {
				t.Fatal(got)
			}
		})
	}
}

func TestIntegratedComparesContentNotHistory(t *testing.T) {
	for _, backend := range []string{"git"} {
		t.Run(backend, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			base, feature, _ := rebaseFixture(t, f)
			parent1 := f.commitFiles(t, feature, base, map[string]string{"parent.go": "one\n"})
			parent2 := f.commitFiles(t, feature, parent1, map[string]string{"parent.go": "two\n", "other.go": "other\n"})
			at := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
			var g Provider = f.provider
			check := func(onto string, want bool) {
				t.Helper()
				refs := git(t, "-C", f.clone, "for-each-ref")
				if ok, err := g.Integrated(ctx, parent2, onto); err != nil || ok != want {
					t.Fatalf("Integrated(%s) = %v, %v; want %v", onto, ok, err, want)
				}
				if after := git(t, "-C", f.clone, "for-each-ref"); after != refs {
					t.Fatalf("Integrated moved refs:\n%s\nwant\n%s", after, refs)
				}
			}
			check(base, false)
			squashed, err := f.provider.Squash(ctx, base, parent2, "Integrate dependency", at)
			if err != nil {
				t.Fatal(err)
			}
			git(t, "-C", feature.Path, "reset", "--hard", "--quiet", squashed)
			upstream := f.commitFiles(t, feature, squashed, map[string]string{"upstream.go": "upstream\n"})
			check(upstream, true)
			partial := f.commitFiles(t, feature, upstream, map[string]string{"other.go": ""})
			check(partial, false)
			git(t, "-C", feature.Path, "reset", "--hard", "--quiet", base)
			conflicting := f.commitFiles(t, feature, base, map[string]string{"parent.go": "three\n", "other.go": "other\n"})
			check(conflicting, false)
		})
	}
}

func TestFetchCapturesItsOwnCommitWhileAnotherFetchMovesTheRef(t *testing.T) {
	f := newFixture(t)
	first := f.advance(t, "first")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gate := t.TempDir()
	ready := filepath.Join(gate, "ready")
	resume := filepath.Join(gate, "resume")
	for _, path := range []string{ready, resume} {
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\ncase \" $* \" in\n*' rev-parse --verify '*)\n if mkdir '" + gate + "/claimed' 2>/dev/null; then\n echo ready > '" + ready + "'\n read resume < '" + resume + "'\n fi\n;;\nesac\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(gate, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gate+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	type result struct {
		commit string
		err    error
	}
	fetched := make(chan result, 1)
	go func() { commit, err := f.provider.Fetch(ctx, "upstream", "main"); fetched <- result{commit, err} }()
	opened := make(chan error, 1)
	go func() {
		file, err := os.Open(ready)
		if err == nil {
			var buf [16]byte
			_, err = file.Read(buf[:])
			file.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("fetch did not reach capture boundary")
	}
	second := f.advance(t, "second")
	if got, err := (&Git{Repository: filepath.Join(f.clone, ".git")}).Fetch(ctx, "upstream", "main"); err != nil || got != second {
		t.Fatalf("second fetch %s: %v", got, err)
	}
	file, err := os.OpenFile(resume, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("resume\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	select {
	case got := <-fetched:
		if got.err != nil || got.commit != first {
			t.Fatalf("first fetch %s: %v; want %s", got.commit, got.err, first)
		}
	case <-ctx.Done():
		t.Fatal("first fetch did not finish")
	}
	if got := git(t, "-C", f.clone, "rev-parse", "refs/remotes/upstream/main"); got != second {
		t.Fatalf("tracking ref %s, want %s", got, second)
	}
	if refs := git(t, "-C", f.clone, "for-each-ref", "--format=%(refname)", "refs/osmia/fetch/"); refs != "" {
		t.Fatalf("temporary refs retained: %s", refs)
	}
}

func TestInterruptedMoveFinishesBeforeTheNextWorktreeUser(t *testing.T) {
	t.Parallel()
	for _, next := range []string{"different target", "acquire", "branch", "symlink", "unrelated", "snapshot", "unexpected head", "completed", "overlap", "staged reversal"} {
		t.Run(next, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			base, w, other := rebaseFixture(t, f)
			attempt := f.commitFiles(t, w, base, map[string]string{"attempt": "discard me"})
			target := f.commitFiles(t, other, base, map[string]string{"other": "different"})
			edit := func(name string) {
				writeFiles(t, w.Path, map[string]string{name: "staged"})
				git(t, "-C", w.Path, "add", name)
				writeFiles(t, w.Path, map[string]string{name: "unstaged"})
			}
			edit("README")
			lock := filepath.Join(f.provider.Repository, "refs", "heads", w.Branch+".lock")
			if err := os.WriteFile(lock, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := f.provider.Move(WithOperation(ctx, "discard"), w, attempt, base); err == nil {
				t.Fatal("moved a locked branch")
			}
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(w.Path, "attempt")); !os.IsNotExist(err) || git(t, "-C", w.Path, "rev-parse", "HEAD") != attempt {
				t.Fatal("did not stop between the file and branch updates")
			}
			edit("later")
			g := &Git{Repository: f.provider.Repository, Directory: f.provider.Directory}
			want := base
			switch next {
			case "different target":
				if err := g.Move(ctx, w, attempt, target); err == nil {
					t.Fatal("accepted a stale source for a different move")
				}
			case "unrelated":
				g.Directory = t.TempDir()
				want = attempt
				if tip, _, err := g.Branch(ctx, w.Branch); err != nil || tip != want {
					t.Fatalf("unrelated branch read %s: %v", tip, err)
				}
			case "branch", "symlink":
				if next == "symlink" {
					alias := filepath.Join(t.TempDir(), "linked")
					if err := os.Symlink(g.Directory, alias); err != nil {
						t.Fatal(err)
					}
					g.Directory = alias
				}
				if tip, _, err := g.Branch(ctx, w.Branch); err != nil || tip != base {
					t.Fatalf("branch read %s: %v", tip, err)
				}
			case "acquire":
				if _, err := g.Acquire(ctx, vcs.Request{Name: "feature-w1", Branch: w.Branch}); err != nil {
					t.Fatal(err)
				}
			case "snapshot":
				snapshot, err := g.Snapshot(ctx, w, base)
				if err != nil {
					t.Fatal(err)
				}
				if parent := git(t, "-C", w.Path, "rev-parse", snapshot+"^"); parent != base {
					t.Fatalf("snapshot used %s as parent, want %s", parent, base)
				}
				return
			case "overlap", "staged reversal":
				want = attempt
				content := "pending"
				if next == "staged reversal" {
					content = "discard me"
					git(t, "-C", w.Path, "restore", "--source="+attempt, "--staged", "--worktree", "attempt")
				} else {
					writeFiles(t, w.Path, map[string]string{"attempt": content})
				}
				if err := g.Move(ctx, w, attempt, base); err == nil {
					t.Fatal("accepted an overlapping edit")
				}
				if got := readFile(t, filepath.Join(w.Path, "attempt")); got != content {
					t.Fatalf("lost overlapping edit: %q", got)
				}
			case "unexpected head":
				want = target
				git(t, "-C", w.Path, "update-ref", "HEAD", target)
				if _, _, err := g.Workspace(ctx, "feature-w1"); err == nil || !strings.Contains(err.Error(), w.Path) {
					t.Fatalf("unexpected HEAD: %v", err)
				}
			case "completed":
				git(t, "-C", w.Path, "update-ref", "HEAD", base)
				git(t, "-C", w.Path, "restore", "--source="+attempt, "--staged", "--worktree", "attempt")
				if _, _, err := g.Workspace(ctx, "feature-w1"); err != nil {
					t.Fatal(err)
				}
				if got := git(t, "-C", w.Path, "show", ":attempt"); got != "discard me" {
					t.Fatalf("lost post-move edit: %q", got)
				}
			}
			if got := git(t, "-C", w.Path, "rev-parse", "HEAD"); got != want {
				t.Fatalf("HEAD at %s, want %s", got, want)
			}
			for _, name := range []string{"README", "later"} {
				if got := git(t, "-C", w.Path, "show", ":"+name); got != "staged" {
					t.Errorf("%s index: %q", name, got)
				}
				if got := readFile(t, filepath.Join(w.Path, name)); got != "unstaged" {
					t.Errorf("%s file: %q", name, got)
				}
			}
		})
	}
}

func TestMoveInterruptedAtReadTree(t *testing.T) {
	for _, stop := range []string{"before", "after", "after with restoration"} {
		t.Run(stop, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			best, w, _ := rebaseFixture(t, f)
			attempt := f.commitFiles(t, w, best, map[string]string{"attempt": "discard me"})
			bin := t.TempDir()
			real, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
case " $* " in
  *" --dry-run "*) ;;
  *" read-tree "*)
    if [ "` + stop + `" != before ]; then "` + real + `" "$@" || exit 1; fi
    exit 99 ;;
esac
exec "` + real + `" "$@"
`
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			path := os.Getenv("PATH")
			t.Setenv("PATH", bin+":"+path)
			if err := f.provider.Move(ctx, w, attempt, best); !exitCode(err, 99) {
				t.Fatalf("stop at read-tree: %v", err)
			}
			t.Setenv("PATH", path)
			writeFiles(t, w.Path, map[string]string{"README": "staged"})
			git(t, "-C", w.Path, "add", "README")
			writeFiles(t, w.Path, map[string]string{"README": "unstaged"})
			if stop == "after with restoration" {
				git(t, "-C", w.Path, "restore", "--source="+attempt, "--staged", "--worktree", "attempt")
			}
			head, _, err := f.provider.Branch(ctx, w.Branch)
			if stop == "after with restoration" {
				if err == nil || git(t, "-C", w.Path, "rev-parse", "HEAD") != attempt || git(t, "-C", w.Path, "show", ":attempt") != "discard me" || readFile(t, filepath.Join(w.Path, "attempt")) != "discard me" {
					t.Fatal("accepted or lost the staged restoration")
				}
			} else if err != nil || head != best || git(t, "-C", w.Path, "status", "--porcelain", "--", "attempt") != "" {
				t.Fatalf("discard after restart: %s %v", head, err)
			}
			if git(t, "-C", w.Path, "show", ":README") != "staged" || readFile(t, filepath.Join(w.Path, "README")) != "unstaged" {
				t.Fatal("lost independent edits")
			}
		})
	}
}

func TestReviewRepositoryUsesOnlyTheRecordedRevisions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.clone, "rev-parse", "HEAD")
	previous := f.advance(t, "diff.patch")
	reviewed := f.advance(t, "since-last-review.patch")
	f.advance(t, "later")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	view := t.TempDir()
	if err := f.provider.ReviewRepository(ctx, view, base, reviewed, previous); err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]string{"osmia-base": base, "osmia-previous": previous, "osmia-reviewed": reviewed, "HEAD": reviewed} {
		if got := git(t, "-C", view, "rev-parse", name); got != expected {
			t.Errorf("%s=%s, want %s", name, got, expected)
		}
	}
	if got := git(t, "-C", view, "diff", "--name-only", "osmia-previous", "osmia-reviewed"); got != "since-last-review.patch" {
		t.Errorf("follow-up changes %q", got)
	}
	if got := git(t, "-C", view, "diff", "--name-only", "osmia-base", "osmia-reviewed"); got != "diff.patch\nsince-last-review.patch" {
		t.Errorf("full changes %q", got)
	}
	if got := git(t, "-C", view, "status", "--porcelain"); got != "" {
		t.Errorf("checkout differs from reviewed: %s", got)
	}
	if got := git(t, "-C", view, "for-each-ref", "--format=%(refname)"); got != "refs/tags/osmia-base\nrefs/tags/osmia-previous\nrefs/tags/osmia-reviewed" {
		t.Errorf("unexpected refs: %s", got)
	}
	if got := git(t, "-C", view, "remote"); got != "" {
		t.Errorf("unexpected remotes: %s", got)
	}
	for _, name := range []string{"hooks", "objects/info/alternates", "commondir", "worktrees", "FETCH_HEAD"} {
		if _, err := os.Lstat(filepath.Join(view, ".git", name)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s: %v", name, err)
		}
	}
	if err := f.provider.ReviewRepository(ctx, t.TempDir(), base, base, ""); err != nil {
		t.Fatalf("identical revisions: %v", err)
	}
}

func TestReviewRepositoryRefusesInvalidComparisonsBeforeCheckout(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	base := git(t, "-C", f.clone, "rev-parse", "HEAD")
	next := f.advance(t, "next")
	last := f.advance(t, "last")
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("e", 40)
	for _, tc := range []struct{ base, reviewed, previous, reason string }{
		{"main", next, "", "invalid recorded commit"},
		{base, missing, "", "unavailable"},
		{base, next, missing, "unavailable"},
		{next, base, "", "does not descend"},
		{base, next, last, "does not descend"},
		{next, last, base, "does not descend"},
	} {
		view := filepath.Join(t.TempDir(), "view")
		err := f.provider.ReviewRepository(ctx, view, tc.base, tc.reviewed, tc.previous)
		if err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("comparison %+v: %v", tc, err)
		}
		if _, err := os.Lstat(view); !os.IsNotExist(err) {
			t.Errorf("prepared invalid view: %v", err)
		}
	}
}
