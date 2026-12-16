package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
