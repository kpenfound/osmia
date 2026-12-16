package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	gitvcs "github.com/kpenfound/agentcore/vcs/git"
)

// UnmergedPaths returns the paths with unmerged stages in the worktree index.
func UnmergedPaths(git func(...string) (string, error)) ([]string, error) {
	index, err := git("ls-files", "--unmerged", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for entry := range strings.SplitSeq(index, "\x00") {
		if entry == "" {
			continue
		}
		_, path, ok := strings.Cut(entry, "\t")
		if !ok || path == "" {
			return nil, fmt.Errorf("invalid unmerged index entry %q", entry)
		}
		paths = append(paths, path)
	}
	return slices.Compact(paths), nil
}

// RecordConflicts keeps the paths of this pick even after its index entries
// have been staged. A later pick has its own set of conflicts.
func (r *ReplayRecord) RecordConflicts(pick string, core, unmerged []string) error {
	paths := slices.Concat(core, unmerged)
	if r.Pick == "" || r.Pick == pick {
		paths = append(paths, r.Conflicts...)
	}
	if len(paths) == 0 {
		return errors.New("no conflict paths for CHERRY_PICK_HEAD")
	}
	slices.Sort(paths)
	r.Pick, r.Conflicts = pick, slices.Compact(paths)
	return nil
}

func (g *Git) nextPick(ctx context.Context, w Worktree, rec *ReplayRecord) (string, error) {
	status, err := g.replayer().ReplayStatus(ctx, w)
	if err != nil {
		return "", err
	}
	if status.InProgress && rec.Attach != "" {
		return "", errors.New("replay attachment conflicts with an active replay")
	}
	var next string
	for _, c := range status.Commits {
		if c.Replayed == "" {
			next = c.Original
			break
		}
	}
	if next == "" {
		rec.Pick, rec.Conflicts = "", nil
		return "", nil
	}
	pick, err := g.runIn(ctx, w.Path, nil, "rev-parse", "--verify", "--quiet", "CHERRY_PICK_HEAD")
	if exitCode(err, 1) {
		rec.Pick, rec.Conflicts = "", nil
		return next, nil
	}
	if err != nil {
		return "", err
	}
	if pick != next {
		return "", fmt.Errorf("CHERRY_PICK_HEAD is %s, expected %s", pick, next)
	}
	unmerged, err := UnmergedPaths(func(args ...string) (string, error) {
		return g.runInRaw(ctx, w.Path, nil, args...)
	})
	if err != nil {
		return "", err
	}
	previous := *rec
	if err := rec.RecordConflicts(pick, status.Conflicts, unmerged); err != nil {
		return "", err
	}
	if previous.Pick != pick || !slices.Equal(previous.Conflicts, rec.Conflicts) {
		return next, g.saveReplayRecord(ctx, w, *rec)
	}
	return next, nil
}

// PendingReplay returns the recorded replay and its current conflicts without
// advancing the replay or changing the worktree. It returns nil for a fresh start.
func (g *Git) PendingReplay(ctx context.Context, w Worktree) (*ReplayRecord, error) {
	rec, err := g.loadReplayRecord(ctx, w)
	if err != nil || rec == nil {
		return nil, err
	}
	_, err = g.nextPick(ctx, w, rec)
	return rec, err
}

// CheckDetached verifies the branch before attaching a replay's detached HEAD.
// A branch already moved from its original head must share the replay's stop.
func (r ReplayRecord) CheckDetached(head, branchTip, coreTip string, git func(...string) (string, error)) error {
	if branchTip != r.Head && branchTip != head {
		return fmt.Errorf("branch %s at %s does not match the original head %s or detached HEAD %s", r.Branch, branchTip, r.Head, head)
	}
	if coreTip != "" {
		if r.Attach != "" || branchTip != r.Head && head != coreTip {
			return fmt.Errorf("branch %s disagrees with the active replay at %s", r.Branch, coreTip)
		}
		return nil
	}
	if branchTip == r.Head && head == r.Onto && r.Attach == "" {
		return nil
	}
	return r.CheckCandidate(head, git)
}

// CheckCandidate verifies a completed replay against its intended attachment
// or, when none was recorded, the ordered originals of its picks.
func (r ReplayRecord) CheckCandidate(head string, git func(...string) (string, error)) error {
	if r.Attach != "" && head != r.Attach {
		return fmt.Errorf("HEAD at %s does not match replay attachment %s", head, r.Attach)
	}
	dir, err := git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	for _, name := range []string{gitvcs.StateFile, "CHERRY_PICK_HEAD"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return fmt.Errorf("unfinished replay with %s", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	unmerged, err := git("ls-files", "--unmerged")
	if err != nil {
		return err
	}
	if unmerged != "" {
		return errors.New("unfinished replay with unmerged files")
	}
	if r.Attach != "" {
		return nil
	}
	if _, err := git("merge-base", "--is-ancestor", r.Onto, head); err != nil {
		return fmt.Errorf("cannot verify replay onto %s: %w", r.Onto, err)
	}
	base := r.Base
	if base == "" {
		base, err = git("merge-base", r.Onto, r.Head)
		if err != nil {
			return err
		}
	}
	picks := func(from, to string) (string, error) {
		return git("log", "--reverse", "--topo-order", "--no-show-signature", "--date=raw", "--format=format:author %an <%ae> %ad%n%B%x00", from+".."+to)
	}
	want, err := picks(base, r.Head)
	if err != nil {
		return err
	}
	got, err := picks(r.Onto, head)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("cannot verify replay after %d of %d picks: expected the original authors, dates and messages in order", strings.Count(got, "\x00"), strings.Count(want, "\x00"))
	}
	return nil
}
