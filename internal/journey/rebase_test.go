package journey

import (
	"errors"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func TestRebaseRetryHandsTheStoppedPickToTheIntegrator(t *testing.T) {
	t.Run("before recording paths", func(t *testing.T) { retryStoppedPick(t, false, false) })
	t.Run("after recording paths", func(t *testing.T) { retryStoppedPick(t, false, true) })
}

func TestUpgradeHandsTheStoppedPickToTheIntegrator(t *testing.T) {
	t.Run("before recording paths", func(t *testing.T) { retryStoppedPick(t, true, false) })
	t.Run("after recording paths", func(t *testing.T) { retryStoppedPick(t, true, true) })
}

func (f *checkoutFactory) interruptPick(upgrade, recorded bool, onto string) {
	t := f.t
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	match := "--diff-filter=U"
	if recorded {
		match = "symbolic-ref HEAD refs/heads/" + oldBranch
	}
	stop := filepath.Join(bin, "stop")
	wait := "exec sleep 90"
	if upgrade {
		wait = "exit 1"
	}
	script := `#!/bin/sh
case "$*" in
  *"` + match + `"*)
    "` + real + `" "$@" || exit $?
    touch "` + stop + `"
    ` + wait + `;;
esac
exec "` + real + `" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+":"+path)
	defer t.Setenv("PATH", path)
	if upgrade {
		g := workspace.Git{Repository: f.checkout, Directory: filepath.Dir(f.work)}
		if _, _, err := g.ReplayIn(t.Context(), workspace.Worktree{Path: f.work, Branch: oldBranch}, onto, f.now()); err == nil {
			t.Fatal("replay was not interrupted")
		}
	} else {
		f.start(journeyConfig(nil))
		f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
		f.eventually("rebase stopped at conflict", func(b server.Board) bool {
			_, err := os.Stat(stop)
			return err == nil && state(b, "b_pick") == "rebasing"
		})
		f.stop()
	}
}

func stoppedPick(t *testing.T, upgrade, recorded bool) (*checkoutFactory, string, string) {
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "README"), "feature\n")
	git(t, "-C", f.work, "commit", "-qam", "feature")
	from := git(t, "-C", f.work, "rev-parse", "HEAD")
	f.upstreamCommit("README", "upstream\n")
	git(t, "-C", f.checkout, "fetch", "-q", "origin")
	onto := git(t, "-C", f.checkout, "rev-parse", "origin/main")
	f.seed("assembled", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		if _, err := tx.Create(store.Subject{ID: "b_pick", Name: "rebase", Kind: "rebase", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "rebasing"}, flow.RebaseData{}); err != nil {
			return err
		}
		op, err := tx.StartOperation(store.Operation{ID: "o_pick", Subject: "b_pick", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "rebase"})
		if err != nil || !upgrade {
			return err
		}
		op.State, op.Attempts = store.OperationRunning, 1
		return tx.SaveOperation(op, store.OperationPending)
	})
	if !upgrade {
		f.start(journeyConfig(nil))
		f.removeCheckout()
	}
	f.interruptPick(upgrade, recorded, onto)
	return f, from, onto
}

func retryStoppedPick(t *testing.T, upgrade, recorded bool) {
	f, from, onto := stoppedPick(t, upgrade, recorded)
	index := git(t, "-C", f.work, "ls-files", "-u")
	file := filepath.Join(f.work, "README")
	markers, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(markers), "<<<<<<<") || index == "" {
		t.Fatalf("missing conflict: %q %s %v", markers, index, err)
	}
	core, err := os.ReadFile(git(t, "-C", f.work, "rev-parse", "--git-path", "core-replay.json"))
	if err != nil || strings.Contains(string(core), "README") != recorded {
		t.Fatalf("interrupted at the wrong pick: %s %v", core, err)
	}
	f.upstreamCommit("later", "new tip")
	if upgrade {
		f.start(journeyConfig(nil))
		f.removeCheckout()
	}
	resolve := make(chan struct{})
	f.agents.on("resolve-conflict", func(t *testing.T, r turns.Request) (string, error) {
		select {
		case <-t.Context().Done():
			return "", t.Context().Err()
		case <-resolve:
		}
		putFile(t, filepath.Join(r.View, "README"), "resolved\n")
		call(t, r, "done", map[string]string{"notes": "README: kept both changes."})
		return "Resolved", nil
	})
	f.agents.on("review-conflict", func(t *testing.T, r turns.Request) (string, error) {
		call(t, r, "verdict", map[string]string{"decision": "satisfactory", "summary": "Both changes stand."})
		return "Reviewed", nil
	})
	f.start(journeyConfig(nil))
	if upgrade {
		f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	}
	f.eventually("integrator resolving the stopped pick", func(b server.Board) bool {
		for _, op := range b.Operations {
			if op.Action == "rebase" && op.Error != "" {
				t.Fatalf("retry failed: %s", op.Error)
			}
		}
		if got := state(b, "b_pick"); got != "rebasing" && got != "conflicted" {
			t.Fatalf("retry went to %s, want conflicted", got)
		}
		return len(f.agents.turnsOf("resolve-conflict")) != 0
	})
	s, _ := subject(f.board(), "rebase", "")
	var data flow.RebaseData
	if err := s.Decode(&data); err != nil || s.State != "conflicted" || data.From != from || data.Onto != onto || !slices.Equal(data.Conflicts, []string{"README"}) {
		t.Errorf("retried rebase: %s %s %v", s.State, s.Data, err)
	}
	req := f.agents.turnsOf("resolve-conflict")[0]
	if req.Turn.Role != "integrator" || !strings.Contains(req.Prompt, "README") {
		t.Errorf("%s received %s", req.Turn.Role, req.Prompt)
	}
	checkStop := func() {
		t.Helper()
		if got := git(t, "-C", f.work, "ls-files", "-u"); got != index {
			t.Errorf("unmerged entries changed from %q to %q", index, got)
		}
		if got := git(t, "-C", f.work, "rev-parse", "HEAD", "CHERRY_PICK_HEAD", "upstream/main"); got != strings.Join([]string{onto, from, onto}, "\n") {
			t.Errorf("refs at stop: %s", got)
		}
		if got, err := os.ReadFile(file); err != nil || string(got) != string(markers) {
			t.Errorf("conflict changed: %q %v", got, err)
		}
	}
	checkStop()
	f.refuseMarkedPick()
	checkStop()
	if !recorded {
		git(t, "-C", f.work, "add", "README")
		f.refuseMarkedPick()
	}
	close(resolve)
	f.card("deliver")
	s, _ = subject(f.board(), "rebase", "")
	if err := s.Decode(&data); err != nil || s.State != "done" || data.Result == "" {
		t.Fatalf("finished rebase: %s %s %v", s.State, s.Data, err)
	}
	if parent := git(t, "-C", f.work, "rev-parse", data.Result+"^"); parent != onto {
		t.Fatalf("resolved on %s, want %s", parent, onto)
	}
	if got := git(t, "-C", f.work, "show", data.Result+":README"); got != "resolved" {
		t.Fatalf("resolution: %s", got)
	}
}

func TestUpgradeKeepsTheStoppedPathsBeforeTheRebaseCanRetry(t *testing.T) {
	f, _, _ := stoppedPick(t, true, false)
	f.start(journeyConfig(nil))
	f.removeCheckout()
	git(t, "-C", f.work, "add", "README")
	f.refuseMarkedPick()
}

func (f *checkoutFactory) refuseMarkedPick() {
	t := f.t
	t.Helper()
	g := f.gitHost.Project(f.root, f.project, "acme/widgets", "")
	w := workspace.Worktree{Path: f.work, Branch: oldBranch}
	if commit, paths, err := g.ContinueReplay(t.Context(), w, f.now()); !errors.Is(err, vcs.ErrUnresolved) || commit != "" || !slices.Equal(paths, []string{"README"}) {
		t.Fatalf("continued with markers: %s %v %v", commit, paths, err)
	}
}

func TestUpgradeHoldsInconsistentStoppedPicksForRepair(t *testing.T) {
	for _, problem := range []string{"missing pick", "wrong pick", "wrong HEAD", "wrong path", "unreadable index"} {
		t.Run(problem, func(t *testing.T) {
			f, from, _ := stoppedPick(t, true, problem == "wrong path")
			admin := git(t, "-C", f.work, "rev-parse", "--absolute-git-dir")
			want := "CHERRY_PICK_HEAD"
			switch problem {
			case "missing pick":
				if err := os.Remove(filepath.Join(admin, "CHERRY_PICK_HEAD")); err != nil {
					t.Fatal(err)
				}
			case "wrong pick":
				putFile(t, filepath.Join(admin, "CHERRY_PICK_HEAD"), f.base+"\n")
			case "wrong HEAD":
				git(t, "-C", f.work, "update-ref", "--no-deref", "HEAD", from)
			case "wrong path":
				path := filepath.Join(admin, "core-replay.json")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, path, strings.Replace(string(data), "README", "other", 1))
				want = "README"
			case "unreadable index":
				putFile(t, filepath.Join(admin, "index"), "bad index")
				want = "index"
			}
			before, work := snapshotCheckout(t, f.checkout), snapshotCheckout(t, f.work)
			f.unitRepairDecision(want)
			if !maps.Equal(before, snapshotCheckout(t, f.checkout)) || !maps.Equal(work, snapshotCheckout(t, f.work)) {
				t.Fatal("the held upgrade changed the checkout or worktree")
			}
		})
	}
}
