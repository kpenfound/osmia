package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MoveFile holds a pending move in the worktree's Git directory.
const MoveFile = "osmia-move.json"

// MoveIndex is the index Git writes when it installs the target files.
// Renaming it into place consumes the evidence that only the files moved.
const MoveIndex = "osmia-move.index"

// CompletedMoveFile identifies the last operation that requested a one-time move.
const CompletedMoveFile = "osmia-move-completed.json"

// MoveRecord identifies a worktree update across interruptions. BranchFirst
// marks a checkout imported with the ref updated ahead of the index.
type MoveRecord struct {
	Branch       string `json:"branch"`
	From         string `json:"from"`
	To           string `json:"to"`
	Operation    string `json:"operation"`
	Once         bool   `json:"once,omitempty"`
	FilesUpdated bool   `json:"files_updated,omitempty"`
	BranchFirst  bool   `json:"branch_first,omitempty"`
}

func (m MoveRecord) verify(branch, head string) error {
	if m.Operation == "" || m.Branch == "" || m.Branch != branch || m.From == m.To {
		return errors.New("invalid move operation or branch")
	}
	for _, id := range []string{m.From, m.To} {
		if len(id) != 40 || strings.Trim(id, "0123456789abcdef") != "" {
			return fmt.Errorf("invalid move commit %q", id)
		}
	}
	if head != m.To && (head != m.From || m.BranchFirst) {
		return fmt.Errorf("HEAD is at %s, outside the recorded move from %s to %s", head, m.From, m.To)
	}
	return nil
}

