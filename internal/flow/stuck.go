package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

func (f *Factory) registerStuck() {
	c := f.Core
	c.On(machine.RunRetry, func(tx *store.Tx, in core.Entered) error {
		r := tx.Reader()
		turns, err := r.TurnsOn(in.Subject.ID)
		if err != nil {
			return err
		}
		operations, err := r.OperationsOn(in.Subject.ID)
		if err != nil {
			return err
		}
		var turn *store.Turn
		var operation *store.Operation
		for i := range turns {
			if turns[i].State == store.TurnFailed {
				turn = &turns[i]
			}
		}
		for i := range operations {
			if operations[i].State == store.OperationFailed {
				operation = &operations[i]
			}
		}
		switch {
		case operation != nil && (turn == nil || operation.Ended.After(turn.Ended)):
			_, err = tx.StartOperation(store.Operation{ID: core.NewID("o"), Subject: operation.Subject, Project: operation.Project, Workgroup: operation.Workgroup, Workstream: operation.Workstream, Action: operation.Action, Input: operation.Input})
		case turn != nil:
			_, err = f.Queue(tx, in.Subject, turn.Type, turn.Role, turn.Thread, firstNonEmpty(in.Note, turn.Note), turn.Cause)
		default:
			return &core.Refused{Reason: "nothing of this subject failed, so there is nothing to retry; move it instead"}
		}
		return err
	})

	pending := func(what string) core.Effect {
		return func(*store.Tx, core.Entered) error {
			return &core.Refused{Reason: what + " is not available in this build"}
		}
	}
	for entry, what := range map[machine.Entry]string{
		machine.RunRerunChecks:    "rerunning the pull request's checks",
		machine.RunRaiseBudget:    "raising a budget",
		machine.RunPause:          "pausing from a decision",
		machine.RunOpenFlakeFix:   "opening a flake-fix workstream",
		machine.RunDeclineFlake:   "declining a flake",
		machine.RunLand:           "landing on the base branch",
		machine.EnterReviseDraft:  "a revision",
		machine.EnterReviseDebate: "a revision",
		machine.EnterPropose:      "a revision",
		machine.EnterApply:        "a revision",
		machine.EnterWithdraw:     "a revision",
		machine.EnterRebase:       "a scheduled rebase",
		machine.EnterResolve:      "a scheduled rebase",
		machine.EnterReviewRebase: "a scheduled rebase",
		machine.EnterRebased:      "a scheduled rebase",
		machine.EnterSatisfied:    "a dependency edge",
	} {
		c.On(entry, pending(what))
	}
	c.Require(machine.PlanOnly, func(*store.Reader, store.Subject) (bool, string, error) {
		return false, "revisions are not available in this build", nil
	})
}

// Sweep removes the files of workstreams, workgroups and turns the store no
// longer holds: stored bodies, feature and unit workspaces, and views. In a
// project's workspace directory it removes only directories named for a
// workstream or a unit, so the scratch directories of a running Git
// operation stay. It
// runs at start and after deletions, so a crash between a deletion and its
// cleanup leaves nothing behind for long.
func (f *Factory) Sweep(ctx context.Context) error {
	known := map[string]bool{}
	running := map[string]bool{}
	var projects []store.Subject
	err := f.Store.View(ctx, func(r *store.Reader) error {
		all, err := r.All()
		if err != nil {
			return err
		}
		for _, s := range all {
			known[s.ID] = true
			if s.Kind == string(machine.Project) {
				projects = append(projects, s)
			}
		}
		turns, err := r.ActiveTurns()
		for _, turn := range turns {
			running[turn.ID] = true
		}
		return err
	})
	if err != nil {
		return err
	}
	var failures []error
	remove := func(dir string, keep func(name string) bool, removed func(name string)) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if keep(entry.Name()) {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				failures = append(failures, err)
				continue
			}
			if removed != nil {
				removed(entry.Name())
			}
		}
	}
	remove(filepath.Join(f.Root, "blobs"), func(name string) bool { return known[name] }, nil)
	remove(filepath.Join(f.Root, "views"), func(name string) bool { return running[name] }, nil)
	for _, p := range projects {
		data, err := decode[ProjectData](p)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		git := f.Git(p.ID, data)
		pruned := false
		remove(git.Directory, func(name string) bool {
			return known[name] || !(strings.HasPrefix(name, "w_") || strings.HasPrefix(name, "u_"))
		}, func(string) { pruned = true })
		if pruned {
			if err := git.Prune(ctx); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}
