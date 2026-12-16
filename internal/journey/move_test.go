package journey

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/hillclimb"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func stopAtMove(t *testing.T) func(*factory) (string, string, string) {
	t.Helper()
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	stop := filepath.Join(bin, "stopped")
	script := `#!/bin/sh
for arg; do
  if [ "$arg" = "osmia: rebase" ] && [ ! -f "` + stop + `" ]; then
    echo "$2" > "` + stop + `.work"
    while [ "$1" != HEAD ]; do shift; done
    echo "$3 $2" > "` + stop + `"
    exec sleep 90
  fi
  if [ "$arg" = fetch ] && [ -f "` + stop + `" ] && [ ! -f "` + stop + `.fetch" ]; then
    "` + real + `" -C "$(cat "` + stop + `.work")" rev-parse HEAD > "` + stop + `.fetch"
  fi
done
exec "` + real + `" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return func(f *factory) (string, string, string) {
		t.Helper()
		var ids []string
		f.eventually("move waiting to update HEAD", func(server.Board) bool {
			data, _ := os.ReadFile(stop)
			ids = strings.Fields(string(data))
			return len(ids) == 2
		})
		f.stop()
		return ids[0], ids[1], stop + ".fetch"
	}
}

func TestInterruptedDiscardKeepsTheFailedChecksDecision(t *testing.T) {
	t.Run("restart", func(t *testing.T) { retryDiscard(t, false) })
	t.Run("intervening rebase", func(t *testing.T) { retryDiscard(t, true) })
}

func climbScore(value string) script {
	return func(t *testing.T, req turns.Request) (string, error) {
		putFile(t, filepath.Join(req.View, "score.txt"), value)
		call(t, req, "done", map[string]string{"summary": "Set latency to " + value})
		return "Done.", nil
	}
}

func (f *factory) startClimb(spec string, attempt script) store.Subject {
	f.builders(plan())
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"climb-spec.json": spec}})
		return "Drafted.", nil
	})
	f.agents.on("climb-evaluator", climbScore("100"))
	f.agents.on("climb-attempt", attempt)
	f.post("/handin", flow.HandIn{Key: "discard", Projects: []string{f.project}, Brief: "Lower latency.", Kind: "hill-climb"}, http.StatusAccepted)
	f.answer(f.card("ratify"), "ratify", "")
	approval := f.card("climb-approval")
	ws, _ := subject(f.board(), "workstream", "")
	f.answer(approval, "approve", "")
	return ws
}

func retryDiscard(t *testing.T, rebase bool) {
	stop := stopAtMove(t)
	f := newFactory(t, nil)
	f.checks.fail = 1
	spec := strings.Replace(climbSpec, `"stop":{"max_attempts":4}`, `"guardrails":{"checks":true},"stop":{"max_attempts":2}`, 1)
	ws := f.startClimb(spec, climbScore("50"))
	data, err := flow.Workstream(ws)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(f.root, "workspaces", f.project, ws.ID)
	attempt, best, _ := stop(f)
	if git(t, "-C", work, "rev-parse", "HEAD") != attempt || git(t, "-C", work, "show", ":score.txt") != "100" {
		t.Fatal("discard did not stop with the best index and the attempt HEAD")
	}
	if rebase {
		provider := f.gitHost.Project(f.root, f.project, "acme/widgets", "")
		feature, found, err := provider.Workspace(t.Context(), ws.ID)
		if err != nil || !found {
			t.Fatalf("acquire feature: %v", err)
		}
		f.upstreamCommit("upstream", "newer")
		git(t, "-C", work, "fetch", "-q", f.upstream, "main")
		onto := git(t, "-C", work, "rev-parse", "FETCH_HEAD")
		best, _, err = provider.ReplayIn(t.Context(), feature, onto, f.now())
		if err != nil || git(t, "-C", work, "rev-parse", "HEAD^") != onto {
			t.Fatalf("rebase before measure retry: %s %v", best, err)
		}
	}
	f.agents.on("climb-attempt", func(t *testing.T, req turns.Request) (string, error) {
		for _, ref := range []string{"HEAD", data.Branch} {
			if got := git(t, "-C", work, "rev-parse", ref); got != best {
				t.Errorf("builder's %s is %s, want %s", ref, got, best)
			}
		}
		if got := git(t, "-C", work, "status", "--porcelain"); got != "" {
			t.Errorf("builder inherited changes: %s", got)
		}
		if got, err := os.ReadFile(filepath.Join(req.View, "score.txt")); err != nil || string(got) != "100" {
			t.Errorf("builder received %q: %v", got, err)
		}
		return climbScore("80")(t, req)
	})
	f.start(journeyConfig(nil))
	f.card("deliver")
	climb, _ := subject(f.board(), "climb", "")
	var result hillclimb.Data
	if err := climb.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Attempts) != 2 || result.Attempts[0].Commit != attempt || result.Attempts[0].Kept || result.Attempts[0].Reason != discardReason || result.Best != 80 {
		t.Fatalf("climb after retry: %+v", result)
	}
	f.checks.mu.Lock()
	defer f.checks.mu.Unlock()
	if f.checks.runs != 2 {
		t.Errorf("checks ran %d times for two attempts", f.checks.runs)
	}
}

func TestInterruptedPublishFinishesTheMoveBeforeReplayingOnANewerBase(t *testing.T) {
	stop := stopAtMove(t)
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "feature"), "done")
	git(t, "-C", f.work, "add", "feature")
	git(t, "-C", f.work, "commit", "-qm", "feature")
	f.seed("assembled", f.publish)
	f.start(journeyConfig(nil))
	f.removeCheckout()
	git(t, "-C", f.repo, "config", "core.logAllRefUpdates", "true")
	f.upstreamCommit("upstream", "first")
	first := git(t, "-C", f.upstream, "rev-parse", "main")
	putFile(t, filepath.Join(f.work, "README"), "staged")
	git(t, "-C", f.work, "add", "README")
	putFile(t, filepath.Join(f.work, "README"), "pending")
	signed := 0
	f.sign = func(_ context.Context, _ *workspace.Git, _, _, head string, _ []workspace.DeliveryMessage) (string, error) {
		signed++
		if got := git(t, "-C", f.work, "rev-parse", "HEAD"); got != head {
			t.Errorf("signing %s with HEAD %s", head, got)
		}
		if got := git(t, "-C", f.work, "show", ":upstream"); got != "second" {
			t.Errorf("signing with upstream %q in index", got)
		}
		return head, nil
	}
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	from, moved, fetch := stop(f.factory)
	if git(t, "-C", f.work, "rev-parse", "HEAD") != from || git(t, "-C", f.work, "show", ":upstream") != "first" || signed != 0 {
		t.Fatal("publish did not stop between updating files and signing")
	}
	git(t, "-C", f.repo, "gc", "--prune=now")
	f.upstreamCommit("upstream", "second")
	second := git(t, "-C", f.upstream, "rev-parse", "main")
	f.start(journeyConfig(nil))
	f.card("deliver")
	f.stop()
	if head, err := os.ReadFile(fetch); err != nil || strings.TrimSpace(string(head)) != moved {
		t.Errorf("HEAD at the first fetch after restart: %s, want %s (%v)", head, moved, err)
	}
	if got := git(t, "-C", f.work, "rev-parse", "HEAD@{1}", "HEAD@{1}^", "HEAD^"); got != strings.Join([]string{moved, first, second}, "\n") {
		t.Fatalf("moves across restart: %s", got)
	}
	if signed != 1 || git(t, "-C", f.upstream, "rev-parse", oldBranch) != git(t, "-C", f.work, "rev-parse", "HEAD") {
		t.Fatalf("publish signed %d times or pushed the wrong commit", signed)
	}
	if got, err := os.ReadFile(filepath.Join(f.work, "README")); err != nil || string(got) != "pending" || git(t, "-C", f.work, "show", ":README") != "staged" {
		t.Fatalf("pending edits: %q %v", got, err)
	}
}

func TestUpgradeResumesInterruptedMovesWithoutDiscardingEdits(t *testing.T) {
	for _, stop := range []string{"branch first", "branch log only", "unknown HEAD entry", "conflicting logs", "no logs", "completed without logs", "unknown move", "files first", "before index installation", "ambiguous", "invalid record", "completed"} {
		t.Run(stop, func(t *testing.T) {
			f := checkoutProject(t)
			file := filepath.Join(f.work, "feature")
			putFile(t, file, "best")
			git(t, "-C", f.work, "add", "feature")
			git(t, "-C", f.work, "commit", "-qm", "best")
			best := git(t, "-C", f.work, "rev-parse", "HEAD")
			putFile(t, file, "attempt")
			git(t, "-C", f.work, "commit", "-qam", "attempt")
			attempt := git(t, "-C", f.work, "rev-parse", "HEAD")
			putFile(t, filepath.Join(f.work, "README"), "staged")
			git(t, "-C", f.work, "add", "README")
			putFile(t, filepath.Join(f.work, "README"), "pending")
			before := "attempt"
			switch stop {
			case "before index installation":
				admin := git(t, "-C", f.work, "rev-parse", "--absolute-git-dir")
				move, err := json.Marshal(workspace.MoveRecord{Operation: "o_publish", Branch: oldBranch, From: attempt, To: best})
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(admin, workspace.MoveFile), string(move))
				git(t, "-C", f.work, "read-tree", "-u", "-m", "--index-output="+filepath.Join(admin, workspace.MoveIndex), attempt, best)
				before = "best"
			case "files first", "invalid record":
				provider := workspace.Git{Repository: f.checkout, Directory: filepath.Dir(f.work)}
				lock := filepath.Join(f.checkout, ".git", "refs", "heads", oldBranch+".lock")
				putFile(t, lock, "")
				w := workspace.Worktree{Path: f.work, Branch: oldBranch}
				if err := provider.Move(workspace.WithOperation(t.Context(), "o_publish"), w, attempt, best); err == nil {
					t.Fatal("moved locked branch")
				}
				if err := os.Remove(lock); err != nil {
					t.Fatal(err)
				}
				before = "best"
				if stop == "invalid record" {
					putFile(t, git(t, "-C", f.work, "rev-parse", "--git-path", "osmia-move.json"), "{}")
				}
			default:
				git(t, "-C", f.work, "update-ref", "-m", "osmia: rebase", "HEAD", best, attempt)
				if stop == "ambiguous" {
					before = "independent resolution"
					putFile(t, file, before)
					git(t, "-C", f.work, "add", "feature")
				}
				if stop == "completed" || stop == "completed without logs" {
					git(t, "-C", f.work, "read-tree", "-u", "-m", attempt, best)
					before = "best"
				}
			}
			headLog := git(t, "-C", f.work, "rev-parse", "--git-path", "logs/HEAD")
			branchLog := filepath.Join(f.checkout, ".git", "logs", "refs", "heads", oldBranch)
			switch stop {
			case "branch log only", "no logs", "completed without logs":
				if err := os.Remove(headLog); err != nil {
					t.Fatal(err)
				}
				if stop != "branch log only" {
					if err := os.Remove(branchLog); err != nil {
						t.Fatal(err)
					}
				}
			case "conflicting logs":
				putFile(t, headLog, f.base+" "+best+"\tosmia: rebase\n")
			case "unknown HEAD entry", "unknown move":
				putFile(t, headLog, attempt+" "+best+"\tunknown\n")
				if stop == "unknown move" {
					putFile(t, branchLog, attempt+" "+best+"\tunknown\n")
				}
			}
			f.seed("assembled", func(tx *store.Tx, ws *flow.WorkstreamData) error {
				ws.Head = attempt
				return f.publish(tx, ws)
			})
			repair := stop == "conflicting logs" || stop == "ambiguous" || stop == "invalid record" || stop == "no logs" || stop == "unknown move"
			checkout := snapshotCheckout(t, f.checkout)
			indexBefore := git(t, "-C", f.work, "show", ":feature")
			f.start(journeyConfig(nil))
			if repair {
				d := f.card("storage-repair")
				if !strings.Contains(d.Detail, "move") || !strings.Contains(d.Detail, "w_widgets") {
					t.Fatal(d.Detail)
				}
				f.stop()
			} else {
				f.waitForUpgrade()
			}
			if !maps.Equal(checkout, snapshotCheckout(t, f.checkout)) {
				t.Fatal("upgrade modified the old checkout")
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != before || git(t, "-C", f.work, "show", ":feature") != indexBefore {
				t.Fatalf("upgrade changed the files or index: %q %v", got, err)
			}
			if repair {
				return
			}
			f.removeCheckout()
			git(t, "-C", f.repo, "gc", "--prune=now")
			f.start(journeyConfig(nil))
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			f.card("deliver")
			if got := git(t, "-C", f.upstream, "rev-parse", oldBranch); got != best || git(t, "-C", f.work, "rev-parse", "HEAD") != best {
				t.Fatalf("published %s, want %s", got, best)
			}
			for name, content := range map[string]string{"feature": "best", "README": "pending"} {
				if got, err := os.ReadFile(filepath.Join(f.work, name)); err != nil || string(got) != content {
					t.Errorf("%s: %q %v", name, got, err)
				}
			}
			if got := git(t, "-C", f.work, "show", ":README"); got != "staged" || git(t, "-C", f.work, "show", ":feature") != "best" {
				t.Fatalf("index after recovery: %s", got)
			}
		})
	}
}

func TestUpgradeRecoversInterruptedClimbDiscards(t *testing.T) {
	for _, stop := range []string{"missing logs", "unknown entry", "before move", "completed", "mixed index", "conflicting reflog", "wrong HEAD destination", "wrong branch destination"} {
		t.Run(stop, func(t *testing.T) { resumeClimbDiscard(t, stop) })
	}
}

func editReadme(t *testing.T, work string) {
	t.Helper()
	putFile(t, filepath.Join(work, "README"), "staged")
	git(t, "-C", work, "add", "README")
	putFile(t, filepath.Join(work, "README"), "pending")
}

func (f *checkoutFactory) climbAttempt(changed bool) (string, string) {
	t := f.t
	score := filepath.Join(f.work, "score.txt")
	putFile(t, score, "100")
	git(t, "-C", f.work, "add", "score.txt")
	git(t, "-C", f.work, "commit", "-qm", "best")
	best := git(t, "-C", f.work, "rev-parse", "HEAD")
	if changed {
		putFile(t, score, "50")
		putFile(t, filepath.Join(f.work, "rejected"), "failed checks")
		git(t, "-C", f.work, "add", "rejected")
		git(t, "-C", f.work, "commit", "-qam", "attempt")
	}
	attempt := git(t, "-C", f.work, "rev-parse", "HEAD")
	editReadme(t, f.work)
	return best, attempt
}

const discardReason = "it improved the metric but the project's checks failed: go:test"

func resumeClimbDiscard(t *testing.T, stop string) {
	f := checkoutProject(t)
	best, attempt := f.climbAttempt(true)
	if stop != "before move" {
		git(t, "-C", f.work, "update-ref", "-m", "unknown", "HEAD", best, attempt)
	}
	headLog := git(t, "-C", f.work, "rev-parse", "--git-path", "logs/HEAD")
	branchLog := filepath.Join(f.checkout, ".git", "logs", "refs", "heads", oldBranch)
	var conflictingLog string
	switch stop {
	case "missing logs":
		for _, path := range []string{headLog, branchLog} {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	case "completed":
		git(t, "-C", f.work, "read-tree", "-u", "-m", attempt, best)
	case "mixed index":
		git(t, "-C", f.work, "restore", "--source=HEAD", "--staged", "--worktree", "score.txt")
	case "conflicting reflog":
		conflictingLog = headLog
		other := git(t, "-C", f.work, "commit-tree", attempt+"^{tree}", "-m", "different attempt")
		putFile(t, conflictingLog, other+" "+best+"\tosmia: rebase\n")
	case "wrong HEAD destination", "wrong branch destination":
		conflictingLog = headLog
		if stop == "wrong branch destination" {
			conflictingLog = branchLog
		}
		other := git(t, "-C", f.work, "commit-tree", best+"^{tree}", "-m", "different destination")
		putFile(t, conflictingLog, attempt+" "+other+"\tunknown\n")
	}

	f.seedMeasurement(best, attempt, true, 2)
	checkout, files := snapshotCheckout(t, f.checkout), snapshotCheckout(t, f.work)
	if conflictingLog != "" || stop == "mixed index" {
		d := f.measurementRepair(checkout, files)
		if stop == "mixed index" {
			git(t, "-C", f.work, "restore", "--source="+attempt, "--staged", "--worktree", "score.txt")
		} else {
			putFile(t, conflictingLog, attempt+" "+best+"\tunknown\n")
		}
		checkout, files = snapshotCheckout(t, f.checkout), snapshotCheckout(t, f.work)
		f.answer(d, "retry", "")
	} else {
		f.start(journeyConfig(nil))
	}
	f.waitForUpgrade()
	delete(files, filepath.Join(f.work, ".git"))
	after := snapshotCheckout(t, f.work)
	delete(after, filepath.Join(f.work, ".git"))
	if !maps.Equal(checkout, snapshotCheckout(t, f.checkout)) || !maps.Equal(files, after) {
		t.Fatal("upgrade changed checkout or worktree files")
	}
	f.removeCheckout()
	git(t, "-C", f.repo, "gc", "--prune=now")
	git(t, "-C", f.repo, "cat-file", "-e", attempt+"^{commit}")
	f.agents.on("climb-attempt", func(t *testing.T, req turns.Request) (string, error) {
		for _, ref := range []string{"HEAD", oldBranch} {
			if got := git(t, "-C", f.work, "rev-parse", ref); got != best {
				t.Errorf("%s is %s, want %s", ref, got, best)
			}
		}
		if got := git(t, "-C", f.work, "status", "--porcelain"); got != "MM README" || git(t, "-C", f.work, "show", ":README") != "staged" {
			t.Errorf("builder inherited changes: %s", got)
		}
		for name, want := range map[string]string{"score.txt": "100", "README": "pending"} {
			if got, err := os.ReadFile(filepath.Join(req.View, name)); err != nil || string(got) != want {
				t.Errorf("builder received %s: %q %v", name, got, err)
			}
		}
		putFile(t, filepath.Join(req.View, "score.txt"), "80")
		call(t, req, "done", map[string]string{"summary": "Lowered latency."})
		return "Done", nil
	})
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	climb, _ := subject(f.board(), "climb", "")
	var result hillclimb.Data
	if err := climb.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Attempts) != 2 || result.Attempts[0].Kept || result.Attempts[0].Commit != attempt || result.Attempts[0].Reason != discardReason || result.Best != 80 {
		t.Fatalf("climb after upgrade: %+v", result)
	}
}

func (f *checkoutFactory) seedMeasurement(best, discard string, running bool, limit int) {
	f.seed("building", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		ws.Kind, ws.Head = "hill-climb", best
		ws.Seal.Pins = map[string]int{"climb-spec.json": 1}
		if _, err := tx.PutDocument("w_widgets", "climb-spec.json", strings.Replace(climbSpec, `"max_attempts":4`, fmt.Sprintf(`"max_attempts":%d`, limit), 1), "architect", 0); err != nil {
			return err
		}
		data := hillclimb.Data{BestAt: best, Baseline: 100, Best: 100, Units: map[string]string{"latency": "ms"}, Pending: "Batch uploads."}
		if _, err := tx.Create(store.Subject{ID: "c_widgets", Name: "climb", Kind: "climb", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "climbing"}, data); err != nil {
			return err
		}
		op, err := tx.StartOperation(store.Operation{ID: "o_measure", Subject: "c_widgets", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "climb-measure", Input: json.RawMessage(`{}`)})
		if err != nil || !running {
			return err
		}
		return claimMeasurement(tx, op, discard)
	})
}

func claimMeasurement(tx *store.Tx, op store.Operation, discard string) error {
	op.State, op.Attempts = store.OperationRunning, 1
	if discard != "" {
		op.Input = json.RawMessage(`{"discard":{"commit":"` + discard + `","reason":"` + discardReason + `","kept":false}}`)
	}
	return tx.SaveOperation(op, store.OperationPending)
}

func (f *checkoutFactory) measurementRepair(checkout, files map[string][32]byte) store.Decision {
	t := f.t
	t.Helper()
	d := f.unitRepairDecision("move")
	if !strings.Contains(d.Question, f.project) || !strings.Contains(d.Detail, f.checkout) || !strings.Contains(d.Detail, "workspace w_widgets") || !strings.Contains(d.Detail, "o_measure") {
		t.Fatalf("repair decision: %+v", d)
	}
	if !maps.Equal(checkout, snapshotCheckout(t, f.checkout)) || !maps.Equal(files, snapshotCheckout(t, f.work)) {
		t.Fatal("failed upgrade changed checkout or worktree")
	}
	return d
}

func TestUpgradeResumesClimbMeasurements(t *testing.T) {
	for _, tc := range []struct {
		name                                                   string
		unchanged, running, discarded, movedBranch, movedFiles bool
	}{
		{name: "queued"},
		{name: "unchanged attempt", unchanged: true},
		{name: "measuring", running: true},
		{name: "discard saved", running: true, discarded: true},
		{name: "branch moved", running: true, discarded: true, movedBranch: true},
		{name: "completed", running: true, discarded: true, movedBranch: true, movedFiles: true},
		{name: "branch moved without outcome", running: true, movedBranch: true},
		{name: "completed without outcome", running: true, movedBranch: true, movedFiles: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := checkoutProject(t)
			best, attempt := f.climbAttempt(!tc.unchanged)
			if tc.movedBranch {
				git(t, "-C", f.work, "update-ref", "HEAD", best, attempt)
			}
			if tc.movedFiles {
				git(t, "-C", f.work, "read-tree", "-u", "-m", attempt, best)
			}
			discard := ""
			if tc.discarded {
				discard = attempt
			}
			f.seedMeasurement(best, discard, tc.running, 1)
			if tc.movedBranch && !tc.discarded {
				checkout, files := snapshotCheckout(t, f.checkout), snapshotCheckout(t, f.work)
				f.measurementRepair(checkout, files)
				f.eventually("measurement returned to the queue", func(b server.Board) bool {
					return len(b.Operations) == 1 && b.Operations[0].State == store.OperationPending && b.Operations[0].Attempts == 0
				})
				f.stop()
				d := f.measurementRepair(checkout, files)
				if tc.movedFiles {
					git(t, "-C", f.work, "read-tree", "-u", "-m", best, attempt)
				}
				git(t, "-C", f.work, "update-ref", "HEAD", attempt, best)
				f.answer(d, "retry", "")
			} else {
				f.start(journeyConfig(nil))
			}
			f.removeCheckout()
			git(t, "-C", f.repo, "gc", "--prune=now")
			git(t, "-C", f.repo, "cat-file", "-e", attempt+"^{commit}")
			f.resumeMeasurement(f.work, oldBranch, best, attempt, tc.discarded)
		})
	}
}

func (f *factory) resumeMeasurement(work, branch, best, attempt string, discarded bool) {
	t := f.t
	t.Helper()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	climb, _ := subject(f.board(), "climb", "")
	var data hillclimb.Data
	if err := climb.Decode(&data); err != nil {
		t.Fatal(err)
	}
	f.stop()
	head, score, reason, runs := attempt, "50", "it scored 50 against a best of 100", 1
	if discarded {
		head, score, reason, runs = best, "100", discardReason, 0
	} else if attempt == best {
		score, reason, runs = "100", "the attempt changed nothing", 0
	}
	if len(data.Attempts) != 1 || data.Attempts[0].Commit != attempt || data.Attempts[0].Kept != (head != best) || data.Attempts[0].Reason != reason || data.BestAt != head {
		t.Fatalf("climb after restart: %+v", data)
	}
	if got := len(f.evaluator.runs); got != runs {
		t.Errorf("evaluator ran %d times, want %d", got, runs)
	}
	if got := git(t, "-C", work, "symbolic-ref", "HEAD"); got != "refs/heads/"+branch {
		t.Errorf("HEAD points to %s, want %s", got, branch)
	}
	if got := git(t, "-C", work, "rev-parse", "HEAD", branch); got != head+"\n"+head {
		t.Errorf("HEAD and branch at %s, want %s", got, head)
	}
	if got := git(t, "-C", work, "status", "--porcelain"); got != "MM README" {
		t.Errorf("worktree changes: %s", got)
	}
	if got := git(t, "-C", work, "show", ":README"); got != "staged" {
		t.Errorf("staged README: %q", got)
	}
	if got := git(t, "-C", work, "show", ":score.txt"); got != score {
		t.Errorf("score in index: %q, want %q", got, score)
	}
	for name, want := range map[string]string{"score.txt": score, "README": "pending"} {
		if got, err := os.ReadFile(filepath.Join(work, name)); err != nil || string(got) != want {
			t.Errorf("%s after restart: %q %v, want %q", name, got, err, want)
		}
	}
}

func TestRestartResumesClimbMeasurements(t *testing.T) {
	for _, stop := range []string{"queued", "measuring", "discard saved", "move recorded", "files moved", "index installed", "completed"} {
		t.Run(stop, func(t *testing.T) {
			f := newFactory(t, nil)
			spec := strings.Replace(climbSpec, `"max_attempts":4`, `"max_attempts":1`, 1)
			ws := f.startClimb(spec, func(t *testing.T, req turns.Request) (string, error) {
				f.request(http.MethodPut, "/pause", nil, http.StatusOK)
				return climbScore("50")(t, req)
			})
			b := f.eventually("paused before measuring", func(b server.Board) bool {
				return b.Paused && len(b.Operations) == 1 && b.Operations[0].Action == "climb-measure" && b.Operations[0].State == store.OperationPending
			})
			data, err := flow.Workstream(ws)
			if err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(f.root, "workspaces", f.project, ws.ID)
			best, attempt := data.Head, git(t, "-C", work, "rev-parse", "HEAD")
			if attempt == best {
				t.Fatal("attempt did not advance the branch")
			}
			editReadme(t, work)
			op := b.Operations[0]
			discard := ""
			if stop != "queued" {
				if stop != "measuring" {
					discard = attempt
				}
				if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
					return claimMeasurement(tx, op, discard)
				}); err != nil {
					t.Fatal(err)
				}
			}
			switch stop {
			case "move recorded", "files moved", "index installed":
				admin := git(t, "-C", work, "rev-parse", "--absolute-git-dir")
				move, err := json.Marshal(workspace.MoveRecord{Operation: op.ID, Branch: data.Branch, From: attempt, To: best, Once: true, FilesUpdated: stop == "index installed"})
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(admin, workspace.MoveFile), string(move))
				if stop == "files moved" {
					git(t, "-C", work, "read-tree", "-u", "-m", "--index-output="+filepath.Join(admin, workspace.MoveIndex), attempt, best)
				}
				if stop == "index installed" {
					git(t, "-C", work, "read-tree", "-u", "-m", attempt, best)
				}
			case "completed":
				provider := f.gitHost.Project(f.root, f.project, "acme/widgets", "")
				w := workspace.Worktree{Path: work, Branch: data.Branch}
				if _, err := provider.MoveOnce(workspace.WithOperation(t.Context(), op.ID), w, attempt, best); err != nil {
					t.Fatal(err)
				}
			}
			f.stop()
			f.evaluator = &scoreFile{}
			f.resumeMeasurement(work, data.Branch, best, attempt, discard != "")
		})
	}
}
