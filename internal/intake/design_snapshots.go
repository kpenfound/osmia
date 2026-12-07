package intake

import (
	"context"

	"github.com/kpenfound/osmia/internal/config"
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
// Successful resolutions share one fetched commit per project until release.
// A released owner rejects all calls, including calls through existing handles.
type DesignSnapshots interface {
	Resolve(context.Context, config.Project) (DesignSnapshot, error)
}
