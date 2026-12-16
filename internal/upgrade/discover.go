package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

type workError struct {
	workstream string
	cause      error
}

func (e *workError) Unwrap() error { return e.cause }

func (e *workError) Error() string { return fmt.Sprintf("workstream %s: %v", e.workstream, e.cause) }

type tree struct {
	owner, branch string
	admin         string
	recoverFrom   *source
	head          string
	publishing    bool
	move          *flow.GitMove
	prior         link
	required      bool
	started       bool
	commits       []string
	conflict      *flow.RebaseData
}

func (t tree) recordedTip(oid string) bool {
	return oid != "" && slices.Contains(t.commits, oid)
}

type needs struct {
	commits map[string]string
	trees   map[string]tree
}

func (n *needs) keep(ws string, ids ...string) {
	for _, id := range ids {
		if id != "" {
			n.commits[id] = ws
		}
	}
}

func discover(ctx context.Context, f *flow.Factory, id string) (needs, error) {
	n := needs{map[string]string{}, map[string]tree{}}
	err := f.Store.View(ctx, func(r *store.Reader) error {
		streams, err := r.ByKind(string(machine.Workstream))
		if err != nil {
			return err
		}
		for _, s := range streams {
			if f.Core.Table.IsTerminal(machine.Workstream, machine.State(s.State)) {
				continue
			}
			data, err := flow.Workstream(s)
			if err != nil {
				return err
			}
			if data.Seal != nil {
				n.keep(s.ID, data.Seal.References[id])
			}
			if s.Project != id {
				continue
			}
			if err := n.stream(f, r, s, data); err != nil {
				return &workError{s.ID, err}
			}
		}
		ops, err := r.ActiveOperations()
		if err != nil {
			return err
		}
		for _, op := range ops {
			if op.Project == id && op.Action == "publish" {
				if t, ok := n.trees[op.Workstream]; ok {
					t.publishing = true
					n.trees[op.Workstream] = t
				}
			}
			if op.Project == id && op.Action == "watch-checks" {
				var watch struct{ Commit string }
				if err := json.Unmarshal(op.Input, &watch); err != nil {
					return err
				}
				n.keep(op.Workstream, watch.Commit)
			}
		}
		return nil
	})
	return n, err
}

func (n *needs) stream(f *flow.Factory, r *store.Reader, s store.Subject, d flow.WorkstreamData) error {
	t := tree{owner: s.ID, branch: d.Branch, head: d.Head, required: d.Branch != "", commits: []string{d.Head}}
	if d.Seal != nil {
		t.commits = append(t.commits, d.Seal.Base)
	}
	n.keep(s.ID, t.commits...)
	if pr := d.PullRequest; pr != nil {
		n.keep(s.ID, pr.Pushed, pr.Reviewed, pr.Base)
	}
	if d.Review != nil {
		n.keep(s.ID, d.Review.Commit)
	}
	if d.Branch == "" && s.State == string(machine.Ratified) {
		t.branch = flow.BranchName(s)
		ops, err := r.OperationsOn(s.ID)
		if err != nil {
			return err
		}
		t.started = slices.ContainsFunc(ops, func(op store.Operation) bool {
			return op.Action == "seal" && (op.Attempts > 0 || !op.Retry.IsZero())
		})
	}
	children, err := r.SubjectsOf(s.ID)
	if err != nil {
		return err
	}
	for _, child := range children {
		if child.Kind != string(machine.Rebase) {
			continue
		}
		var rebase flow.RebaseData
		if err := child.Decode(&rebase); err != nil {
			return err
		}
		n.keep(s.ID, rebase.From, rebase.Onto, rebase.Result)
		if child.State == string(machine.Conflicted) && rebase.Result == "" {
			t.conflict = &rebase
		}
	}
	n.trees[s.ID] = t
	kind, err := f.KindOf(s)
	if err != nil {
		return err
	}
	build, err := kind.GitState(r, s.ID, t.branch)
	if err != nil {
		return err
	}
	n.keep(s.ID, build.Commits...)
	for _, w := range build.Workspaces {
		n.keep(s.ID, w.Commits...)
		n.trees[w.Name] = tree{owner: s.ID, branch: w.Branch, required: w.Required, started: w.Started, commits: w.Commits}
	}
	for _, move := range build.Moves {
		t := n.trees[move.Workspace]
		if t.owner != s.ID || t.move != nil {
			return fmt.Errorf("workspace %s: cannot identify a unique move for operation %s", move.Workspace, move.Operation)
		}
		t.move, t.required = &move, true
		n.trees[move.Workspace] = t
		n.keep(s.ID, move.From, move.To)
	}
	return nil
}

func (n needs) linkedWorktrees(common, directory string) error {
	root := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		admin := filepath.Join(root, e.Name())
		data, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if err != nil {
			return err
		}
		back := strings.TrimSpace(string(data))
		if !filepath.IsAbs(back) {
			back = filepath.Join(admin, back)
		}
		path := filepath.Dir(back)
		name := filepath.Base(path)
		t, ok := n.trees[name]
		if !ok || filepath.Dir(path) != directory && !samePath(filepath.Dir(path), directory) {
			continue
		}
		if filepath.Base(back) != ".git" || t.admin != "" {
			return &workError{t.owner, fmt.Errorf("invalid or duplicate Git backlink for workspace %s in %s", name, admin)}
		}
		t.admin, t.required = admin, true
		n.trees[name] = t
	}
	return nil
}
