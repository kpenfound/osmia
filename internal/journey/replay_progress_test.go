package journey

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/vcs"
	gitvcs "github.com/kpenfound/agentcore/vcs/git"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func replayAt(t *testing.T, upgrade bool, stop string) (*checkoutFactory, vcs.Replay) {
	t.Helper()
	f := checkoutProject(t)
	run := func(args ...string) string { return git(t, append([]string{"-C", f.work}, args...)...) }
	first := "first"
	if stop == "resolution committed" || stop == "conflict" || stop == "paths saved" {
		first = "README"
	}
	if stop != "attached without picks" {
		putFile(t, filepath.Join(f.work, first), "feature\n")
		run("add", first)
		run("commit", "-qm", "first\n\nDetails.", "--author=Alice <alice@example.test>", "--date=2001-02-03T04:05:06+02:00")
		putFile(t, filepath.Join(f.work, "second"), "second\n")
		run("add", "second")
		run("commit", "-qm", "second", "--author=Bob <bob@example.test>", "--date=2002-03-04T05:06:07-03:00")
	}
	f.upstreamCommit("README", "upstream\n")
	run("fetch", "-q", "origin")
	req := vcs.ReplayRequest{OldBase: f.base, Head: run("rev-parse", "HEAD"), Onto: run("rev-parse", "origin/main")}
	if stop == "resolution committed" {
		f.seed("assembled", func(*store.Tx, *flow.WorkstreamData) error { return nil })
	} else {
		f.seedRebase(true)
	}
	if !upgrade {
		f.start(journeyConfig(nil))
		f.removeCheckout()
	}

	w := workspace.Worktree{Path: f.work, Branch: oldBranch}
	replayer := gitvcs.Replayer{}
	want, err := replayer.Replay(t.Context(), w, req)
	if err != nil {
		t.Fatal(err)
	}
	if first == "README" {
		putFile(t, filepath.Join(f.work, "README"), "resolved\n")
		want, err = replayer.Continue(t.Context(), w)
	}
	if err != nil || want.Candidate == "" {
		t.Fatalf("uninterrupted replay: %+v %v", want, err)
	}

	f.interruptReplay(w, want, stop)
	if first != "README" {
		return f, want
	}
	f.agents.on("resolve-conflict", func(t *testing.T, r turns.Request) (string, error) {
		path := filepath.Join(r.View, "README")
		if stop != "resolution committed" {
			putFile(t, path, "resolved\n")
		} else if data, err := os.ReadFile(path); err != nil || string(data) != "resolved\n" {
			t.Errorf("committed resolution: %q %v", data, err)
		}
		call(t, r, "done", map[string]string{"notes": "README: resolved the conflict."})
		return "Resolved", nil
	})
	f.agents.on("review-conflict", func(t *testing.T, r turns.Request) (string, error) {
		call(t, r, "verdict", map[string]string{"decision": "satisfactory", "summary": "Both changes stand."})
		return "Reviewed", nil
	})
	return f, want
}

