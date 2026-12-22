package journey

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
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
