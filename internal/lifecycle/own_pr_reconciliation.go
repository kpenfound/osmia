package lifecycle

import (
	"context"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Controller) reconcileOwnPullRequest(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, identity DeliveryPublication, pr *pulls.PullRequest) (delivery.OwnPullRequestReconciliation, error) {
	return delivery.New(delivery.Dependencies{Now: s.Now, About: s.About, Router: s.Router, Step: s.Step}).ReconcileOwnPullRequest(ctx, repo, stream, identity, pr)
}