func (f *checkoutFactory) interruptReplay(w workspace.Worktree, want vcs.Replay, stop string) {
	t := f.t
	t.Helper()
	run := func(args ...string) string { return git(t, append([]string{"-C", w.Path}, args...)...) }
	req := want.Request
	record := workspace.ReplayRecord{Branch: w.Branch, Head: req.Head, Onto: req.Onto}
	ref := "refs/heads/" + w.Branch
	switch stop {
	case "record saved":
		run("checkout", "-q", w.Branch)
	case "detached":
		run("checkout", "--detach", "-q", req.Onto)
	case "candidate":
	case "conflict", "paths saved":
		run("checkout", "-q", w.Branch)
		stopped, err := (gitvcs.Replayer{}).Replay(t.Context(), w, req)
		if err != nil || !stopped.InProgress {
			t.Fatalf("stop at conflict: %+v %v", stopped, err)
		}
		if stop == "conflict" {
			writeReplay(t, w.Path, gitvcs.StateFile, initialProgress(want, ref))
		}
	case "branch moved", "attached", "attached without picks":
		record.Attach = want.Candidate
		run("update-ref", ref, want.Candidate, req.Head)
		if stop != "branch moved" {
			run("symbolic-ref", "HEAD", ref)
		}
	default:
		a, b := want.Commits[0], want.Commits[1]
		progress := initialProgress(want, ref)
		run("checkout", "--detach", "-q", req.Onto)
		switch stop {
		case "core saved":
		case "pick committed":
			run("checkout", "--detach", "-q", a.Replayed)
		case "branch moved after pick", "resolution committed":
			run("checkout", "--detach", "-q", a.Replayed)
			run("update-ref", ref, a.Replayed, req.Head)
			if stop == "resolution committed" {
				progress["conflicts"] = []string{"README"}
				record.Pick, record.Conflicts = a.Original, []string{"README"}
				run("symbolic-ref", "HEAD", ref)
				f.interruptResolution(req)
			}
		case "progress saved", "last pick committed":
			progress["replayed"], progress["tip"] = []string{a.Replayed}, a.Replayed
			if stop == "last pick committed" {
				run("checkout", "--detach", "-q", b.Replayed)
			} else {
				run("checkout", "--detach", "-q", a.Replayed)
			}
		case "skipped pick":
			progress["replayed"] = []string{req.Onto}
		case "wrong child":
			run("cherry-pick", b.Original)
		case "wrong author", "wrong date", "wrong message":
			run("checkout", "--detach", "-q", a.Replayed)
			switch stop {
			case "wrong author":
				run("commit", "--amend", "--no-edit", "--author=Bob <bob@example.test>")
			case "wrong date":
				run("commit", "--amend", "--no-edit", "--date=2001-02-03T04:05:06-02:00")
			case "wrong message":
				run("commit", "--amend", "-qm", "first")
			}
			id := run("rev-parse", "HEAD")
			progress["replayed"], progress["tip"] = []string{id}, id
		default:
			t.Fatal(stop)
		}
		writeReplay(t, w.Path, gitvcs.StateFile, progress)
	}
	writeReplay(t, w.Path, "osmia-replay.json", record)
}

