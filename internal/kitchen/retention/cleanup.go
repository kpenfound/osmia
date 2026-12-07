package retention

import (
	"context"
	"errors"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// Cleanup inspects local state before taking the acceptance interlock, then
// rechecks eligibility and holds the interlock through irreversible removal.
// A crash leaves a durable removal intent that holds delivery until repair.
func (s Server) Cleanup(ctx context.Context, id state.OrderID, cleaner Cleaner) (Status, error) {
	status, err := s.View(ctx, id)
	if err != nil {
		return Status{}, err
	}
	if status.LocalState == "removed" {
		return status, nil
	}
	if cleaner == nil {
		return s.deferCleanup(ctx, id, "Local cleanup capability is unavailable; reconnect or repair the kitchen.")
	}
	if status.EligibleAt == nil || s.now().Before(*status.EligibleAt) {
		return status, ErrHeld
	}
	err = cleaner.Cleanup(ctx, id, func(inspection workspace.Inspection, remove func(bool) error) error {
		return s.Store.WithOrder(ctx, id, func(l *state.LockedOrder) error {
			entries, err := l.Entries()
			if err != nil {
				return err
			}
			current := derive(entries)
			if current.EligibleAt == nil || s.now().Before(*current.EligibleAt) || current.LocalState == "removed" || current.LocalState == "unavailable" {
				return ErrHeld
			}
			name, err := localstate.Name()
			if err != nil {
				return err
			}
			appendEvent := func(suffix string, r state.Retention) error {
				_, err := l.Append(state.Event{ID: state.EventID(name + ":" + suffix), At: s.now(), Retention: &r})
				return err
			}
			if inspection.Reason != "" {
				return appendEvent("deferred", state.Retention{Kind: "deferred", Reason: inspection.Reason})
			}
			permission := state.EventID("")
			for _, e := range entries {
				if r := e.Event.Retention; r != nil && r.Kind == "unpublished-permission" && r.Inspection == inspection.Fingerprint {
					permission = e.Event.ID
				}
			}
			if inspection.Unpublished && permission == "" {
				if err := appendEvent("inspection", state.Retention{Kind: "inspection", Inspection: inspection.Fingerprint}); err != nil {
					return err
				}
				return appendEvent("permission", state.Retention{Kind: "permission-required", Reason: "Uncommitted or unpushed work needs explicit owner permission before deletion, including dismissal."})
			}
			if err := appendEvent("intent", state.Retention{Kind: "removal-intent", EligibleAt: current.EligibleAt, FinalTurn: current.FinalTurn, Inspection: inspection.Fingerprint, UnpublishedPermission: permission}); err != nil {
				return err
			}
			if err := remove(permission != ""); err != nil {
				persistErr := appendEvent("interrupted", state.Retention{Kind: "cleanup-interrupted", Reason: err.Error()})
				return errors.Join(err, persistErr)
			}
			return appendEvent("removed", state.Retention{Kind: "removed", Reason: "Only verified order workspace and processes were removed; server conversation and shared home remain."})
		})
	})
	if errors.Is(err, ErrHeld) {
		return s.viewError(ctx, id, err)
	}
	if err != nil {
		return s.deferCleanup(ctx, id, err.Error())
	}
	return s.View(ctx, id)
}

func (s Server) viewError(ctx context.Context, id state.OrderID, err error) (Status, error) {
	out, viewErr := s.View(ctx, id)
	return out, errors.Join(err, viewErr)
}

func (s Server) deferCleanup(ctx context.Context, id state.OrderID, reason string) (Status, error) {
	name, err := localstate.Name()
	if err != nil {
		return Status{}, err
	}
	_, err = s.Store.Append(ctx, id, state.Event{ID: state.EventID(name), At: s.now(), Retention: &state.Retention{Kind: "deferred", Reason: reason}})
	if err != nil {
		return Status{}, err
	}
	return s.View(ctx, id)
}
