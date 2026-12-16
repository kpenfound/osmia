package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kpenfound/agentcore/vcs"
	gitvcs "github.com/kpenfound/agentcore/vcs/git"
)

// CheckReplayStart checks that agentcore can detach the worktree without
// carrying tracked changes into a replay. The index is read without refreshing it.
func CheckReplayStart(work string, git func(...string) (string, error)) error {
	changes, err := git("--no-optional-locks", "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return fmt.Errorf("check tracked changes in %s: %w", work, err)
	}
	if changes != "" {
		return fmt.Errorf("workspace %s has changes to tracked files before replay:\n%s\nSave the staged and unstaged changes separately, then restore these paths to HEAD before retrying", work, changes)
	}
	return nil
}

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

// ReplayProgress is the state agentcore saves between picks in core-replay.json.
type ReplayProgress struct {
	Request                      vcs.ReplayRequest
	Commits, Replayed, Conflicts []string
	Tip, Restore                 string
}

// ParseReplayProgress reads an active replay with at least one outstanding pick.
func ParseReplayProgress(data []byte) (ReplayProgress, error) {
	var p ReplayProgress
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	if p.Tip == "" || p.Restore == "" || p.Request.Head == "" || p.Request.OldBase == "" || p.Request.Onto == "" || len(p.Replayed) >= len(p.Commits) {
		return p, errors.New("incomplete core replay record")
	}
	return p, nil
}

type replayCommit struct {
	id, parents, identity string
}

func replayHistory(git func(...string) (string, error), from, to string) ([]replayCommit, error) {
	log, err := git("log", "--reverse", "--topo-order", "--no-show-signature", "--date=raw", "--format=format:%H%n%P%nauthor %an <%ae> %ad%n%B%x00", "--end-of-options", from+".."+to, "--")
	if err != nil || log == "" {
		return nil, err
	}
	var commits []replayCommit
	for entry := range strings.SplitSeq(strings.TrimSuffix(log, "\x00"), "\x00\n") {
		id, rest, _ := strings.Cut(entry, "\n")
		parents, identity, _ := strings.Cut(rest, "\n")
		commits = append(commits, replayCommit{id, parents, identity})
	}
	return commits, nil
}

func (r ReplayRecord) boundary(git func(...string) (string, error)) (string, error) {
	if r.Base != "" {
		return r.Base, nil
	}
	return git("merge-base", r.Onto, r.Head)
}

// CheckProgress verifies the saved picks and any pick committed before its
// progress was saved. A resolution may change the tree of a replayed commit.
func (r ReplayRecord) CheckProgress(p ReplayProgress, head, pick string, unmerged []string, git func(...string) (string, error)) error {
	if pick == "" && (len(unmerged) != 0 || len(p.Conflicts) > 0 && head == p.Tip) {
		return errors.New("missing CHERRY_PICK_HEAD for unresolved replay")
	}
	if p.Tip == "" {
		if pick != "" {
			return fmt.Errorf("missing %s for CHERRY_PICK_HEAD", gitvcs.StateFile)
		}
		return nil
	}
	if r.Head == "" {
		return errors.New("missing osmia-replay.json for active replay")
	}
	base, err := r.boundary(git)
	if err != nil {
		return err
	}
	if r.Attach != "" || r.Head != p.Request.Head || r.Onto != p.Request.Onto || base != p.Request.OldBase {
		return errors.New("core-replay.json request disagrees with osmia-replay.json")
	}
	originals, err := replayHistory(git, base, r.Head)
	if err != nil {
		return err
	}
	if len(originals) != len(p.Commits) {
		return errors.New("core-replay.json does not list the commits to replay")
	}
	for i, c := range originals {
		if c.id != p.Commits[i] {
			return fmt.Errorf("core-replay.json pick %d is %s, expected %s", i+1, p.Commits[i], c.id)
		}
	}
	if pick != "" {
		if pick != p.Commits[len(p.Replayed)] || head != p.Tip {
			return errors.New("CHERRY_PICK_HEAD or HEAD disagrees with core-replay.json")
		}
		for _, path := range unmerged {
			if len(p.Conflicts) != 0 && !slices.Contains(p.Conflicts, path) {
				return fmt.Errorf("unmerged path %q disagrees with core-replay.json", path)
			}
		}
	}
	return p.checkPicks(head, originals, git)
}