func saveWorktreeRecord(path string, record any) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := json.NewEncoder(tmp).Encode(record); err != nil {
		tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Move completes any interrupted move before checking the requested source.
// Git's two-tree merge preserves independent edits to the index and files.
func (g *Git) Move(ctx context.Context, w Worktree, from, to string) error {
	_, err := g.move(ctx, w, from, to, false)
	return err
}

// MoveOnce returns the current head if this operation's move completed,
// even if another operation has since advanced the worktree.
func (g *Git) MoveOnce(ctx context.Context, w Worktree, from, to string) (string, error) {
	return g.move(ctx, w, from, to, true)
}

func readMove(path string) (*MoveRecord, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m MoveRecord
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (g *Git) move(ctx context.Context, w Worktree, from, to string, once bool) (string, error) {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return "", err
	}
	defer unlock()
	head, err := g.worktreeHead(ctx, w)
	if err != nil || head == to {
		return head, err
	}
	operation, _ := ctx.Value(operationKey{}).(string)
	path, err := g.movePath(ctx, w)
	if err != nil {
		return "", err
	}
	if once {
		if operation == "" {
			return "", errors.New("a one-time move needs an operation")
		}
		done, err := readMove(filepath.Join(filepath.Dir(path), CompletedMoveFile))
		if err != nil {
			return "", err
		}
		if done != nil && done.Operation == operation && done.Branch == w.Branch && done.From == from && done.To == to {
			return head, nil
		}
	}
	if head != from {
		return "", fmt.Errorf("workspace %s is at %s, not %s", w.Path, head, from)
	}
	if operation == "" {
		operation = fmt.Sprintf("%x", randomReplayID())
	}
	m := MoveRecord{Branch: w.Branch, From: from, To: to, Operation: operation, Once: once}
	if err := m.verify(w.Branch, head); err != nil {
		return "", err
	}
	if err := g.checkMoveBranch(ctx, w); err != nil {
		return "", err
	}
	if _, err := g.runIn(ctx, w.Path, identity, "read-tree", "--dry-run", "-u", "-m", from, to); err != nil {
		return "", err
	}
	if err := saveWorktreeRecord(path, m); err != nil {
		return "", err
	}
	return to, g.finishMove(ctx, w, path, m, head, updateFiles)
}

func (g *Git) worktreeHead(ctx context.Context, w Worktree) (string, error) {
	if err := g.reconcileMove(ctx, w); err != nil {
		return "", err
	}
	return g.runIn(ctx, w.Path, nil, "rev-parse", "--verify", "HEAD^{commit}")
}

func (g *Git) movePath(ctx context.Context, w Worktree) (string, error) {
	return g.runIn(ctx, w.Path, nil, "rev-parse", "--path-format=absolute", "--git-path", MoveFile)
}

func (g *Git) reconcileMove(ctx context.Context, w Worktree) error {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	path, err := g.movePath(ctx, w)
	if err != nil {
		return err
	}
	m, err := readMove(path)
	if err != nil {
		return fmt.Errorf("workspace %s: %w", w.Path, err)
	}
	if m == nil {
		return nil
	}
	head, err := g.runIn(ctx, w.Path, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("read HEAD in workspace %s: %w", w.Path, err)
	}
	step, err := m.NextStep(w.Branch, head, filepath.Dir(path), func(env []string, args ...string) (string, error) {
		return g.runInRaw(ctx, w.Path, env, args...)
	})
	if err != nil {
		return fmt.Errorf("workspace %s: %w", w.Path, err)
	}
	if err := g.checkMoveBranch(ctx, w); err != nil {
		return err
	}
	return g.finishMove(ctx, w, path, *m, head, step)
}

func (g *Git) checkMoveBranch(ctx context.Context, w Worktree) error {
	attached, err := g.attachedTo(ctx, w.Path, w.Branch)
	if err != nil {
		return err
	}
	if !attached {
		return fmt.Errorf("workspace %s is not on %s", w.Path, w.Branch)
	}
	return nil
}

func (g *Git) finishMove(ctx context.Context, w Worktree, path string, m MoveRecord, head string, step MoveStep) error {
	if step != MoveBranch {
		dir := filepath.Dir(path)
		index := filepath.Join(dir, MoveIndex)
		mode := "-u"
		if step == UpdateIndex {
			mode = "-i"
		}
		if _, err := g.runIn(ctx, w.Path, identity, "read-tree", mode, "-m", "--index-output="+index, m.From, m.To); err != nil {
			return fmt.Errorf("workspace %s: %w", w.Path, err)
		}
		m.FilesUpdated = true
		if err := saveWorktreeRecord(path, m); err != nil {
			return err
		}
		if err := os.Rename(index, filepath.Join(dir, "index")); err != nil {
			return err
		}
	}
	if head == m.From {
		if _, err := g.runIn(ctx, w.Path, identity, "update-ref", "-m", "osmia: rebase", "HEAD", m.To, m.From); err != nil {
			return err
		}
	}
	if m.Once {
		return os.Rename(path, filepath.Join(filepath.Dir(path), CompletedMoveFile))
	}
	return os.Remove(path)
}

// MoveStep identifies what remains of a worktree update.
type MoveStep int

const (
	// MoveBranch needs only the ref update or record cleanup.
	MoveBranch MoveStep = iota
	// UpdateIndex merges the target into the live index without touching files.
	UpdateIndex
	updateFiles
)

// NextStep checks the paths the move changes against the live index and
// the index Git produced with the files, if it still awaits installation.
func (m MoveRecord) NextStep(branch, head, dir string, git func([]string, ...string) (string, error)) (MoveStep, error) {
	if err := m.verify(branch, head); err != nil {
		return 0, err
	}
	if head == m.To && !m.BranchFirst {
		return MoveBranch, nil
	}
	var env []string
	index := filepath.Join(dir, MoveIndex)
	info, err := os.Lstat(index)
	if err == nil {
		if !info.Mode().IsRegular() {
			return 0, errors.New("invalid pending move index")
		}
		env = []string{"GIT_INDEX_FILE=" + index}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	} else if head == m.To && m.FilesUpdated {
		return MoveBranch, nil
	}
	changed, err := git(nil, "diff-tree", "-r", "--no-commit-id", "--no-renames", "--name-only", "-z", m.From, m.To, "--")
	if err != nil {
		return 0, err
	}
	paths := map[string]bool{}
	for _, path := range splitNull(changed) {
		paths[path] = true
	}
	overlap := func(env []string, args ...string) (bool, error) {
		out, err := git(env, args...)
		if err != nil {
			return false, err
		}
		for _, path := range splitNull(out) {
			if paths[path] {
				return true, nil
			}
		}
		return false, nil
	}
	diffIndex := func(env []string, id string) (bool, error) {
		return overlap(env, "diff-index", "--cached", "--no-renames", "--name-only", "-z", id, "--")
	}
	step := MoveBranch
	if env != nil {
		different, err := diffIndex(nil, m.From)
		if err != nil {
			return 0, err
		}
		if different {
			return 0, errors.New("staged edits overlap the move")
		}
		step = UpdateIndex
	}
	different, err := diffIndex(env, m.To)
	if err != nil {
		return 0, err
	}
	if different {
		if m.FilesUpdated || step == UpdateIndex {
			return 0, errors.New("staged edits overlap the move")
		}
		different, err = diffIndex(nil, m.From)
		if err != nil {
			return 0, err
		}
		if different {
			return 0, errors.New("ambiguous move: the index matches neither source nor target on the affected paths")
		}
		step = updateFiles
	}
	for _, args := range [][]string{
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", "--"},
		{"ls-files", "--others", "-z"},
	} {
		dirty, err := overlap(env, args...)
		if err != nil {
			return 0, err
		}
		if dirty {
			return 0, errors.New("pending edits overlap the move")
		}
	}
	return step, nil
}
