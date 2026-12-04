package intake

import (
	"context"

	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Controller) enqueueOwner(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	if s.EnqueueOwner != nil {
		return s.EnqueueOwner(ctx, repo, req)
	}
	return repo.EnqueueTurn(ctx, req)
}
