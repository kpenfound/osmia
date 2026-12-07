package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/workspace"
)

type snapshotFixture struct {
	project                config.Project
	home, source, upstream string
}

func newSnapshotFixture(t *testing.T) snapshotFixture {
	t.Helper()
	home := t.TempDir()
	source := filepath.Join(home, "source")
	upstream := filepath.Join(home, "acme", "widgets.git")
	clone := filepath.Join(home, "clone")
	gitIn(t, home, home, "init", "-b", "main", source)
	if err := os.WriteFile(filepath.Join(source, "code"), []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, home, source, "add", ".")
	gitIn(t, home, source, "commit", "-m", "base")
	gitIn(t, home, home, "clone", "--bare", source, upstream)
	fork := filepath.Join(home, "fork.git")
	gitIn(t, home, home, "clone", "--bare", source, fork)
	gitIn(t, home, home, "clone", fork, clone)
	gitIn(t, home, clone, "remote", "add", "upstream", upstream)
	return snapshotFixture{project: config.Project{ID: "project", Clone: clone, Upstream: "acme/widgets", BaseBranch: "main"}, home: home, source: source, upstream: upstream}
}

func (f snapshotFixture) advance(t *testing.T, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.source, "code"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.home, f.source, "add", ".")
	gitIn(t, f.home, f.source, "commit", "-m", content)
	gitIn(t, f.home, f.source, "push", f.upstream, "main")
	return gitIn(t, f.home, f.source, "rev-parse", "HEAD")
}

func snapshotScope() coreadapter.Scope {
	return coreadapter.Scope{Project: "project", Workstream: "stream", Unit: "unit", Thread: "thread", Turn: "turn", Role: "designer"}
}

func TestDesignSnapshotsPinUpstreamAndPreserveCheckout(t *testing.T) {
	t.Parallel()
	f := newSnapshotFixture(t)
	p := f.project
	gitIn(t, f.home, p.Clone, "checkout", "-b", "workstream")
	worktree := filepath.Join(f.home, "worktree")
	gitIn(t, f.home, p.Clone, "worktree", "add", "-b", "other", worktree)
	if err := os.WriteFile(filepath.Join(p.Clone, "code"), []byte("dirty"), 0600); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		return gitIn(t, f.home, p.Clone, "rev-parse", "HEAD") +
			gitIn(t, f.home, p.Clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/") +
			gitIn(t, f.home, p.Clone, "status", "--porcelain") +
			gitIn(t, f.home, p.Clone, "worktree", "list", "--porcelain")
	}
	before := state()
	want := f.advance(t, "upstream")
	registry := designSnapshotRegistry{directory: t.TempDir()}
	scope := snapshotScope()
	owner, err := registry.acquire(scope)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.release(scope)
	first, err := owner.Resolve(context.Background(), p)
	if err != nil || first != (intake.DesignSnapshot{Project: p.ID, Clone: p.Clone, Upstream: p.Upstream, BaseBranch: p.BaseBranch, Commit: want}) {
		t.Fatalf("snapshot %+v, %v; want commit %s", first, err, want)
	}
	next := f.advance(t, "next")
	g := &workspace.Git{Clone: p.Clone}
	if got, err := g.Fetch(context.Background(), "upstream", "main"); err != nil || got != next {
		t.Fatalf("other fetch %s: %v", got, err)
	}
	lookup, err := registry.lookup(scope)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := lookup.Resolve(context.Background(), p); err != nil || got != first {
		t.Fatalf("pin changed: %+v %v", got, err)
	}
	scope.Turn = "next"
	second, err := registry.acquire(scope)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.release(scope)
	if got, err := second.Resolve(context.Background(), p); err != nil || got.Commit != next {
		t.Fatalf("next turn %+v: %v", got, err)
	}
	other := newSnapshotFixture(t)
	other.project.ID = "other"
	otherWant := other.advance(t, "independent")
	if got, err := owner.Resolve(context.Background(), other.project); err != nil || got.Commit != otherWant || got.Project != other.project.ID {
		t.Fatalf("other project %+v: %v", got, err)
	}
	if after := state(); after != before {
		t.Fatalf("checkout changed\nbefore %s\nafter %s", before, after)
	}
	if content, err := os.ReadFile(filepath.Join(p.Clone, "code")); err != nil || string(content) != "dirty" {
		t.Fatalf("working file %q: %v", content, err)
	}
	registry.release(snapshotScope())
	registry.release(snapshotScope())
	if _, err := owner.Resolve(context.Background(), p); err == nil {
		t.Fatal("released handle resolved")
	}
	if _, err := registry.lookup(snapshotScope()); err == nil {
		t.Fatal("released turn found")
	}
	if _, err := registry.acquire(snapshotScope()); err == nil {
		t.Fatal("released turn recreated")
	}
}

