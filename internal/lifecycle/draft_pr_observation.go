package lifecycle

import (
	"context"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/trace"
)

// ObserveDraftPullRequests observes assembled pushes at the configured cadence.
// Open ready PRs record the owner's readiness decision. A matching merged push
// completes delivery through shared reconciliation without a host write or
// readiness approval. Classified terminal PRs need no further host lookup;
// unavailable observations remain retryable.
func (b *BaseRefresher) ObserveDraftPullRequests(ctx context.Context) error {
	client := b.S.Options.PullRequests
	if client == nil || !pulls.Credentialed(client) {
		return nil
	}
	streams, err := nonSessionWorkstreams(b.Repository)
	if err != nil {
		return err
	}
	for _, stream := range pollOrder(ctx, b.S, DraftPoll, streams, func(stream config.WorkstreamID) config.WorkstreamID { return stream }) {
		if _, archived := b.S.ArchivedWorkstream(string(stream)); archived {
			continue
		}
		due, err := b.draftPollDue(stream)
		if err != nil {
			return err
		}
		if !due {
			continue
		}
		if err := b.S.PollTask(ctx, b.Repository, DraftPoll, stream, func(ctx context.Context) error {
			return b.observeDraftPullRequest(ctx, client, stream)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (b *BaseRefresher) draftPollDue(stream config.WorkstreamID) (bool, error) {
	project := b.Repository.Project()
	if attempt, checked := b.S.Polls.Last(project, stream, DraftPoll); checked && b.S.Now().Sub(attempt.At) < b.S.About(b.Repository).Project.PullRequestPollInterval() {
		return false, nil
	}
	feature, err := b.Repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return false, err
	}
	if feature.Value != AssembledState {
		b.S.Polls.Forget(project, stream, DraftPoll)
		return false, nil
	}
	recorded, err := delivery.RecordedOwnPullRequest(b.Repository, stream)
	if err != nil || recorded.Reconciled && !recorded.Covered {
		return false, err
	}
	_, found, err := currentPush(b.Repository, stream)
	return found, err
}

func (b *BaseRefresher) observeDraftPullRequest(ctx context.Context, client pulls.Client, stream config.WorkstreamID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if due, err := b.draftPollDue(stream); err != nil || !due {
		return err
	}
	if publication, err := b.Repository.Workflow(stream, publicationSubject); err != nil {
		return err
	} else if strings.HasPrefix(publication.Value, "requested-") {
		return nil
	}
	push, _, err := currentPush(b.Repository, stream)
	if err != nil {
		return err
	}
	recorded, err := delivery.RecordedOwnPullRequest(b.Repository, stream)
	if err != nil {
		return err
	}
	if recorded.Reconciled {
		identity, _, err := delivery.CurrentOwnPublication(b.Repository, stream)
		if err != nil {
			return err
		}
		_, err = b.S.reconcileOwnPullRequest(ctx, b.Repository, stream, identity, nil)
		return err
	}
	b.S.Polls.Record(b.Repository.Project(), stream, DraftPoll, PullRequestAttempt{At: b.S.Now()})
	scope := ghlog.WithScope(ctx, ghlog.Scope{Project: string(b.Repository.Project()), Workstream: string(stream)})
	found, err := client.Find(scope, push.Upstream, push.Fork, push.Branch)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
	for _, pr := range found {
		if pr.Number != push.PullRequest {
			continue
		}
		identity := DeliveryPublication{PullRequest: push.PullRequest, Upstream: push.Upstream, Fork: push.Fork, Branch: push.Branch}
		reconciled, err := b.S.reconcileOwnPullRequest(scope, b.Repository, stream, identity, &pr)
		if err != nil || reconciled.Finished() {
			return err
		}
		if reconciled.Disposition != delivery.OwnPullRequestOpen || pr.Draft {
			return nil
		}
		if err := b.S.Step("draft-ready-observed"); err != nil {
			return err
		}
		_, err = markedReadyOnHost(scope, b.S.Router, b.Repository, stream, pr, b.S.Now())
		return err
	}
	return nil
}
