package intake

import (
	"context"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

// DesignSnapshot identifies committed upstream objects fetched for one project
// in a design turn. Consumers read Commit directly, never a moving ref.
type DesignSnapshot struct {
	Project    config.ProjectID
	Clone      string
	Upstream   string
	BaseBranch string
	Commit     string
}

// DesignSnapshots resolves projects through the service-owned turn state.
// Successful resolutions durably record one fetched commit per project until
// terminal release. Service restart closes local handles and restores the same
// pins for running remote turns without another fetch.
// A released owner rejects all calls, including calls through existing handles.
type DesignSnapshots interface {
	Resolve(context.Context, config.Project) (DesignSnapshot, error)
}

// DesignTurnContext acquires snapshots and refreshes brief maps before rendering
// the turn's context. Its caller releases the scope if preparation or enqueueing fails.
func (s *Controller) DesignTurnContext(ctx context.Context, repository *trace.Repository, scope coreadapter.Scope) (string, error) {
	snapshots, err := s.AcquireDesignSnapshots(scope)
	if err != nil {
		return "", err
	}
	stream := config.WorkstreamID(scope.Workstream)
	current, err := s.DesignContext(ctx, repository, stream, snapshots)
	if err != nil {
		return "", err
	}
	if scope.Role != trace.Designer {
		return current, nil
	}
	designer, err := repository.DesignerThread(stream)
	if err != nil {
		return "", err
	}
	earlier, err := earlierDesignThread(repository, stream)
	if err != nil {
		return "", err
	}
	history, err := designHistoryContext(repository, stream, designer, earlier)
	return current + history, err
}