func (f *checkoutFactory) interruptResolution(req vcs.ReplayRequest) {
	t := f.t
	t.Helper()
	st, err := store.Open(t.Context(), f.root, f.now)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.Update(t.Context(), func(tx *store.Tx) error {
		data := flow.RebaseData{From: req.Head, Onto: req.Onto, Conflicts: []string{"README"}}
		if _, err := tx.Create(store.Subject{ID: "b_pick", Name: "rebase", Kind: "rebase", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "conflicted"}, data); err != nil {
			return err
		}
		turn, err := tx.QueueTurn(store.Turn{ID: "t_resolve", Subject: "b_pick", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Type: "resolve-conflict", Role: "integrator", Thread: "w_widgets/integrator"})
		if err != nil {
			return err
		}
		turn.State, turn.Started, turn.Attempt = store.TurnRunning, tx.Now(), 1
		turn.Outcome, turn.Report = "done", json.RawMessage(`"README: resolved the conflict."`)
		return tx.SaveTurn(turn, store.TurnQueued)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func initialProgress(want vcs.Replay, ref string) map[string]any {
	return map[string]any{
		"request": want.Request, "restore": ref, "tip": want.Request.Onto,
		"commits": []string{want.Commits[0].Original, want.Commits[1].Original},
	}
}

func writeReplay(t *testing.T, path, name string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, git(t, "-C", path, "rev-parse", "--git-path", name), string(data))
}

func (f *checkoutFactory) finishRebase(want vcs.Replay) {
	t := f.t
	t.Helper()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.eventually("rebase completed", func(b server.Board) bool {
		for _, op := range b.Operations {
			if op.Action == "rebase" && op.Error != "" {
				t.Fatal(op.Error)
			}
		}
		return state(b, "b_pick") == "done"
	})
	f.stop()
	req, candidate := want.Request, want.Candidate
	if got := git(t, "-C", f.work, "symbolic-ref", "HEAD"); got != "refs/heads/"+oldBranch {
		t.Errorf("attached to %s", got)
	}
	if got := git(t, "-C", f.work, "rev-parse", "HEAD", oldBranch); got != candidate+"\n"+candidate {
		t.Errorf("HEAD and branch: %s, want %s", got, candidate)
	}
	history := func(base, head string) string {
		return git(t, "-C", f.work, "log", "--reverse", "--format=%an <%ae> %aI%n%B%x00", base+".."+head)
	}
	if got, want := history(req.Onto, "HEAD"), history(req.OldBase, req.Head); got != want {
		t.Errorf("replayed commits %q, want %q", got, want)
	}
	if got := git(t, "-C", f.work, "status", "--porcelain"); got != "" {
		t.Errorf("index or files differ from replay: %s", got)
	}
	for _, name := range []string{gitvcs.StateFile, "osmia-replay.json", "CHERRY_PICK_HEAD"} {
		if _, err := os.Stat(git(t, "-C", f.work, "rev-parse", "--git-path", name)); !os.IsNotExist(err) {
			t.Errorf("%s after replay: %v", name, err)
		}
	}
}

func TestReplayResumesAtEachSavedOrUnsavedPick(t *testing.T) {
	for _, storage := range []string{"upgrade", "managed"} {
		for _, stop := range []string{"record saved", "detached", "core saved", "pick committed", "branch moved after pick", "progress saved", "last pick committed", "conflict", "paths saved", "resolution committed", "candidate", "branch moved", "attached", "attached without picks"} {
			t.Run(storage+"/"+stop, func(t *testing.T) {
				t.Parallel()
				f, want := replayAt(t, storage == "upgrade", stop)
				if storage == "upgrade" {
					f.start(journeyConfig(nil))
					f.removeCheckout()
				}
				f.finishRebase(want)
			})
		}
	}
}

func TestUpgradeHoldsInconsistentReplayProgressUntilRepaired(t *testing.T) {
	for _, problem := range []string{"skipped pick", "wrong child", "wrong author", "wrong date", "wrong message"} {
		t.Run(problem, func(t *testing.T) {
			t.Parallel()
			f, want := replayAt(t, true, problem)
			before, work := snapshotCheckout(t, f.checkout), snapshotCheckout(t, f.work)
			d := f.unitRepairDecision("core-replay.json")
			if !strings.Contains(d.Question, f.project) || !strings.Contains(d.Detail, f.checkout) || !strings.Contains(d.Detail, "workspace w_widgets") || !strings.Contains(d.Detail, "pick 1") {
				t.Fatal(d.Question, d.Detail)
			}
			if !maps.Equal(before, snapshotCheckout(t, f.checkout)) || !maps.Equal(work, snapshotCheckout(t, f.work)) {
				t.Fatal("held upgrade changed the checkout or worktree")
			}
			git(t, "-C", f.work, "checkout", "--detach", "-q", want.Request.Onto)
			writeReplay(t, f.work, gitvcs.StateFile, initialProgress(want, "refs/heads/"+oldBranch))
			f.answer(d, "retry", "")
			f.removeCheckout()
			f.finishRebase(want)
		})
	}
}

func TestRebaseRefusesAnUnrelatedChildWithoutChangingTheWorktree(t *testing.T) {
	f, want := replayAt(t, false, "wrong child")
	putFile(t, filepath.Join(f.work, "second"), "staged")
	git(t, "-C", f.work, "add", "second")
	putFile(t, filepath.Join(f.work, "second"), "pending")
	admin := git(t, "-C", f.work, "rev-parse", "--absolute-git-dir")
	before, work := snapshotCheckout(t, admin), snapshotCheckout(t, f.work)
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.eventually("refused replay", func(b server.Board) bool {
		for _, op := range b.Operations {
			if op.Action == "rebase" && op.Error != "" {
				if !strings.Contains(op.Error, f.work) || !strings.Contains(op.Error, "pick 1") {
					t.Fatal(op.Error)
				}
				return true
			}
		}
		return false
	})
	f.stop()
	if got := git(t, "-C", f.work, "rev-parse", oldBranch); got != want.Request.Head || !maps.Equal(before, snapshotCheckout(t, admin)) || !maps.Equal(work, snapshotCheckout(t, f.work)) {
		t.Fatal("refused replay changed the branch, worktree or replay state")
	}
}

func TestRestartedResolutionIncludesIntegratorEditsInReviewAndDelivery(t *testing.T) {
	for _, storage := range []string{"upgrade", "managed"} {
		t.Run(storage, func(t *testing.T) {
			f, want := replayAt(t, storage == "upgrade", "resolution committed")
			if storage == "upgrade" {
				f.start(journeyConfig(nil))
				f.removeCheckout()
			}
			f.agents.on("resolve-conflict", func(t *testing.T, r turns.Request) (string, error) {
				if data, err := os.ReadFile(filepath.Join(r.View, "second")); err != nil || string(data) != "second\n" {
					t.Errorf("integrator saw an incomplete replay: %q %v", data, err)
				}
				putFile(t, filepath.Join(r.View, "README"), "updated resolution\n")
				call(t, r, "done", map[string]string{"notes": "README: updated the resolution for the second change."})
				return "Resolved", nil
			})
			f.agents.on("review-conflict", func(t *testing.T, r turns.Request) (string, error) {
				if data, err := os.ReadFile(filepath.Join(r.View, "README")); err != nil || string(data) != "updated resolution\n" {
					t.Errorf("reviewed README: %q %v", data, err)
				}
				call(t, r, "verdict", map[string]string{"decision": "satisfactory", "summary": "Both changes stand."})
				return "Reviewed", nil
			})
			f.start(journeyConfig(nil))
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			f.card("deliver")
			if got := git(t, "-C", f.upstream, "show", oldBranch+":README"); got != "updated resolution" {
				t.Errorf("published README: %q", got)
			}
			if parent := git(t, "-C", f.upstream, "rev-parse", oldBranch+"^"); parent != want.Candidate {
				t.Errorf("resolution based on %s, want completed replay %s", parent, want.Candidate)
			}
		})
	}
}

func TestRestartedResolutionRefusesAnUnrelatedChildBeforeApplyingEdits(t *testing.T) {
	f, _ := replayAt(t, false, "resolution committed")
	git(t, "-C", f.work, "commit", "--amend", "-qm", "unrelated")
	putFile(t, filepath.Join(f.work, "README"), "staged")
	git(t, "-C", f.work, "add", "README")
	putFile(t, filepath.Join(f.work, "README"), "pending")
	refs := git(t, "-C", f.work, "show-ref", "--head")
	admin := git(t, "-C", f.work, "rev-parse", "--absolute-git-dir")
	before, work := snapshotCheckout(t, admin), snapshotCheckout(t, f.work)
	f.agents.on("resolve-conflict", func(t *testing.T, r turns.Request) (string, error) {
		putFile(t, filepath.Join(r.View, "README"), "overwritten")
		call(t, r, "done", map[string]string{"notes": "README: replaced the pending edits."})
		return "Resolved", nil
	})
	f.agents.on("manage", func(t *testing.T, r turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(r.Prompt, -1) {
			call(t, r, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The replay is inconsistent.", "recommendation": "Inspect the worktree."}})
		}
		return "Passed", nil
	})
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	d := f.card("work-stuck")
	f.stop()
	if !strings.Contains(d.Detail, f.work) || !strings.Contains(d.Detail, "pick 1") {
		t.Fatal(d.Detail)
	}
	if len(f.agents.turnsOf("resolve-conflict")) != 0 {
		t.Error("integrator received a worktree with inconsistent replay progress")
	}
	if got := git(t, "-C", f.work, "show-ref", "--head"); got != refs {
		t.Errorf("refs after refusal: %s, want %s", got, refs)
	}
	if !maps.Equal(before, snapshotCheckout(t, admin)) {
		t.Error("refused resolution changed the index, HEAD or replay records")
	}
	if !maps.Equal(work, snapshotCheckout(t, f.work)) {
		data, _ := os.ReadFile(filepath.Join(f.work, "README"))
		t.Errorf("refused resolution changed worktree files, README now contains %q", data)
	}
}
