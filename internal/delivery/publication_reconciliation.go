package delivery

import (
	"context"
	"fmt"
	"slices"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/pulls"
)

type publicationObservation struct {
	identity DeliveryPublication
	prs      []pulls.PullRequest
}

func (p *Publisher) observePublication(ctx context.Context, stream config.WorkstreamID, in PublishInput) (*publicationObservation, *coreadapter.OperationResult, error) {
	current, found, err := CurrentOwnPublication(p.Repository, stream)
	if err != nil || !found {
		return nil, nil, err
	}
	if result, err := p.reconcileRecordedPublication(ctx, stream, in, current); err != nil || result != nil {
		return nil, result, err
	}
	if !pulls.Credentialed(p.S.PullRequests) {
		return nil, nil, ErrNoPullRequestCredential
	}
	prs, err := p.S.PullRequests.Find(ctx, current.Upstream, current.Fork, current.Branch)
	if err != nil {
		return nil, nil, err
	}
	pr, result, err := p.reconcilePublicationFind(ctx, stream, in, current, prs)
	if pr == nil {
		return nil, result, err
	}
	return &publicationObservation{identity: current, prs: prs}, result, err
}

func (p *Publisher) reconcileRecordedPublication(ctx context.Context, stream config.WorkstreamID, in PublishInput, current DeliveryPublication) (*coreadapter.OperationResult, error) {
	recorded, err := RecordedOwnPullRequest(p.Repository, stream)
	if err != nil || !recorded.Reconciled {
		return nil, err
	}
	return p.reconcilePublication(ctx, stream, in, current, nil)
}

func (p *Publisher) reconcilePublicationFind(ctx context.Context, stream config.WorkstreamID, in PublishInput, current DeliveryPublication, prs []pulls.PullRequest) (*pulls.PullRequest, *coreadapter.OperationResult, error) {
	var pr *pulls.PullRequest
	if i := slices.IndexFunc(prs, func(pr pulls.PullRequest) bool { return pr.Number == current.PullRequest }); i >= 0 {
		pr = &prs[i]
	}
	result, err := p.reconcilePublication(ctx, stream, in, current, pr)
	if err != nil || result != nil {
		return pr, result, err
	}
	if pr == nil {
		return nil, nil, fmt.Errorf("current pull request #%d of %s is unavailable; publication will retry", current.PullRequest, current.Upstream)
	}
	return pr, nil, nil
}

func (p *Publisher) reconcilePublication(ctx context.Context, stream config.WorkstreamID, in PublishInput, current DeliveryPublication, pr *pulls.PullRequest) (*coreadapter.OperationResult, error) {
	observed := pulls.PullRequest{Number: current.PullRequest}
	if pr != nil {
		observed = *pr
	}
	tx, err := p.mergedReadyTransaction(stream, in, observed)
	if err != nil {
		return nil, err
	}
	reconciled, err := p.S.ReconcileOwnPullRequest(ctx, p.Repository, stream, current, pr, tx)
	if err != nil {
		return nil, err
	}
	if !reconciled.Finished() {
		if reconciled.Disposition == OwnPullRequestStale {
			return nil, fmt.Errorf("the observed pull request is not the current delivery")
		}
		return nil, nil
	}
	if !reconciled.Reconciled {
		return nil, fmt.Errorf("the finished pull request evidence is incomplete; publication will retry reconciliation")
	}
	var result coreadapter.OperationResult
	if reconciled.Delivered {
		result, err = p.recordMergedReady(ctx, stream, in, observed)
	} else {
		reason := fmt.Sprintf("pull request #%d is %s; this publication is obsolete and the pull request will not be changed", current.PullRequest, reconciled.Disposition)
		if reconciled.Discrepancy != "" {
			reason += ": " + reconciled.Discrepancy
		}
		result, err = p.refuse(ctx, stream, in, reason, reason)
	}
	return &result, err
}

func (p *Publisher) reconcilePublicationWrite(ctx context.Context, stream config.WorkstreamID, in PublishInput, identity DeliveryPublication, pr pulls.PullRequest, writeErr error) (*coreadapter.OperationResult, error) {
	if pr.Number > 0 {
		result, err := p.reconcilePublication(ctx, stream, in, identity, &pr)
		if err != nil || result != nil {
			return result, err
		}
	}
	if writeErr != nil {
		_, result, err := p.observePublication(ctx, stream, in)
		if err != nil {
			return nil, fmt.Errorf("%w; observing the pull request after the write: %v", writeErr, err)
		}
		if result != nil {
			return result, nil
		}
		return nil, writeErr
	}
	return nil, nil
}

func (p *Publisher) reconcileCurrentPublicationFind(ctx context.Context, stream config.WorkstreamID, in PublishInput, prs []pulls.PullRequest) (*coreadapter.OperationResult, error) {
	current, found, err := CurrentOwnPublication(p.Repository, stream)
	if err != nil || !found {
		return nil, err
	}
	if current.Upstream != in.Upstream || current.Fork != in.Fork {
		return nil, nil
	}
	_, result, err := p.reconcilePublicationFind(ctx, stream, in, current, prs)
	return result, err
}

func (p *Publisher) reconcileCurrentPublicationWrite(ctx context.Context, stream config.WorkstreamID, in PublishInput, pr pulls.PullRequest, writeErr error) (*coreadapter.OperationResult, error) {
	current, found, err := CurrentOwnPublication(p.Repository, stream)
	if err != nil {
		return nil, err
	}
	if !found || current.Upstream != in.Upstream || pr.Number > 0 && pr.Number != current.PullRequest {
		return nil, writeErr
	}
	return p.reconcilePublicationWrite(ctx, stream, in, current, pr, writeErr)
}
