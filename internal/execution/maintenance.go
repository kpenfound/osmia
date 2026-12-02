package execution

import (
	"context"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/trace"
)

// UnitMaintenanceBoundary reconciles delivery state before a supplemental unit
// starts work or applies its result. Ordinary building units pass through.
func (s *Controller) UnitMaintenanceBoundary(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, unit string) (string, error) {
	if s.MaintenanceBoundary == nil {
		return "", nil
	}
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return "", err
	}
	if feature.Value != DeliveredState {
		_, found, err := followup.Find(repo, stream, unit)
		if err != nil || !found {
			return "", err
		}
	}
	return s.MaintenanceBoundary(ctx, repo, stream)
}
