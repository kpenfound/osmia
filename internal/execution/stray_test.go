package execution

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/agenttest/enforcertest"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/filetransport"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/workspace"
)

const strayPath = "cache/Test:a/b\\c"

func put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700))
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600))
	}
}

func heldFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	held := map[string]string{}
	must(t, filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && isolation.VCSMetadata(entry.Name()) {
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() || isolation.VCSMetadata(entry.Name()) {
			return nil
		}
		data, err := os.ReadFile(name)
		rel, _ := filepath.Rel(dir, name)
		held[rel] = string(data)
		return err
	}))
	return held
}

func checkHeld(t *testing.T, what, dir string, want map[string]string) {
	t.Helper()
	got := heldFiles(t, dir)
	for name, content := range want {
		if content == "" {
			if _, held := got[name]; held {
				t.Errorf("%s holds %s", what, name)
			}
		} else if got[name] != content {
			t.Errorf("%s holds %s as %q, want %q", what, name, got[name], content)
		}
	}
}

func newStrayFixture(t *testing.T, backend string) unitsFixture {
	t.Helper()
	if backend == config.WorkspacesJujutsu {
		intakefixture.RequireJJ(t)
	}
	f := newUnitsFixtureOn(t, backend)
	clone := f.cfg.Project.Clone
	put(t, clone, map[string]string{".gitignore": "cache/\n*.log\n", "kept.log": "tracked\n", "gone.log": "tracked\n", "cache/tracked": "tracked\n"})
	demoGit(t, f.home, "-C", clone, "add", "--force", ".gitignore", "kept.log", "gone.log", "cache/tracked")
	demoGit(t, f.home, "-C", clone, "-c", "user.name=Owner", "-c", "user.email=owner@example.invalid", "commit", "--quiet", "-m", "tracked and ignored")
	demoGit(t, f.home, "-C", clone, "branch", "--force", featureBranch(stream))
	return f
}

func eachBackend(t *testing.T, run func(*testing.T, string)) {
	for _, backend := range []string{config.WorkspacesGit, config.WorkspacesJujutsu} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			run(t, backend)
		})
	}
}

type archiveClient struct {
	t       *testing.T
	clone   string
	session func(view string)
}

func (archiveClient) ID() string   { return "node-1" }
func (archiveClient) Remote() bool { return true }
func (archiveClient) Files(context.Context, isolation.ClientTurn) (isolation.Files, error) {
	return isolation.Files{}, nil
}

func (c archiveClient) transfer(from string) string {
	var archive bytes.Buffer
	must(c.t, filetransport.Pack(&archive, from))
	to := c.t.TempDir()
	must(c.t, filetransport.Unpack(&archive, to))
	return to
}

func (c archiveClient) Run(ctx context.Context, turn isolation.ClientTurn) (isolation.ClientRun, error) {
	var view string
	if turn.Start != nil {
		stage := c.t.TempDir()
		must(c.t, (&workspace.Git{Clone: c.clone}).Export(ctx, turn.Start.Commit, stage))
		built, err := (isolation.Views{Directory: c.t.TempDir()}).Create(ctx, coreadapter.Workspace{Directory: stage, Access: coreadapter.ReadWrite}, turn.Start.Paths)
		if err != nil {
			return isolation.ClientRun{}, err
		}
		view = built.Workspace().Directory
	} else {
		view = c.transfer(turn.View.Workspace().Directory)
	}
	c.session(view)
	returned, err := isolation.AdoptView(c.transfer(view), coreadapter.ReadWrite)
	return isolation.ClientRun{Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: agent.AgentClaude, ID: "s"}, FinalResponse: "built"}, View: returned}, err
}

