package workspace_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repository(t *testing.T, base, name string) state.ProjectSelection {
	t.Helper()
	dir := filepath.Join(base, name)
	must(t, os.MkdirAll(dir, 0700))
	git(t, dir, "init", "-b", "main")
	must(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte(name), 0600))
	git(t, dir, "add", ".")
	git(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "initial")
	return state.ProjectSelection{Project: config.ProjectID(name), Repository: dir, SettingsRevision: 1}
}

func manager(t *testing.T, base, toolPath string) *workspace.Manager {
	t.Helper()
	personal := filepath.Join(base, "personal")
	must(t, os.MkdirAll(personal, 0700))
	env, err := home.Prepare(home.Options{Home: filepath.Join(base, "home"), PersonalHome: personal, Launcher: "/bin/true", Environ: []string{"PATH=" + toolPath}})
	must(t, err)
	m, err := workspace.Open(filepath.Join(base, "records"), filepath.Join(base, "directories"), env)
	must(t, err)
	return m
}

func TestIndependentClonesKeepStartingCommitsAndOneLead(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	m := manager(t, base, "/usr/bin:/bin")
	projects := []state.ProjectSelection{repository(t, base, "web $literal"), repository(t, base, "api")}
	ctx := context.Background()
	r, err := m.Prepare(ctx, "private-order-marker", projects)
	must(t, err)
	for i, c := range r.Clones {
		if c.StartingCommit != git(t, projects[i].Repository, "rev-parse", "HEAD") || !c.Ready {
			t.Fatalf("starting commit missing: %+v", c)
		}
		if git(t, c.Directory, "branch", "--show-current") != c.Branch {
			t.Fatal("neutral branch missing")
		}
	}
	if strings.Contains(r.Directory, "private-order-marker") || strings.Contains(r.Lead, "private-order-marker") {
		t.Fatal("order identity leaked into chef context")
	}
	other, err := m.Prepare(ctx, "another-order", projects)
	must(t, err)
	if other.Directory == r.Directory || other.Lead == r.Lead {
		t.Fatal("orders share local identity")
	}
	must(t, os.WriteFile(filepath.Join(r.Clones[0].Directory, "README.md"), []byte("unpublished edits"), 0600))
	reopened := manager(t, base, "/usr/bin:/bin")
	var results [4]workspace.Record
	var failures [4]error
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i], failures[i] = reopened.Prepare(ctx, "private-order-marker", projects) })
	}
	wg.Wait()
	for i := range results {
		must(t, failures[i])
		if !reflect.DeepEqual(results[i], r) {
			t.Fatal("repeat preparation changed clones, commits or lead")
		}
	}
	if git(t, r.Clones[0].Directory, "status", "--porcelain") == "" {
		t.Fatal("repeat preparation reset unpublished edits")
	}
	b, err := os.ReadFile(filepath.Join(other.Clones[0].Directory, "README.md"))
	must(t, err)
	if string(b) == "unpublished edits" {
		t.Fatal("clones share working files")
	}
	for _, p := range projects {
		must(t, os.RemoveAll(p.Repository))
	}
	for _, w := range []workspace.Record{r, other} {
		for _, c := range w.Clones {
			if _, err := os.Stat(filepath.Join(c.Directory, ".git", "objects", "info", "alternates")); !os.IsNotExist(err) {
				t.Fatal("clone depends on alternate objects")
			}
			git(t, c.Directory, "cat-file", "-e", c.StartingCommit)
		}
	}
}

func TestInterruptedCloneResumesInPlaceAndUnsafeStateHolds(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	project := repository(t, base, "app")
	bin := filepath.Join(base, "bin")
	must(t, os.MkdirAll(bin, 0700))
	flag := filepath.Join(bin, "fail-after-clone")
	must(t, os.WriteFile(flag, nil, 0600))
	script := "#!/bin/sh\n/usr/bin/git \"$@\"\nresult=$?\nif [ \"$1\" = clone ] && [ -f \"" + flag + "\" ]; then exit 9; fi\nexit \"$result\"\n"
	must(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700))
	m := manager(t, base, bin+":/usr/bin:/bin")
	first, err := m.Prepare(context.Background(), "order", []state.ProjectSelection{project})
	if err == nil || first.Ready {
		t.Fatal("failed clone was called ready")
	}
	must(t, os.Remove(flag))
	second, err := m.Prepare(context.Background(), "order", []state.ProjectSelection{project})
	must(t, err)
	if second.Directory != first.Directory || second.Lead != first.Lead || !second.Ready {
		t.Fatal("interrupted clone got a new directory or lead")
	}
	entries, err := os.ReadDir(filepath.Dir(second.Directory))
	must(t, err)
	if len(entries) != 1 {
		t.Fatal("preparation created duplicate directories")
	}
	clone := second.Clones[0].Directory
	moved := clone + ".saved"
	must(t, os.Rename(clone, moved))
	must(t, os.Symlink(project.Repository, clone))
	if _, err := m.Prepare(context.Background(), "order", []state.ProjectSelection{project}); err == nil {
		t.Fatal("redirected clone was reused")
	}
	must(t, os.Remove(clone))
	must(t, os.Rename(moved, clone))
	project.SettingsRevision++
	if _, err := m.Prepare(context.Background(), "order", []state.ProjectSelection{project}); err == nil {
		t.Fatal("pinned selection was rewritten")
	}
}