func (p ReplayProgress) checkPicks(head string, originals []replayCommit, git func(...string) (string, error)) error {
	tip := p.Request.Onto
	if n := len(p.Replayed); n > 0 {
		tip = p.Replayed[n-1]
	}
	if tip != p.Tip {
		return fmt.Errorf("core-replay.json tip is %s, expected %s after %d picks", p.Tip, tip, len(p.Replayed))
	}
	expected := p.Replayed
	if head != p.Tip {
		expected = append(expected, head)
	}
	history, err := replayHistory(git, p.Request.Onto, head)
	if err != nil {
		return err
	}
	parent := p.Request.Onto
	for i, id := range expected {
		if i >= len(history) || history[i].id != id || history[i].parents != parent {
			return fmt.Errorf("core-replay.json pick %d: expected %s with only parent %s in HEAD's history", i+1, id, parent)
		}
		if history[i].identity != originals[i].identity {
			return fmt.Errorf("core-replay.json pick %d: %s does not match the author, date and message of %s", i+1, id, originals[i].id)
		}
		parent = id
	}
	return nil
}

func readReplayProgress(dir string) (ReplayProgress, error) {
	path := filepath.Join(dir, gitvcs.StateFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ReplayProgress{}, nil
	}
	if err != nil {
		return ReplayProgress{}, err
	}
	p, err := ParseReplayProgress(data)
	if err != nil {
		return p, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

func (g *Git) nextPick(ctx context.Context, w Worktree, rec *ReplayRecord) (string, error) {
	git := func(args ...string) (string, error) { return g.runIn(ctx, w.Path, nil, args...) }
	dir, err := git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	p, err := readReplayProgress(dir)
	if err != nil {
		return "", fmt.Errorf("workspace %s: %w", w.Path, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "CHERRY_PICK_HEAD"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	pick := strings.TrimSpace(string(data))
	if err == nil && pick == "" {
		return "", fmt.Errorf("workspace %s: empty CHERRY_PICK_HEAD", w.Path)
	}
	head, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	unmerged, err := UnmergedPaths(git)
	if err != nil {
		return "", err
	}
	if err := rec.CheckProgress(p, head, pick, unmerged, git); err != nil {
		return "", fmt.Errorf("workspace %s: %w", w.Path, err)
	}
	var next string
	if p.Tip != "" {
		next = p.Commits[len(p.Replayed)]
	}
	if pick == "" {
		rec.Pick, rec.Conflicts = "", nil
		return next, nil
	}
	previous := *rec
	if err := rec.RecordConflicts(pick, p.Conflicts, unmerged); err != nil {
		return "", fmt.Errorf("workspace %s: %w", w.Path, err)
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
func (r ReplayRecord) CheckDetached(head, branchTip string, inProgress bool, git func(...string) (string, error)) error {
	if branchTip != r.Head && branchTip != head {
		return fmt.Errorf("branch %s at %s does not match the original head %s or detached HEAD %s", r.Branch, branchTip, r.Head, head)
	}
	if inProgress {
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
	base, err := r.boundary(git)
	if err != nil {
		return err
	}
	want, err := replayHistory(git, base, r.Head)
	if err != nil {
		return err
	}
	got, err := replayHistory(git, r.Onto, head)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(got, want, func(a, b replayCommit) bool { return a.identity == b.identity }) {
		return fmt.Errorf("cannot verify replay after %d of %d picks: expected the original authors, dates and messages in order", len(got), len(want))
	}
	return nil
}