func (f unitsFixture) runSession(t *testing.T, unit, turn string, remote bool, session func(view string)) error {
	t.Helper()
	ran := false
	once := func(view string) { ran = true; session(view) }
	turns := f.masonTurns(f.units(), coreadapter.ExecutionSettings{Mode: agent.SandboxNone}, func(_ context.Context, turn *enforcertest.Turn) (*agent.Result, error) {
		once(turn.Request.Workspace.Directory())
		return &agent.Result{ResultText: "built"}, nil
	})
	if remote {
		turns.Clients = func(context.Context, coreadapter.Scope, coreadapter.Profile) (isolation.Client, error) {
			return archiveClient{t, f.cfg.Project.Clone, once}, nil
		}
	}
	must(t, os.MkdirAll(turns.Views.Directory, 0700))
	result, err := turns.Run(t.Context(), f.masonInput(unit, turn))
	if err == nil && (!ran || result.FinalResponse != "built") {
		t.Fatalf("the turn ran %t: %+v", ran, result)
	}
	return err
}

func TestMasonTurnLeavesIgnoredUntrackedFilesOutOfItsViewAndItsWorkspace(t *testing.T) {
	t.Parallel()
	for name, remote := range map[string]bool{"local": false, "remote": true} {
		for _, unit := range []string{"u1", climb.AttemptUnit(1)} {
			t.Run(name+"/"+unit, func(t *testing.T) {
				eachBackend(t, func(t *testing.T, backend string) {
					ctx := t.Context()
					f := newStrayFixture(t, backend)
					w, base, err := f.units().open(ctx, stream, unit)
					must(t, err)
					put(t, w.Path, map[string]string{strayPath: "build output\n", "docs/out.log": "build output\n", "stray.log": "build output\n", "only:ignored/out.log": "build output\n", "notes": "untracked\n"})
					must(t, f.runSession(t, unit, "turn-1", remote, func(view string) {
						checkHeld(t, "the view", view, map[string]string{strayPath: "", "docs/out.log": "", "stray.log": "", "only:ignored/out.log": "", "notes": "untracked\n",
							"kept.log": "tracked\n", "gone.log": "tracked\n", "cache/tracked": "tracked\n", "docs/guide": "guide\n"})
						put(t, view, map[string]string{strayPath: "built again\n", "cache/Test:z": "built\n", "kept.log": "changed\n", "src/new.go": "package src\n"})
						must(t, os.Remove(filepath.Join(view, "gone.log")))
					}))
					want := map[string]string{strayPath: "", "docs/out.log": "", "stray.log": "", "only:ignored/out.log": "", "notes": "untracked\n",
						"kept.log": "changed\n", "gone.log": "", "cache/tracked": "tracked\n", "cache/Test:z": "", "src/new.go": "package src\n"}
					checkHeld(t, "the workspace", w.Path, want)
					for _, name := range []string{"cache/Test:a", "only:ignored"} {
						if _, err := os.Lstat(filepath.Join(w.Path, name)); !errors.Is(err, fs.ErrNotExist) {
							t.Fatalf("%s in the workspace after the turn: %v", name, err)
						}
					}
					_, _, candidate, err := f.units().Snapshot(ctx, stream, unit)
					must(t, err)
					changes := strings.Fields(demoGit(t, f.home, "-C", f.cfg.Project.Clone, "diff-tree", "-r", "--name-only", "--no-renames", base, candidate))
					if want := []string{"gone.log", "kept.log", "notes", "src/new.go"}; !slices.Equal(changes, want) {
						t.Fatalf("the candidate changes %v, want %v", changes, want)
					}
					must(t, f.runSession(t, unit, "turn-2", remote, func(view string) { checkHeld(t, "the following view", view, want) }))

					export := filepath.Join(t.TempDir(), "export")
					must(t, providerOf(t, f.units().streamWorkspaces, stream).Export(ctx, candidate, export))
					paths, err := ViewPaths(export)
					must(t, err)
					review, err := (isolation.Views{Directory: t.TempDir()}).Create(ctx, coreadapter.Workspace{Directory: export, Access: coreadapter.ReadOnly}, paths)
					must(t, err)
					checkHeld(t, "the reviewer's view", review.Workspace().Directory, map[string]string{"kept.log": "changed\n", "cache/tracked": "tracked\n", "src/new.go": "package src\n"})
				})
			})
		}
	}
}

