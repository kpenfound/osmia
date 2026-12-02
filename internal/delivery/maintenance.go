package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/trace"
)

// ErrMaintenanceObservationUnavailable identifies missing, stale or failed host
// observations that provide no permission for maintenance.
var ErrMaintenanceObservationUnavailable = errors.New("current own pull request observation is unavailable")

// MaintenanceBoundary reconciles the current own pull request before maintenance
// changes a branch or starts work. An empty reason permits maintenance; a reason
// settles obsolete work without claiming unpublished changes were delivered.
// Classified evidence resumes reconciliation locally; incomplete terminal evidence
// suppresses maintenance while scheduled observation repairs coverage. Missing,
// stale and failed observations without terminal evidence leave maintenance retryable.
func (s *Controller) MaintenanceBoundary(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID) (string, error) {
	identity, found, err := CurrentOwnPublication(repo, stream)
	if err != nil || !found {
		return "", err
	}
	recorded, err := RecordedOwnPullRequest(repo, stream)
	if err != nil {
		return "", err
	}
	obsolete := fmt.Sprintf("maintenance is obsolete: the current pull request #%d is finished; unpublished work is retained", identity.PullRequest)
	if recorded.Finished() {
		if recorded.Reconciled {
			if _, err := s.ReconcileOwnPullRequest(ctx, repo, stream, identity, nil); err != nil {
				return "", err
			}
		}
		return obsolete, nil
	}
	if finished, err := OwnPullRequestFinished(repo, stream); err != nil || finished {
		if err != nil {
			return "", err
		}
		return obsolete, nil
	}
	if !pulls.Credentialed(s.PullRequests) {
		return "", &MissingCredentialError{Action: "check the current pull request before maintenance"}
	}
	prs, err := s.PullRequests.Find(ctx, identity.Upstream, identity.Fork, identity.Branch)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrMaintenanceObservationUnavailable, err)
	}
	var observation *pulls.PullRequest
	for _, pr := range prs {
		if pr.Number == identity.PullRequest {
			observation = &pr
			break
		}
	}
	if observation != nil && s.Step != nil {
		if _, terminal := PullRequestOutcomeOf(*observation); terminal {
			if err := s.Step("own-pr-outcome-found"); err != nil {
				return "", err
			}
		}
	}
	result, err := s.ReconcileOwnPullRequest(ctx, repo, stream, identity, observation)
	if err != nil {
		return "", err
	}
	if result.Finished() {
		return obsolete, nil
	}
	if result.Disposition != OwnPullRequestOpen {
		return "", fmt.Errorf("%w: current pull request #%d could not be verified open; maintenance waits for a fresh observation", ErrMaintenanceObservationUnavailable, identity.PullRequest)
	}
	return "", nil
}

func (a *FinalReviewer) maintenanceOutcome(ctx context.Context, stream config.WorkstreamID, maintenance bool) (*coreadapter.OperationResult, error) {
	if !maintenance {
		return nil, nil
	}
	reason, err := a.S.MaintenanceBoundary(ctx, a.Repository, stream)
	if err != nil || reason == "" {
		return nil, err
	}
	return &coreadapter.OperationResult{Outcome: "succeeded", Evidence: reason}, nil
}
