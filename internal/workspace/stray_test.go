package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/vcs"
)

func strayFixture(t *testing.T, backend string) (fixture, Provider, Worktree) {
	t.Helper()
	var f fixture
	var provider Provider
	f = newFixture(t)
	provider = f.provider
	writeFiles(t, f.scratch, map[string]string{
		".gitignore":           "build/\n*.log\n!important.log\n",
		"kept.log":             "tracked\n",
		"build/tracked":        "tracked\n",
		"build/deep/tracked":   "tracked\n",
		"src/code":             "code\n",
		"generated/.gitignore": "*\n",
	})
	git(t, "-C", f.scratch, "add", "--force", ".")
	git(t, "-C", f.scratch, "commit", "--quiet", "-m", "tracked and ignored")
	git(t, "-C", f.scratch, "push", "--quiet", "origin", "main")
	git(t, "-C", f.clone, "fetch", "--quiet", "upstream")
	git(t, "-C", f.clone, "branch", "osmia/w1", "upstream/main")
	excludes := filepath.Join(t.TempDir(), "excludes")
	if err := os.WriteFile(excludes, []byte("mine\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.clone, "config", "core.excludesFile", excludes)
	if err := os.WriteFile(filepath.Join(f.clone, ".git", "info", "exclude"), []byte("private\n"), 0600); err != nil {
		t.Fatal(err)
	}
	acquired, err := provider.Acquire(context.Background(), vcs.Request{Name: "w1/u1", Ref: "osmia/w1", Branch: "osmia-unit/w1/u1"})
	if err != nil {
		t.Fatal(err)
	}
	return f, provider, acquired.(Worktree)
}

func checkStray(t *testing.T, provider Provider, w Worktree, dir string, want ...string) {
	t.Helper()
	got, err := provider.Stray(context.Background(), w, dir)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the stray paths of %s are %q, want %q", dir, got, want)
	}
}

func TestStrayIsWhatASnapshotLeavesOut(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"git"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			f, provider, w := strayFixture(t, backend)
			checkStray(t, provider, w, w.Path)
			writeFiles(t, w.Path, map[string]string{
				"kept.log":                  "tracked, changed\n",
				"build/tracked":             "",
				"build/out":                 "ignored\n",
				"build/deep/out":            "ignored\n",
				"build/nested/Test:a/b\\c":  "ignored\n",
				"important.log":             "unignored by a later rule\n",
				"new":                       "untracked\n",
				"mine":                      "the owner's excludes do not apply\n",
				"private":                   "the clone's exclude file applies\n",
				"src/out.log":               "ignored\n",
				"generated/data":            "ignored\n",
				":(top)*.log":               "ignored\n",
				"only:ignored/deep/out.log": "ignored\n",
				"cache/.gitignore":          "*\n",
				"cache/data":                "ignored\n",
				"bad\xff/out.log":           "ignored\n",
			})
			if err := os.Symlink("README", filepath.Join(w.Path, "linked.log")); err != nil {
				t.Fatal(err)
			}
			stray := []string{"build/out", "build/deep/out", "build/nested", "private", "src/out.log", "generated/data", ":(top)*.log",
				"only:ignored", "only:ignored/deep", "only:ignored/deep/out.log", "cache", "cache/.gitignore", "cache/data", "bad\xff", "bad\xff/out.log", "linked.log"}
			checkStray(t, provider, w, w.Path, stray...)
			candidate, err := provider.Snapshot(context.Background(), w, "osmia/w1")
			if err != nil {
				t.Fatal(err)
			}
			files := strings.Split(git(t, "-C", f.clone, "ls-tree", "-r", "-z", "--name-only", candidate), "\x00")
			files = slices.DeleteFunc(files, func(name string) bool { return name == "" })
			if want := []string{".gitignore", "README", "build/deep/tracked", "generated/.gitignore", "important.log", "kept.log", "mine", "new", "src/code"}; !slices.Equal(files, want) {
				t.Fatalf("the snapshot holds %q, want %q", files, want)
			}
			checkStray(t, provider, w, w.Path, stray...)
		})
	}
}

func TestStrayAppliesTheRulesOfTheDirectoryToTheTrackedFilesOfTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"git"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			_, provider, w := strayFixture(t, backend)
			writeFiles(t, w.Path, map[string]string{"build/out": "stray in the workspace alone\n"})
			view := t.TempDir()
			writeFiles(t, view, map[string]string{
				".gitignore":              "src/\nnew\n",
				"kept.log":                "tracked\n",
				"build/out":               "no longer ignored\n",
				"src/code":                "tracked\n",
				"src/added":               "newly ignored\n",
				"new":                     "newly ignored\n",
				".git/HEAD":               "ref: refs/heads/main\n",
				".git/info/exclude":       "kept\n",
				"kept":                    "the view's own repository does not decide\n",
				"nested/.git/HEAD":        "ref: refs/heads/main\n",
				"nested/.git/new":         "metadata\n",
				"nested/new":              "ignored inside a nested repository\n",
				"nested/code":             "code\n",
				"submodule/.gitignore":    "ignored\n",
				"submodule/ignored/Test:": "ignored\n",
				"submodule/code":          "code\n",
			})
			checkStray(t, provider, w, view, "src/added", "new", "nested/new", "submodule/ignored")
		})
	}
}

func TestStrayKeepsConflictedFilesOfAReplay(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"git"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			_, provider, w := strayFixture(t, backend)
			writeFiles(t, w.Path, map[string]string{"kept.log": "by the unit\n"})
			if _, err := provider.Snapshot(ctx, w, "osmia/w1"); err != nil {
				t.Fatal(err)
			}
			acquired, err := provider.Acquire(ctx, vcs.Request{Name: "feature", Branch: "osmia/w1"})
			if err != nil {
				t.Fatal(err)
			}
			feature := acquired.(Worktree)
			writeFiles(t, feature.Path, map[string]string{"kept.log": "by the feature\n"})
			onto, err := provider.Snapshot(ctx, feature, "upstream/main")
			if err != nil {
				t.Fatal(err)
			}
			_, conflicts, err := provider.ReplayIn(ctx, w, onto, time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC))
			if err != nil || !slices.Equal(conflicts, []string{"kept.log"}) {
				t.Fatalf("the replay conflicts in %v: %v", conflicts, err)
			}
			writeFiles(t, w.Path, map[string]string{"other.log": "ignored\n"})
			checkStray(t, provider, w, w.Path, "other.log")
		})
	}
}

func TestStrayFailsWhenTheTrackedFilesCannotBeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, provider, w := strayFixture(t, "git")
	index := git(t, "-C", w.Path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err := os.WriteFile(index, []byte("no index"), 0600); err != nil {
		t.Fatal(err)
	}
	if stray, err := provider.Stray(ctx, w, w.Path); err == nil || !strings.Contains(err.Error(), "ignored and untracked") || stray != nil {
		t.Fatalf("stray paths with a broken index: %q %v", stray, err)
	}
	if err := os.Remove(filepath.Join(w.Path, ".git")); err != nil {
		t.Fatal(err)
	}
	git(t, "init", "--quiet", filepath.Dir(w.Path))
	if stray, err := provider.Stray(ctx, w, w.Path); err == nil || stray != nil {
		t.Fatalf("stray paths of a directory that is no worktree: %q %v", stray, err)
	}
	if _, err := provider.Stray(ctx, Worktree{}, w.Path); err == nil {
		t.Fatal("stray paths without a workspace")
	}
}
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if content == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
