package runtime

import (
	"context"
	"errors"
	"os"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// Cleanup excludes local invocation throughout inspection and protected removal.
// Live verified processes receive resumable interruption; removal waits for
// their observed absence. Untracked or uncertain ownership always defers.
func (r *Runtime) Cleanup(ctx context.Context, order state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return err
	}
	defer lock.Close()
	record, err := r.Read(order)
	if err != nil {
		return err
	}
	if record.Order != order {
		return errors.New("local order ownership differs")
	}
	if record.Admission != "" || record.Phase == Running || record.Phase == Uncertain {
		return errors.New("execution or admission remains active or uncertain; reconcile before cleanup")
	}
	if err := inspectWorkspaceProcesses(record.Workspace.Directory, record.Processes); err != nil {
		return err
	}
	for _, p := range record.Processes {
		if presence := Inspect(p); presence != Gone && presence != Owned {
			return errors.New("recorded process ownership is uncertain; inspect before cleanup")
		}
	}
	var inspection workspace.Inspection
	if record.RemovalStarted {
		if _, err := os.Lstat(record.Workspace.Directory); errors.Is(err, os.ErrNotExist) {
			inspection = workspace.Inspection{Fingerprint: "removed"}
		} else if err != nil {
			return err
		}
	}
	if inspection.Fingerprint == "" {
		inspection, err = r.options.Workspaces.InspectRemoval(ctx, record.Workspace)
		if err != nil {
			return err
		}
	}
	return authorize(inspection, func(allowUnpublished bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := inspectWorkspaceProcesses(record.Workspace.Directory, record.Processes); err != nil {
			return err
		}
		for _, p := range record.Processes {
			if presence := Inspect(p); presence != Owned && presence != Gone {
				return errors.New("process ownership changed before removal")
			}
		}
		if err := r.update(order, func(current *Record) error {
			if current.Phase == Running || current.Phase == Uncertain || current.Admission != "" {
				return errors.New("local execution changed before removal")
			}
			current.RemovalStarted = true
			return nil
		}); err != nil {
			return err
		}
		live := false
		for _, p := range record.Processes {
			switch Inspect(p) {
			case Gone:
			case Owned:
				if _, err := Interrupt(p); err != nil {
					return err
				}
				live = true
			default:
				return errors.New("process ownership or cessation changed before removal")
			}
		}
		if live {
			return errors.New("verified order processes were interrupted; cleanup awaits observed cessation")
		}

		if inspection.Fingerprint != "removed" {
			if err := r.options.Workspaces.Remove(ctx, record.Workspace, inspection, allowUnpublished); err != nil {
				return err
			}
		}
		return r.update(order, func(current *Record) error { current.Removed = true; return nil })
	})
}
