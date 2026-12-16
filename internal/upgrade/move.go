package upgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kpenfound/osmia/internal/workspace"
)

func (m *manifest) copyMove(wt repository, work, head, dst, prefix string, t tree, replay replayState) error {
	replaying := replay.detached || replay.osmia.Head != ""
	path := filepath.Join(wt.dir, workspace.MoveFile)
	info, err := os.Lstat(path)
	if pending := t.move; pending != nil {
		if replaying || m.Refs["refs/heads/"+t.branch] != head {
			return fmt.Errorf("HEAD must be attached to %s at the source or target of the move", t.branch)
		}
		if !pending.OutcomeRecorded && pending.To != "" && errors.Is(err, os.ErrNotExist) {
			if head != pending.To || pending.Untouched {
				return nil
			}
			return errors.New("the branch is at the move target without a recorded outcome. Restore the branch, index and files to their state before the move")
		}
		if !pending.OutcomeRecorded || pending.From == "" || pending.To == "" {
			return errors.New("cannot verify the move without the original commits and recorded operation outcome")
		}
	}
	var move workspace.MoveRecord
	var data []byte
	switch {
	case errors.Is(err, os.ErrNotExist):
		if replaying {
			return nil
		}
	case err != nil:
		return err
	default:
		if !info.Mode().IsRegular() || replaying {
			return errors.New("unexpected move record")
		}
		data, err = os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &move); err != nil {
			return err
		}
	}
	var confirmed bool
	if data == nil || t.move != nil {
		var expected workspace.MoveRecord
		expected, confirmed, err = wt.lastMove(t, head)
		if err != nil || expected.From == "" {
			return err
		}
		if data != nil && (move.Branch != expected.Branch || move.Operation != expected.Operation || move.From != expected.From || move.To != expected.To) {
			return errors.New("move record disagrees with the pending operation")
		}
		if data == nil || head == expected.To {
			move, data = expected, nil
		}
	}
	step, err := move.NextStep(t.branch, head, wt.dir, func(env []string, args ...string) (string, error) {
		return wt.runEnv("", env, append([]string{"--git-dir=" + wt.dir, "--work-tree=" + work}, args...)...)
	})
	if err != nil {
		return err
	}
	if data == nil {
		if step == workspace.MoveBranch || head == move.From {
			return nil
		}
		if !confirmed {
			return fmt.Errorf("cannot verify a possible interrupted move of %s from %s to %s without its reflog entry", t.branch, move.From, head)
		}
		data, err = json.Marshal(move)
		if err != nil {
			return err
		}
	}
	if step == workspace.UpdateIndex {
		index, err := os.ReadFile(filepath.Join(wt.dir, workspace.MoveIndex))
		if err != nil {
			return err
		}
		if err := m.write(dst, filepath.Join(prefix, workspace.MoveIndex), index); err != nil {
			return err
		}
	}
	for _, id := range []string{move.From, move.To} {
		if err := m.object(id, "commit"); err != nil {
			return err
		}
		m.Refs["refs/osmia/keep/"+id] = id
	}
	return m.write(dst, filepath.Join(prefix, workspace.MoveFile), data)
}

func (wt repository) lastMove(t tree, head string) (workspace.MoveRecord, bool, error) {
	move := workspace.MoveRecord{To: head, Branch: t.branch, BranchFirst: true, Operation: "checkout-move"}
	branchLog, err := wt.git("rev-parse", "--path-format=absolute", "--git-path", "logs/refs/heads/"+t.branch)
	if err != nil {
		return move, false, err
	}
	var unavailable error
	for _, path := range []string{filepath.Join(wt.dir, "logs", "HEAD"), branchLog} {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			unavailable = err
			continue
		}
		log := strings.TrimSuffix(string(data), "\n")
		line := log[strings.LastIndexByte(log, '\n')+1:]
		entry, message, _ := strings.Cut(line, "\t")
		fields := strings.Fields(entry)
		matchesSource := t.move != nil && len(fields) > 0 && fields[0] == t.move.From
		matchesTarget := t.move != nil && len(fields) > 1 && fields[1] == t.move.To
		if message != "osmia: rebase" && !matchesSource && !matchesTarget {
			continue
		}
		if len(fields) < 2 {
			unavailable = fmt.Errorf("incomplete move reflog entry for %s", t.branch)
			continue
		}
		if fields[1] != head || move.From != "" && move.From != fields[0] {
			return move, false, fmt.Errorf("inconsistent move reflog entry for %s", t.branch)
		}
		move.From = fields[0]
	}
	if pending := t.move; pending != nil {
		if move.From != "" && (move.From != pending.From || head != pending.To) {
			return move, false, fmt.Errorf("reflog for %s disagrees with the pending move", t.branch)
		}
		move.From, move.To = pending.From, pending.To
		move.Operation, move.Once = pending.Operation, true
		move.BranchFirst = head == pending.To
		return move, true, unavailable
	}
	if move.From != "" {
		return move, true, nil
	}
	if t.publishing && t.head != head {
		move.From = t.head
	}
	return move, false, unavailable
}
