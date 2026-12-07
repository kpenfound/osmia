package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func TestRemovalInspectsEveryCloneAndBindsPermissionToContents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	m := manager(t, base, "/usr/bin:/bin")
	projects := []state.ProjectSelection{repository(t, base, "web"), repository(t, base, "api")}
	r, err := m.Prepare(ctx, "order", projects)
	must(t, err)
	other, err := m.Prepare(ctx, "other", projects)
	must(t, err)
	clean, err := m.InspectRemoval(ctx, r)
	must(t, err)
	if clean.Unpublished || len(clean.Clones) != 2 {
		t.Fatalf("clean multi-clone inspection: %+v", clean)
	}
	must(t, os.WriteFile(filepath.Join(r.Clones[1].Directory, "untracked"), []byte("work"), 0600))
	dirty, err := m.InspectRemoval(ctx, r)
	must(t, err)
	if !dirty.Unpublished || !dirty.Clones[1].Dirty {
		t.Fatal("second clone's edits were missed")
	}
	if err := m.Remove(ctx, r, dirty, false); err == nil {
		t.Fatal("dirty dismissal bypassed permission")
	}
	must(t, os.WriteFile(filepath.Join(r.Clones[1].Directory, "untracked"), []byte("new work"), 0600))
	if err := m.Remove(ctx, r, dirty, true); err == nil {
		t.Fatal("old permission discarded changed contents")
	}
	git(t, r.Clones[1].Directory, "add", ".")
	git(t, r.Clones[1].Directory, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "unpublished")
	unpushed, err := m.InspectRemoval(ctx, r)
	must(t, err)
	if !unpushed.Unpublished || !unpushed.Clones[1].Unpushed || unpushed.Clones[1].Dirty {
		t.Fatalf("unpushed commit not protected: %+v", unpushed)
	}
	must(t, m.Remove(ctx, r, unpushed, true))
	if _, err := os.Stat(r.Directory); !os.IsNotExist(err) {
		t.Fatal("order directory retained after authorized removal")
	}
	for _, path := range []string{other.Directory, filepath.Join(base, "home"), projects[0].Repository, projects[1].Repository} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unrelated work removed: %s: %v", path, err)
		}
	}
}

func TestUnavailableRepositoryAndRedirectedCloneAlwaysDeferRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	m := manager(t, base, "/usr/bin:/bin")
	projects := []state.ProjectSelection{repository(t, base, "web"), repository(t, base, "api")}
	r, err := m.Prepare(ctx, "order", projects)
	must(t, err)
	must(t, os.Rename(projects[1].Repository, projects[1].Repository+".offline"))
	if _, err := m.InspectRemoval(ctx, r); err == nil {
		t.Fatal("unavailable remote treated as published")
	}
	must(t, os.Rename(projects[1].Repository+".offline", projects[1].Repository))
	moved := r.Clones[1].Directory + ".moved"
	must(t, os.Rename(r.Clones[1].Directory, moved))
	must(t, os.Symlink(moved, r.Clones[1].Directory))
	if _, err := m.InspectRemoval(ctx, r); err == nil {
		t.Fatal("redirected clone inspected as owned")
	}
	if _, err := os.Stat(moved); err != nil {
		t.Fatal("uncertain clone was removed")
	}
}

func TestIndexFlagsDeferRemovalAndPreserveTrackedEdits(t *testing.T) {
	t.Parallel()
	for _, flags := range [][]string{{"--assume-unchanged"}, {"--skip-worktree"}, {"--assume-unchanged", "--skip-worktree"}} {
		t.Run(strings.Join(flags, "+"), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			base := t.TempDir()
			m := manager(t, base, "/usr/bin:/bin")
			r, err := m.Prepare(ctx, "order", []state.ProjectSelection{repository(t, base, "web"), repository(t, base, "api")})
			must(t, err)
			clone := r.Clones[1].Directory
			for _, flag := range flags {
				git(t, clone, "update-index", flag, "--", "README.md")
			}
			path := filepath.Join(clone, "README.md")
			must(t, os.WriteFile(path, []byte("unpublished tracked edits"), 0600))
			if status := git(t, clone, "status", "--porcelain"); status != "" {
				t.Fatalf("fixture edits must be hidden from status: %q", status)
			}
			index := git(t, clone, "ls-files", "-v", "-z")
			inspection, err := m.InspectRemoval(ctx, r)
			if err == nil || !strings.Contains(err.Error(), "index flags") {
				t.Errorf("inspection must explain the index flag deferral: inspection=%+v err=%v", inspection, err)
			}
			if err := m.Remove(ctx, r, inspection, false); err == nil {
				t.Error("cleanup deleted tracked edits without owner permission")
			}
			b, err := os.ReadFile(path)
			must(t, err)
			if string(b) != "unpublished tracked edits" {
				t.Fatal("inspection or cleanup altered tracked edits")
			}
			if got := git(t, clone, "ls-files", "-v", "-z"); got != index {
				t.Fatalf("inspection altered owner index flags: got %q want %q", got, index)
			}
			if err := m.Remove(ctx, r, inspection, true); err == nil {
				t.Fatal("discard permission bypassed unavailable inspection")
			}
			for _, flag := range flags {
				git(t, clone, "update-index", "--no-"+strings.TrimPrefix(flag, "--"), "--", "README.md")
			}
			inspectable, err := m.InspectRemoval(ctx, r)
			must(t, err)
			if !inspectable.Unpublished || !inspectable.Clones[1].Dirty {
				t.Fatalf("tracked edits need permission after inspection repair: %+v", inspectable)
			}
			if err := m.Remove(ctx, r, inspectable, false); err == nil {
				t.Fatal("inspection repair authorized discarding tracked edits")
			}
			must(t, m.Remove(ctx, r, inspectable, true))
			if _, err := os.Stat(r.Directory); !os.IsNotExist(err) {
				t.Fatal("workspace retained after inspectable edits were authorized for removal")
			}
		})
	}
}
