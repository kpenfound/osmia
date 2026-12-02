package service

import (
	"context"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func (a abandonable) settleMaintenanceTurn(ctx context.Context, in thread.TurnInput, th trace.Thread) error {
	for _, q := range th.Turns {
		if q.Request.TurnID != in.Turn || !q.CompletedAt.IsZero() || q.Response != nil {
			continue
		}
		var reason string
		var err error
		switch {
		case (th.Identity.Role == masonRole || th.Identity.Role == reviewerRole) && q.Request.Unit != "":
			reason, err = a.s.execution().UnitMaintenanceBoundary(ctx, a.repository, in.Workstream, q.Request.Unit)
		case th.Identity.Role == committeeRole && delivery.IsFinalTurn(in.Turn):
			reason, err = a.s.maintenanceBoundary(ctx, a.repository, in.Workstream)
		}
		if err != nil || reason == "" {
			return err
		}
		_, err = a.repository.CancelThreadTurns(ctx, in.Workstream, in.Agent, []string{in.Turn}, a.s.now(), foremanActor, reason)
		return err
	}
	return nil
}