func TestDesignSnapshotsRequireSuccessfulFetch(t *testing.T) {
	t.Parallel()
	for _, cached := range []bool{false, true} {
		f := newSnapshotFixture(t)
		if !cached {
			empty := filepath.Join(f.home, "empty")
			gitIn(t, f.home, f.home, "init", "-b", "main", empty)
			gitIn(t, f.home, empty, "remote", "add", "upstream", f.upstream)
			f.project.Clone = empty
		}
		if cached {
			if _, err := (&workspace.Git{Clone: f.project.Clone}).Fetch(context.Background(), "upstream", "main"); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(f.upstream, f.upstream+".offline"); err != nil {
			t.Fatal(err)
		}
		registry := designSnapshotRegistry{directory: t.TempDir()}
		owner, err := registry.acquire(snapshotScope())
		if err != nil {
			t.Fatal(err)
		}
		for _, upstream := range []string{f.project.Upstream, "missing/repository"} {
			p := f.project
			p.Upstream = upstream
			got, err := owner.Resolve(context.Background(), p)
			if got != (intake.DesignSnapshot{}) || err == nil {
				t.Fatalf("cached=%v: %+v %v", cached, got, err)
			}
			for _, detail := range []string{string(p.ID), p.Upstream, p.BaseBranch} {
				if !strings.Contains(err.Error(), detail) {
					t.Fatalf("missing %q: %v", detail, err)
				}
			}
		}
		registry.release(snapshotScope())
	}
}

func TestDesignSnapshotsConcurrentResolve(t *testing.T) {
	f := newSnapshotFixture(t)
	want := f.advance(t, "upstream")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	counter := t.TempDir()
	callsPath := filepath.Join(counter, "calls")
	script := "#!/bin/sh\ncase \" $* \" in\n*' fetch '*) echo fetch >> '" + callsPath + "';;\nesac\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(counter, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", counter+string(os.PathListSeparator)+os.Getenv("PATH"))
	registry := designSnapshotRegistry{directory: t.TempDir()}
	owner, err := registry.acquire(snapshotScope())
	if err != nil {
		t.Fatal(err)
	}
	defer registry.release(snapshotScope())
	start := make(chan struct{})
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			<-start
			acquired, err := registry.acquire(snapshotScope())
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			got, err := acquired.Resolve(context.Background(), f.project)
			if err != nil || got.Commit != want {
				t.Errorf("resolve %+v: %v", got, err)
			}
		})
	}
	close(start)
	group.Wait()
	calls, err := os.ReadFile(callsPath)
	if err != nil || string(calls) != "fetch\n" {
		t.Fatalf("fetch calls %q: %v", calls, err)
	}
	if err := os.Rename(f.upstream, f.upstream+".offline"); err != nil {
		t.Fatal(err)
	}
	if got, err := owner.Resolve(context.Background(), f.project); err != nil || got.Commit != want {
		t.Fatalf("repeat %+v: %v", got, err)
	}
}

func TestDesignSnapshotsSeparateCompleteTurnScopes(t *testing.T) {
	t.Parallel()
	f := newSnapshotFixture(t)
	registry := designSnapshotRegistry{directory: t.TempDir()}
	scope := snapshotScope()
	owner, err := registry.acquire(scope)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.release(scope)
	first, err := owner.Resolve(context.Background(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	next := f.advance(t, "next")
	for _, change := range []func(*coreadapter.Scope){
		func(s *coreadapter.Scope) { s.Project = "other" },
		func(s *coreadapter.Scope) { s.Workstream = "other" },
		func(s *coreadapter.Scope) { s.Unit = "other" },
		func(s *coreadapter.Scope) { s.Thread = "other" },
		func(s *coreadapter.Scope) { s.Turn = "other" },
		func(s *coreadapter.Scope) { s.Role = "manager" },
	} {
		independent := scope
		change(&independent)
		other, err := registry.acquire(independent)
		if err != nil {
			t.Fatal(err)
		}
		got, err := other.Resolve(context.Background(), f.project)
		if err != nil || got.Commit != next {
			t.Fatalf("scope %+v snapshot %+v: %v", independent, got, err)
		}
		registry.release(independent)
	}
	got, err := owner.Resolve(context.Background(), f.project)
	if err != nil || got != first {
		t.Fatalf("original scope %+v: %v", got, err)
	}
}