func TestCaptureAppliesTheIgnoreRulesOfTheFinishedView(t *testing.T) {
	t.Parallel()
	eachBackend(t, func(t *testing.T, backend string) {
		f := newStrayFixture(t, backend)
		w, base, err := f.units().open(t.Context(), stream, "u1")
		must(t, err)
		put(t, w.Path, map[string]string{strayPath: "build output\n", "cache/more": "build output\n"})
		must(t, f.runSession(t, "u1", "turn-1", false, func(view string) {
			put(t, view, map[string]string{".gitignore": "fresh\ndocs/\n", "fresh": "newly ignored\n", "docs/added": "newly ignored\n", "docs/guide": "changed\n", "cache/held": "in the finished view\n"})
		}))
		checkHeld(t, "the workspace", w.Path, map[string]string{strayPath: "", "cache/more": "", "cache/held": "in the finished view\n", "cache/tracked": "tracked\n", "fresh": "", "docs/added": "", "docs/guide": "changed\n"})
		_, _, candidate, err := f.units().Snapshot(t.Context(), stream, "u1")
		must(t, err)
		changes := strings.Fields(demoGit(t, f.home, "-C", f.cfg.Project.Clone, "diff-tree", "-r", "--name-only", "--no-renames", base, candidate))
		if want := []string{".gitignore", "cache/held", "docs/guide"}; !slices.Equal(changes, want) {
			t.Fatalf("the candidate changes %v, want %v", changes, want)
		}
	})
}

func TestGitCaptureDropsAnUntrackedFileTheTurnIgnores(t *testing.T) {
	t.Parallel()
	f := newStrayFixture(t, config.WorkspacesGit)
	w, _, err := f.units().open(t.Context(), stream, "u1")
	must(t, err)
	put(t, w.Path, map[string]string{"draft": "untracked\n"})
	must(t, f.runSession(t, "u1", "turn-1", false, func(view string) {
		checkHeld(t, "the view", view, map[string]string{"draft": "untracked\n"})
		put(t, view, map[string]string{".gitignore": "draft\n"})
	}))
	checkHeld(t, "the workspace", w.Path, map[string]string{"draft": "", ".gitignore": "draft\n"})
}

func TestUnignoredInvalidNameFailsTheViewWithItsPath(t *testing.T) {
	t.Parallel()
	eachBackend(t, func(t *testing.T, backend string) {
		f := newStrayFixture(t, backend)
		w, _, err := f.units().open(t.Context(), stream, "u1")
		must(t, err)
		const invalid = "docs/new\\file"
		put(t, w.Path, map[string]string{invalid: "unignored\n", strayPath: "build output\n"})
		if err := f.runSession(t, "u1", "turn-1", false, func(string) { t.Error("the turn ran") }); err == nil || !strings.Contains(err.Error(), invalid) {
			t.Fatalf("a view of an unignored file with an invalid name: %v", err)
		}
		checkHeld(t, "the workspace", w.Path, map[string]string{invalid: "unignored\n", strayPath: "build output\n"})
	})
}

func TestUnknownIgnoreStatusFailsTheViewAndTheCaptureAndKeepsTheFiles(t *testing.T) {
	t.Parallel()
	f := newStrayFixture(t, config.WorkspacesGit)
	w, _, err := f.units().open(t.Context(), stream, "u1")
	must(t, err)
	put(t, w.Path, map[string]string{strayPath: "build output\n", "notes": "untracked\n"})
	before := heldFiles(t, w.Path)
	index := strings.TrimSpace(demoGit(t, f.home, "-C", w.Path, "rev-parse", "--path-format=absolute", "--git-path", "index"))
	check := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "determine which files of "+w.Path+" are ignored and untracked: ") {
			t.Fatalf("%s: %v", what, err)
		}
		if after := heldFiles(t, w.Path); len(after) != len(before) {
			t.Fatalf("the workspace after %s holds %v, want %v", what, after, before)
		}
		checkHeld(t, "the workspace after "+what, w.Path, before)
	}
	check("the capture", f.runSession(t, "u1", "turn-1", false, func(view string) {
		put(t, view, map[string]string{"README": "changed\n", "added": "added\n"})
		must(t, os.RemoveAll(filepath.Join(view, "docs")))
		must(t, os.WriteFile(index, []byte("no index"), 0600))
	}))
	check("the view creation", f.runSession(t, "u1", "turn-2", false, func(string) { t.Error("the turn ran") }))
}
