package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/vcs"
)

func replayWorkspace(t *testing.T) (fixture, Worktree, string) {
	t.Helper()
	f := newFixture(t)
	f.provider = f.project()
	base, err := f.provider.Fetch(t.Context(), "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := f.provider.Acquire(t.Context(), vcs.Request{Name: "feature", Branch: "osmia/feature", Ref: base})
	if err != nil {
		t.Fatal(err)
	}
	return f, acquired.(Worktree), base
}

func halfAttachedReplay(t *testing.T) (*Git, Worktree, ReplayRecord, string) {
	t.Helper()
	ctx := t.Context()
	f, w, base := replayWorkspace(t)
	first := f.commitFiles(t, w, base, map[string]string{"first": "first pick\n"})
	head := f.commitFiles(t, w, first, map[string]string{"README": "feature\n"})
	f.advance(t, "README")
	onto, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, conflicts, err := f.provider.ReplayIn(ctx, w, onto, time.Now()); err != nil || !slices.Equal(conflicts, []string{"README"}) {
		t.Fatalf("start replay: %v %v", conflicts, err)
	}
	stop := git(t, "-C", w.Path, "rev-parse", "HEAD")
	git(t, "-C", w.Path, "update-ref", "--no-deref", "HEAD", stop)
	writeFiles(t, w.Path, map[string]string{"README": "staged\n"})
	git(t, "-C", w.Path, "add", "README")
	writeFiles(t, w.Path, map[string]string{"README": "resolved\n"})
	return f.project(), w, ReplayRecord{Branch: w.Branch, Head: head, Base: base, Onto: onto}, stop
}

func TestReplayRefusesAnUnexpectedBranchWithoutChangingTheResolution(t *testing.T) {
	for _, problem := range []string{"unrelated branch", "branch and HEAD away from the recorded stop"} {
		t.Run(problem, func(t *testing.T) {
			t.Parallel()
			g, w, rec, stop := halfAttachedReplay(t)
			ref := "refs/heads/" + w.Branch
			git(t, "-C", w.Path, "update-ref", ref, rec.Onto)
			if problem != "unrelated branch" {
				git(t, "-C", w.Path, "update-ref", "--no-deref", "HEAD", rec.Onto)
				stop = rec.Onto
			}
			if _, _, err := g.ContinueReplay(t.Context(), w, time.Now()); err == nil {
				t.Fatal("continued with a branch outside the replay")
			}
			if got := git(t, "-C", w.Path, "rev-parse", ref, "HEAD", "CHERRY_PICK_HEAD"); got != rec.Onto+"\n"+stop+"\n"+rec.Head {
				t.Fatalf("refused replay changed the refs: %s", got)
			}
			if got := git(t, "-C", w.Path, "branch", "--show-current"); got != "" {
				t.Fatalf("attached to %s", got)
			}
			if got := git(t, "-C", w.Path, "show", ":README"); got != "staged" || readFile(t, filepath.Join(w.Path, "README")) != "resolved\n" {
				t.Fatal("refused replay changed the resolution")
			}
		})
	}
}

func TestReplayResumesAfterTheBranchMovedToTheConflictStop(t *testing.T) {
	for _, resume := range []string{"Replaying", "ContinueReplay", "ReplayInFrom"} {
		t.Run(resume, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			g, w, rec, stop := halfAttachedReplay(t)
			ref := "refs/heads/" + w.Branch
			if resume == "Replaying" {
				lock := filepath.Join(g.Repository, ref+".lock")
				if err := os.WriteFile(lock, nil, 0600); err != nil {
					t.Fatal(err)
				}
				pick, _, active, err := g.Replaying(ctx, w)
				if err := os.Remove(lock); err != nil {
					t.Fatal(err)
				}
				if err != nil || !active || pick != rec.Head {
					t.Fatalf("replay stop %s %t: %v", pick, active, err)
				}
				if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != ref {
					t.Fatal(got)
				}
				if got := git(t, "-C", w.Path, "show", ":README"); got != "staged" {
					t.Fatalf("index after reattachment: %s", got)
				}
			}
			var commit string
			var left []string
			var err error
			if resume == "ReplayInFrom" {
				commit, left, err = g.ReplayInFrom(ctx, w, rec.Base, rec.Onto, time.Now())
			} else {
				commit, left, err = g.ContinueReplay(ctx, w, time.Now())
			}
			if err != nil || commit == "" || len(left) != 0 {
				t.Fatalf("finish replay: %s %v %v", commit, left, err)
			}
			if got := git(t, "-C", w.Path, "rev-parse", ref, "HEAD^", "HEAD^^"); got != commit+"\n"+stop+"\n"+rec.Onto {
				t.Fatalf("replayed history: %s", got)
			}
			if got := git(t, "-C", w.Path, "show", "HEAD:README"); got != "resolved" {
				t.Fatalf("resolution: %s", got)
			}
		})
	}
}

func TestReplayWithNoPicksSettlesAfterMovingTheBranch(t *testing.T) {
	for _, attached := range []bool{true, false} {
		f, w, base := replayWorkspace(t)
		ctx := t.Context()
		f.advance(t, "next")
		onto, err := f.provider.Fetch(ctx, "upstream", "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.provider.saveReplayRecord(ctx, w, ReplayRecord{Branch: w.Branch, Head: base, Onto: onto}); err != nil {
			t.Fatal(err)
		}
		git(t, "-C", w.Path, "checkout", "--detach", "-q", onto)
		git(t, "-C", w.Path, "update-ref", "refs/heads/"+w.Branch, onto, base)
		if attached {
			git(t, "-C", w.Path, "symbolic-ref", "HEAD", "refs/heads/"+w.Branch)
		}
		if _, _, active, err := f.project().Replaying(ctx, w); err != nil || active {
			t.Fatalf("attached %t, replay still active %t: %v", attached, active, err)
		}
		if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != "refs/heads/"+w.Branch {
			t.Fatal(got)
		}
		if got := git(t, "-C", w.Path, "rev-parse", "HEAD"); got != onto {
			t.Fatal(got)
		}
		if _, err := os.Stat(git(t, "-C", w.Path, "rev-parse", "--git-path", replayRecordFile)); !os.IsNotExist(err) {
			t.Fatalf("replay record after settlement: %v", err)
		}
	}
}
