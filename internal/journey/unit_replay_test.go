package journey

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/vcs"
	gitvcs "github.com/kpenfound/agentcore/vcs/git"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func unitReplayAt(t *testing.T, upgrade bool, stop string) (*checkoutFactory, workspace.Worktree) {
	t.Helper()
	f := checkoutProject(t)
	w := workspace.Worktree{Path: filepath.Join(filepath.Dir(f.work), "u_resume"), Branch: oldBranch + "--resume"}
	git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", w.Branch, w.Path, oldBranch)
	for _, name := range []string{"first", "second"} {
		putFile(t, filepath.Join(w.Path, name), name+" pick\n")
		git(t, "-C", w.Path, "add", name)
		git(t, "-C", w.Path, "commit", "-qm", name)
	}
	putFile(t, filepath.Join(f.work, "README"), "feature\n")
	git(t, "-C", f.work, "commit", "-qam", "feature")
	req := vcs.ReplayRequest{OldBase: f.base, Head: git(t, "-C", w.Path, "rev-parse", "HEAD"), Onto: git(t, "-C", f.work, "rev-parse", "HEAD")}
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		return f.queueBuilder(tx, feature.UnitData{Base: f.base, Candidate: req.Head})
	})
	if !upgrade {
		f.start(journeyConfig(nil))
		f.removeCheckout()
	}
	if stop != "fresh" {
		want, err := (gitvcs.Replayer{}).Replay(t.Context(), w, req)
		if err != nil || want.Candidate == "" {
			t.Fatalf("uninterrupted unit replay: %+v %v", want, err)
		}
		f.interruptReplay(w, want, stop)
	}
	return f, w
}

func (f *checkoutFactory) finishUnitReplay(readme string) {
	t := f.t
	t.Helper()
	f.agents.on("implement", func(t *testing.T, r turns.Request) (string, error) {
		for name, want := range map[string]string{"README": readme, "first": "first pick", "second": "second pick"} {
			if got, err := os.ReadFile(filepath.Join(r.View, name)); err != nil || string(got) != want+"\n" {
				t.Errorf("builder received %s: %q %v, want %q", name, got, err, want)
			}
		}
		putFile(t, filepath.Join(r.View, "second"), "second pick and builder edit\n")
		call(t, r, "done", map[string]string{"summary": "Extended the second pick."})
		return "Done", nil
	})
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	board := f.eventually("unit merged", func(b server.Board) bool {
		for _, turn := range b.Turns {
			if turn.Type == "implement" && turn.Error != "" {
				t.Fatal(turn.Error)
			}
		}
		for _, d := range b.Decisions {
			if d.Kind == "work-stuck" {
				t.Fatal(d.Detail)
			}
		}
		return state(b, "u_resume") == "merged"
	})
	s, _ := subject(board, "unit", "resume")
	var data feature.UnitData
	if err := s.Decode(&data); err != nil {
		t.Fatal(err)
	}
	base := git(t, "-C", f.repo, "rev-parse", data.Merged+"^")
	if data.Base != base || git(t, "-C", f.repo, "rev-parse", data.Candidate+"~3") != base {
		t.Fatalf("candidate %s with base %s, want two picks and builder edit on %s", data.Candidate, data.Base, base)
	}
	for name, want := range map[string]string{"README": readme, "first": "first pick", "second": "second pick and builder edit"} {
		if got := git(t, "-C", f.repo, "show", data.Candidate+":"+name); got != want {
			t.Errorf("candidate %s: %q, want %q", name, got, want)
		}
	}
}

func TestBuilderReceivesEveryUnitPickOnTheFeatureHead(t *testing.T) {
	for _, storage := range []string{"upgrade", "managed"} {
		for _, stop := range []string{"record saved", "detached", "core saved", "pick committed", "progress saved", "last pick committed", "candidate", "branch moved", "attached"} {
			t.Run(storage+"/"+stop, func(t *testing.T) {
				t.Parallel()
				f, _ := unitReplayAt(t, storage == "upgrade", stop)
				if storage == "upgrade" {
					f.start(journeyConfig(nil))
					f.removeCheckout()
				}
				f.finishUnitReplay("feature")
			})
		}
	}
}

func TestBuilderReceivesTheFeatureHeadThatAdvancedDuringReplay(t *testing.T) {
	f, w := unitReplayAt(t, false, "candidate")
	candidate := git(t, "-C", w.Path, "rev-parse", "HEAD")
	condition := "case \"$*\" in *'refs/osmia/keep/" + candidate + " '*) true;; *) false;; esac"
	advance := "echo newest > '" + f.work + "/README' && git -C '" + f.work + "' -c user.name=Owner -c user.email=owner@example.test commit -qam newest || exit 1"
	interceptUpgradeGit(t, condition, advance)
	f.finishUnitReplay("newest")
}

func TestTrackedChangesBlockAnUnstartedUnitReplay(t *testing.T) {
	for _, test := range []struct {
		name, stop string
		upgrade    bool
	}{
		{"upgrade", "record saved", true},
		{"recorded", "record saved", false},
		{"fresh", "fresh", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f, w := unitReplayAt(t, test.upgrade, test.stop)
			putFile(t, filepath.Join(w.Path, "first"), "staged")
			git(t, "-C", w.Path, "add", "first")
			putFile(t, filepath.Join(w.Path, "second"), "pending")
			admin := git(t, "-C", w.Path, "rev-parse", "--absolute-git-dir")
			before, files := snapshotCheckout(t, admin), snapshotCheckout(t, w.Path)
			head := git(t, "-C", w.Path, "rev-parse", w.Branch)
			var detail string
			if test.upgrade {
				detail = f.unitRepairDecision("tracked files").Detail
			} else {
				f.agents.on("manage", func(*testing.T, turns.Request) (string, error) { return "Left for the owner.", nil })
				f.start(journeyConfig(func(c *config.Config) { c.Budget.Retries = 0 }))
				f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
				f.eventually("builder blocked by tracked changes", func(b server.Board) bool {
					for _, d := range b.Decisions {
						if d.Kind == "work-stuck" && d.Subject == "u_resume" {
							detail = d.Detail
							return true
						}
					}
					return false
				})
			}
			f.stop()
			for _, want := range []string{w.Path, "first", "second"} {
				if !strings.Contains(detail, want) {
					t.Errorf("missing %s in %s", want, detail)
				}
			}
			if len(f.agents.turnsOf("implement")) != 0 {
				t.Error("builder started over pending changes")
			}
			if git(t, "-C", w.Path, "rev-parse", w.Branch) != head || !maps.Equal(before, snapshotCheckout(t, admin)) || !maps.Equal(files, snapshotCheckout(t, w.Path)) {
				t.Fatal("refused replay changed the unit branch, index, files or replay records")
			}
		})
	}
}
