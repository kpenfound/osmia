package upgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	coregit "github.com/kpenfound/agentcore/vcs/git"
	"github.com/kpenfound/osmia/internal/workspace"
)

type source struct {
	Admin   string
	Index   string
	Records map[string]string
}

var records = []string{"HEAD", "CHERRY_PICK_HEAD", "osmia-replay.json", coregit.StateFile, workspace.MoveFile, workspace.MoveIndex, workspace.CompletedMoveFile}

func readSource(admin string) (*source, error) {
	index, err := os.ReadFile(filepath.Join(admin, "index"))
	if err != nil {
		return nil, err
	}
	s := &source{Admin: admin, Index: hash(index), Records: map[string]string{}}
	for _, name := range records {
		data, err := os.ReadFile(filepath.Join(admin, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		s.Records[name] = hash(data)
	}
	return s, nil
}

func (m *manifest) preparedSource(name string) *source {
	prefix := filepath.Join("worktrees", name)
	s := &source{Index: m.Files[filepath.Join(prefix, "index")], Records: map[string]string{}}
	for _, file := range records {
		s.Records[file] = m.Files[filepath.Join(prefix, file)]
	}
	return s
}

func (s *source) compare(got *source) error {
	for _, name := range records {
		if got.Records[name] != s.Records[name] {
			return fmt.Errorf("%s changed at %s", name, got.Admin)
		}
	}
	if got.Index != s.Index {
		return errIndexChanged
	}
	return nil
}

func (m *manifest) reconcile(ctx context.Context, target, dir string, work needs) error {
	var changed error
	for name, l := range m.Trees {
		t, live := work.trees[name]
		if !live || l.Outgoing == nil {
			continue
		}
		outgoing, err := l.checkOutgoing(ctx, target, dir, name, m.preparedSource(name))
		if err != nil {
			return &workError{t.owner, fmt.Errorf("workspace %s: %w", name, err)}
		}
		if outgoing != nil {
			t.recoverFrom = outgoing
			work.trees[name] = t
			changed = errIndexChanged
		}
	}
	return changed
}

func (l link) checkOutgoing(ctx context.Context, target, dir, name string, prepared *source) (*source, error) {
	data, err := os.ReadFile(filepath.Join(dir, name, ".git"))
	if err != nil {
		return nil, err
	}
	if string(data) != managedLink(target, name) {
		if string(data) != l.Original {
			return nil, errors.New("workspace link changed")
		}
		return nil, nil
	}
	admin := l.Outgoing.Admin
	if _, err := os.Lstat(filepath.Join(admin, "index.lock")); err == nil {
		return nil, fmt.Errorf("unfinished index write at %s, retry when the write has finished", admin)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := l.checkHead(repository{ctx: ctx, dir: admin}); err != nil {
		return nil, err
	}
	outgoing, err := readSource(admin)
	if err != nil {
		return nil, err
	}
	if err := l.Outgoing.compare(outgoing); !errors.Is(err, errIndexChanged) {
		return nil, err
	}
	live, err := readSource(filepath.Join(target, "worktrees", name))
	if err != nil {
		return nil, err
	}
	if live.Index == outgoing.Index {
		return nil, nil
	}
	if live.Index != prepared.Index || l.Outgoing.Index != prepared.Index {
		return nil, fmt.Errorf("indexes changed on both sides of the switch at %s and %s", admin, live.Admin)
	}
	if err := prepared.compare(live); err != nil {
		return nil, err
	}
	return outgoing, nil
}
