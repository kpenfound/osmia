package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func completedReplay(t *testing.T) (fixture, Worktree, ReplayRecord, vcs.Replay) {
	t.Helper()
	ctx := t.Context()
	f, w, base := replayWorkspace(t)
	base = f.commitFiles(t, w, base, map[string]string{"dependency": "already integrated\n"})
	head := f.commitFiles(t, w, base, map[string]string{"feature": "first pick\n"})
	f.advance(t, "next")
	onto, err := f.provider.Fetch(ctx, "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	rec := ReplayRecord{Branch: w.Branch, Head: head, Base: base, Onto: onto}
	if err := f.provider.saveReplayRecord(ctx, w, rec); err != nil {
		t.Fatal(err)
	}
	r, err := f.provider.replayer().Replay(ctx, w, vcs.ReplayRequest{OldBase: base, Head: head, Onto: onto})
	if err != nil || r.Candidate == "" {
		t.Fatalf("clean replay: %+v %v", r, err)
	}
	return f, w, rec, r
}

func TestReplayRecordsTheCandidateBeforeMovingTheBranch(t *testing.T) {
	ctx := t.Context()
	f, w, rec, r := completedReplay(t)
	ref := "refs/heads/" + w.Branch
	lock := filepath.Join(f.provider.Repository, ref+".lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.provider.settleReplay(ctx, w, rec, r); err == nil {
		t.Fatal("moved the locked branch")
	}
	if got := git(t, "-C", w.Path, "rev-parse", ref); got != rec.Head {
		t.Fatalf("branch moved to %s", got)
	}
	saved, err := f.provider.loadReplayRecord(ctx, w)
	if err != nil || saved == nil || saved.Attach != r.Candidate {
		t.Fatalf("intended attachment: %+v %v", saved, err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if _, _, active, err := f.project().Replaying(ctx, w); err != nil || active {
		t.Fatalf("resume before branch move: active %t, %v", active, err)
	}
	if got := git(t, "-C", w.Path, "rev-parse", ref); got != r.Candidate {
		t.Fatalf("branch at %s, want %s", got, r.Candidate)
	}
}

func TestReplaySettlesAfterTheBranchMovedToTheCandidate(t *testing.T) {
	for _, stop := range []string{"recorded", "without attachment record"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f, w, rec, r := completedReplay(t)
			ref := "refs/heads/" + w.Branch
			if stop == "recorded" {
				lock := git(t, "-C", w.Path, "rev-parse", "--git-path", "HEAD") + ".lock"
				if err := os.WriteFile(lock, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if _, _, err := f.provider.settleReplay(ctx, w, rec, r); err == nil {
					t.Fatal("attached HEAD despite lock")
				}
				if err := os.Remove(lock); err != nil {
					t.Fatal(err)
				}
				saved, err := f.provider.loadReplayRecord(ctx, w)
				if err != nil || saved == nil || saved.Attach != r.Candidate {
					t.Fatalf("intended attachment: %+v %v", saved, err)
				}
			} else {
				git(t, "-C", w.Path, "update-ref", ref, r.Candidate, rec.Head)
			}
			if got := git(t, "-C", w.Path, "rev-parse", ref); got != r.Candidate {
				t.Fatalf("branch at %s, want %s", got, r.Candidate)
			}
			if got := git(t, "-C", w.Path, "branch", "--show-current"); got != "" {
				t.Fatalf("already attached to %s", got)
			}
			if err := os.WriteFile(filepath.Join(f.provider.Repository, ref+".lock"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			got, conflicts, err := f.project().ContinueReplay(ctx, w, time.Now())
			if err != nil || got != r.Candidate || len(conflicts) != 0 {
				t.Fatalf("resume at %s: %s %v %v", r.Candidate, got, conflicts, err)
			}
			if got := git(t, "-C", w.Path, "symbolic-ref", "HEAD"); got != ref {
				t.Fatal(got)
			}
			if _, err := os.Stat(git(t, "-C", w.Path, "rev-parse", "--git-path", replayRecordFile)); !os.IsNotExist(err) {
				t.Fatalf("replay record after settlement: %v", err)
			}
		})
	}
}

func TestReplayRefusesAnUnverifiedCandidateWithoutChangingTheWorktree(t *testing.T) {
	for _, problem := range []string{"missing pick", "extra pick", "author", "date", "message", "unrelated", "different branch tip", "wrong attachment", "cherry-pick", "unmerged"} {
		t.Run(problem, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f, w, rec, _ := completedReplay(t)
			ref := "refs/heads/" + w.Branch
			path := git(t, "-C", w.Path, "rev-parse", "--git-path", replayRecordFile)
			switch problem {
			case "missing pick":
				git(t, "-C", w.Path, "checkout", "--detach", "-q", rec.Onto)
			case "extra pick":
				git(t, "-C", w.Path, "commit", "--allow-empty", "-qm", "extra")
			case "author":
				git(t, "-C", w.Path, "commit", "--amend", "--no-edit", "--author=Other <other@example.test>")
			case "date":
				git(t, "-C", w.Path, "commit", "--amend", "--no-edit", "--date=2001-02-03T04:05:06+02:00")
			case "message":
				git(t, "-C", w.Path, "commit", "--amend", "-qm", "different message")
			case "unrelated":
				git(t, "-C", w.Path, "checkout", "--detach", "-q", rec.Head+"^")
			case "wrong attachment":
				rec.Attach = rec.Onto
				if err := f.provider.saveReplayRecord(ctx, w, rec); err != nil {
					t.Fatal(err)
				}
			case "cherry-pick":
				git(t, "-C", w.Path, "update-ref", "CHERRY_PICK_HEAD", rec.Head)
			case "unmerged":
				blob := git(t, "-C", w.Path, "rev-parse", "HEAD:README")
				entry := strings.NewReader("100644 " + blob + " 2\tconflict\n")
				if _, err := f.provider.runInput(ctx, w.Path, nil, entry, "update-index", "--index-info"); err != nil {
					t.Fatal(err)
				}
			}
			tip := "HEAD"
			if problem == "different branch tip" {
				tip = rec.Onto
			}
			git(t, "-C", w.Path, "update-ref", ref, tip, rec.Head)
			writeFiles(t, w.Path, map[string]string{"README": "pending\n"})
			refs := git(t, "-C", w.Path, "rev-parse", "HEAD", ref)
			index := git(t, "-C", w.Path, "ls-files", "--stage")
			record := readFile(t, path)
			if _, _, _, err := f.project().Replaying(ctx, w); err == nil {
				t.Fatal("accepted unverified candidate")
			}
			if got := git(t, "-C", w.Path, "branch", "--show-current"); got != "" {
				t.Fatalf("attached to %s", got)
			}
			if got := git(t, "-C", w.Path, "rev-parse", "HEAD", ref); got != refs {
				t.Fatalf("refs changed from %s to %s", refs, got)
			}
			if git(t, "-C", w.Path, "ls-files", "--stage") != index || readFile(t, path) != record || readFile(t, filepath.Join(w.Path, "README")) != "pending\n" {
				t.Fatal("refused replay changed the index, record or pending edit")
			}
		})
	}
}
