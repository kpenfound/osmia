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
	path := filepath.Join(wt.dir, workspace.MoveFile)
	info, err := os.Lstat(path)
	var move workspace.MoveRecord
	var data []byte
	var confirmed bool
	switch {
	case errors.Is(err, os.ErrNotExist):
		if replay.detached || replay.osmia.Head != "" {
			return nil
		}
		move, confirmed, err = wt.lastMove(t, head)
		if err != nil || move.From == "" {
			return err
		}
	case err != nil:
		return err
	default:
		if !info.Mode().IsRegular() || replay.detached || replay.osmia.Head != "" {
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
	step, err := move.NextStep(t.branch, head, wt.dir, func(env []string, args ...string) (string, error) {
		return wt.runEnv("", env, append([]string{"--git-dir=" + wt.dir, "--work-tree=" + work}, args...)...)
	})
	if err != nil {
		return err
	}
	if data == nil {
		if step == workspace.MoveBranch {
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
		if message != "osmia: rebase" {
			continue
		}
		fields := strings.Fields(entry)
		if len(fields) < 2 {
			unavailable = fmt.Errorf("incomplete move reflog entry for %s", t.branch)
			continue
		}
		if fields[1] != head || move.From != "" && move.From != fields[0] {
			return move, false, fmt.Errorf("inconsistent move reflog entry for %s", t.branch)
		}
		move.From = fields[0]
	}
	if move.From != "" {
		return move, true, nil
	}
	if t.publishing && t.head != head {
		move.From = t.head
	}
	return move, false, unavailable
}
