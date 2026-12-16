package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/vcs"
)

func TestGitConcurrentWorktreeUpkeep(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, name := range []string{"a", "b"} {
		go func() {
			<-start
			g := &Git{Repository: filepath.Join(f.clone, ".git"), Directory: f.provider.Directory}
			for n := range 10 {
				w, err := g.Acquire(ctx, vcs.Request{Name: name, Branch: name, Ref: "main"})
				if err != nil {
					results <- err
					return
				}
				if n%2 == 0 {
					err = os.RemoveAll(w.Directory())
					if err == nil {
						if n%4 == 0 {
							_, found, lookupErr := g.Workspace(ctx, name)
							err = lookupErr
							if found && err == nil {
								err = errors.New("missing worktree remained registered")
							}
						} else {
							err = g.Prune(ctx)
						}
					}
				} else {
					err = g.Release(ctx, w)
				}
				if err != nil {
					results <- err
					return
				}
			}
			results <- nil
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	entries, err := f.provider.list(ctx)
	if err != nil || len(entries) != 1 || entries[0].path != f.clone {
		t.Fatalf("worktree list after concurrent upkeep: %+v: %v", entries, err)
	}
}

func TestGitForgetsAWorktreeWhoseDirectoryIsHalfRemoved(t *testing.T) {
	t.Parallel()
	for name, forget := range map[string]func(*Git, context.Context) error{
		"prune": func(g *Git, ctx context.Context) error { return g.Prune(ctx) },
		"workspace": func(g *Git, ctx context.Context) error {
			if _, found, err := g.Workspace(ctx, "a"); err != nil || found {
				return fmt.Errorf("half-removed worktree found %t: %w", found, err)
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			ctx := context.Background()
			req := vcs.Request{Name: "a", Branch: "a", Ref: "main"}
			w, err := f.provider.Acquire(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, w.Directory(), map[string]string{"leftover.txt": "not yet deleted\n"})
			if err := os.Remove(filepath.Join(w.Directory(), ".git")); err != nil {
				t.Fatal(err)
			}
			if err := forget(f.provider, ctx); err != nil {
				t.Fatal(err)
			}
			entries, err := f.provider.list(ctx)
			if err != nil || len(entries) != 1 || entries[0].path != f.clone {
				t.Fatalf("worktree list after forgetting: %+v: %v", entries, err)
			}
			if _, err := f.provider.Acquire(ctx, req); err != nil {
				t.Fatalf("worktree not made again: %v", err)
			}
		})
	}
}

func TestGitConcurrentReplaysUseOperationScratchWorktrees(t *testing.T) {
	f := newFixture(t)
	base := git(t, "-C", f.clone, "rev-parse", "HEAD")
	onto := f.advance(t, "upstream.txt")
	if _, err := f.provider.Fetch(context.Background(), "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	w, err := f.provider.Acquire(context.Background(), vcs.Request{Name: "unit", Branch: "unit", Ref: base})
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, w.Directory(), map[string]string{"unit.txt": "unit\n"})
	head, err := f.provider.Snapshot(context.Background(), w.(Worktree), base)
	if err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gate := t.TempDir()
	wrapper := filepath.Join(t.TempDir(), "git")
	script := `#!/bin/sh
scratch="$2"
case "$PWD" in *".replay-"*) scratch="$PWD";; esac
case "$scratch" in
 *".replay-"*)
  touch "` + gate + `/$(basename "$scratch")"
  while [ ! -f "` + gate + `/release" ]; do sleep 0.01; done;;
esac
exec "` + realGit + `" "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(wrapper)+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	type result struct {
		commit    string
		conflicts []string
		err       error
	}
	results := make(chan result, 2)
	for _, op := range []string{"stream-a/replay-1", "stream-b/replay-1"} {
		go func() {
			c, paths, err := f.provider.ReplayFrom(WithOperation(ctx, op), base, head, onto, time.Now())
			results <- result{c, paths, err}
		}()
	}
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(gate, "release"), nil, 0600) })
	if !pollUntil(func() bool { entries, _ := os.ReadDir(gate); return len(entries) == 2 }) {
		cancel()
		t.Fatal("both operation scratch worktrees did not coexist")
	}
	if err := os.WriteFile(filepath.Join(gate, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var commits []string
	for range 2 {
		r := <-results
		if r.err != nil || len(r.conflicts) != 0 {
			t.Fatalf("replay %+v", r)
		}
		commits = append(commits, r.commit)
	}
	if commits[0] != commits[1] || commits[0] == head {
		t.Fatalf("replayed commits %v", commits)
	}
	for _, op := range []string{"stream-a/replay-1", "stream-b/replay-1"} {
		if _, err := os.Stat(filepath.Join(gate, ReplayName(op))); err != nil {
			t.Fatalf("scratch not used for %s: %v", op, err)
		}
		if _, err := os.Stat(f.provider.path(ReplayName(op))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("scratch not removed: %v", err)
		}
	}
}

func TestFetchRetriesARefLockedByAnotherFetch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.provider.Fetch(ctx, "upstream", "main"); err != nil {
		t.Fatal(err)
	}
	want := f.advance(t, "next.txt")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	lock := filepath.Join(f.clone, ".git", "refs", "remotes", "upstream", "main.lock")
	script := `#!/bin/sh
case " $* " in
 *" fetch "*)
  echo fetch >> "` + dir + `/attempts"
  if [ ! -f "` + dir + `/collided" ]; then
   touch "` + dir + `/collided" "` + lock + `"
   "` + realGit + `" "$@"
   status=$?
   rm "` + lock + `"
   exit "$status"
  fi;;
esac
exec "` + realGit + `" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	got, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil || got != want {
		t.Fatalf("fetch got %s, want %s: %v", got, want, err)
	}
	if attempts := readFile(t, filepath.Join(dir, "attempts")); attempts != "fetch\nfetch\n" {
		t.Fatalf("fetch attempts %q", attempts)
	}
}

func TestFetchCollisionClassification(t *testing.T) {
	for _, text := range []string{"authentication failed", "cannot lock ref: permission denied", "connection refused"} {
		if fetchRefCollision(errors.New(text)) {
			t.Fatal(text)
		}
	}
}

func TestGitOtherRefsAndFetchDoNotWaitForWorktreeLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	g := f.project()
	base, err := g.Fetch(t.Context(), "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	git(t, "-C", g.Repository, "branch", "feature", base)
	next := f.advance(t, "next.txt")
	_, unlock, err := lockClone(t.Context(), g.Repository)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got, _, err := f.project().Branch(ctx, "feature"); err != nil || got != base {
		t.Fatalf("read while worktree locked got %s, want %s: %v", got, base, err)
	}
	if got, err := f.project().Fetch(ctx, "upstream", "main"); err != nil || got != next {
		t.Fatalf("fetch while worktree locked got %s, want %s: %v", got, next, err)
	}
}
