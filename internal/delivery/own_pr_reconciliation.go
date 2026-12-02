package delivery

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/trace"
)

// OwnPullRequestDisposition distinguishes an unavailable observation, a stale
// identity, an open request and the two terminal host outcomes.
type OwnPullRequestDisposition string

// OwnPullRequestUnavailable, OwnPullRequestStale, OwnPullRequestOpen,
// OwnPullRequestMerged and OwnPullRequestClosed describe reconciliation.
const (
	OwnPullRequestUnavailable OwnPullRequestDisposition = "unavailable"
	OwnPullRequestStale       OwnPullRequestDisposition = "stale"
	OwnPullRequestOpen        OwnPullRequestDisposition = "open"
	OwnPullRequestMerged      OwnPullRequestDisposition = "merged"
	OwnPullRequestClosed      OwnPullRequestDisposition = "closed"
)

// OwnPullRequestReconciliation separates a finished PR from proof that the
// current work was delivered. Discrepancy names work its terminal head does
// not cover. Delivered is true only for a matching merged delivery.
type OwnPullRequestReconciliation struct {
	Disposition OwnPullRequestDisposition
	Delivered   bool
	Discrepancy string
}

// Finished reports whether mutations of the current PR must stop.
func (r OwnPullRequestReconciliation) Finished() bool {
	return r.Disposition == OwnPullRequestMerged || r.Disposition == OwnPullRequestClosed
}

// ReconcileOwnPullRequest consumes an already fetched observation of identity.
// A nil observation supplies no new evidence. Recorded terminal evidence governs
// mutation suppression even with a delayed open or missing observation. It makes
// no host calls. Terminal evidence is retained before completion is attempted,
// so replay with matching head evidence can repair an interrupted completion.
// Companion transactions commit atomically with an assembled delivery transition.
// Callers must not treat Finished alone as proof that unpublished work was delivered.
func (s *Controller) ReconcileOwnPullRequest(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, identity DeliveryPublication, pr *pulls.PullRequest, with ...trace.Transaction) (OwnPullRequestReconciliation, error) {
	result := OwnPullRequestReconciliation{Disposition: OwnPullRequestUnavailable}
	current, found, err := CurrentOwnPublication(repo, stream)
	if err != nil {
		return result, err
	}
	if !found || !sameOwnPullRequest(current, identity) {
		result.Disposition = OwnPullRequestStale
		return result, nil
	}
	if pr != nil {
		if pr.Number != current.PullRequest || pr.HeadRepository != current.Fork || pr.Head != current.Branch {
			result.Disposition = OwnPullRequestStale
			return result, nil
		}
		if _, finished := PullRequestOutcomeOf(*pr); finished {
			if err := recordOwnPullRequestObservation(ctx, repo, s.Now(), stream, "own-pr-reconciliation", *pr); err != nil {
				return result, err
			}
		} else if pr.State == "open" {
			result.Disposition = OwnPullRequestOpen
		}
	}
	outcome, _, err := OwnPullRequestOutcomeAt(repo, stream)
	if err != nil {
		return result, err
	}
	if outcome.PullRequest != current.PullRequest || outcome.Outcome != OwnPullRequestOutcomeMerged && outcome.Outcome != OwnPullRequestOutcomeClosed {
		return result, nil
	}
	result.Disposition = OwnPullRequestDisposition(outcome.Outcome)
	if s.Step != nil {
		if err := s.Step("own-pr-outcome-recorded"); err != nil {
			return result, err
		}
	}
	return s.reconcileFinishedOwnPullRequest(ctx, repo, stream, current, pr, result, with...)
}

func (s *Controller) reconcileFinishedOwnPullRequest(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, current DeliveryPublication, pr *pulls.PullRequest, result OwnPullRequestReconciliation, with ...trace.Transaction) (OwnPullRequestReconciliation, error) {
	discrepancy, err := s.ownPublicationDiscrepancy(ctx, repo, stream, current, pr)
	if err != nil {
		return result, err
	}
	result.Discrepancy = discrepancy
	if discrepancy != "" {
		finished := "merged"
		if result.Disposition == OwnPullRequestClosed {
			finished = "closed without merging"
		}
		err := repo.RecordOperationNotice(ctx, stream, trace.OperationNotice{
			ID: fmt.Sprintf("own-pr-%d-discrepancy", current.PullRequest), Operation: "own-pr-reconciliation", Actor: foremanActor, At: s.Now(),
			Reason: discrepancy, Body: fmt.Sprintf("Pull request #%d %s, but current work is not confirmed delivered: %s. The terminal evidence and unpublished work are retained; this pull request will not be changed.", current.PullRequest, finished, discrepancy),
		})
		return result, err
	}
	if result.Disposition == OwnPullRequestClosed {
		return result, nil
	}
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return result, err
	}
	if feature.Value == DeliveredState {
		result.Delivered = true
		return result, nil
	}
	if feature.Value != AssembledState {
		result.Discrepancy = "the workstream is " + feature.Value + ", not assembled"
		return result, nil
	}
	if s.Router == nil {
		return result, fmt.Errorf("routing the delivery of a merged pull request is unavailable")
	}
	id, err := deliveredTransitionID(repo, stream, fmt.Sprintf("own-pr-%d-delivered-%d", pr.Number, feature.Version))
	if err != nil {
		return result, err
	}
	reason := fmt.Sprintf("pull request #%d (%s) merged at the current pushed commit %s", pr.Number, pr.URL, pr.HeadCommit)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: stream, At: s.Now(), Actor: ownerActor, Cause: "own-pr-reconciliation"}
	tx := trace.Transaction{ExpectedVersion: feature.Version, Transition: trace.Transition{Header: h, Subject: trace.FeatureSubject, From: feature.Value, To: DeliveredState, Reason: reason},
		Events: []trace.Event{trace.Notice(id, "state", "Workstream delivered: "+reason+".")}}
	move := deliveredMove(repo, stream, TriggerMergeRecorded, LandDecider{}, nil, tx, with...)
	move.Other = func(ctx context.Context) (string, error) {
		return s.ownPublicationDiscrepancy(ctx, repo, stream, current, pr)
	}
	routed, err := s.Router.Route(ctx, move.Exit())
	if err != nil {
		return result, err
	}
	if !routed.Committed {
		return result, fmt.Errorf("record delivery of merged pull request #%d: %s (%s)", pr.Number, routed.Reason, routed.Hold)
	}
	result.Delivered = true
	if s.Step != nil {
		if err := s.Step("own-pr-delivered"); err != nil {
			return result, err
		}
	}
	return result, nil
}

func sameOwnPullRequest(a, b DeliveryPublication) bool {
	return a.PullRequest > 0 && a.PullRequest == b.PullRequest && a.Upstream == b.Upstream && a.Fork == b.Fork && a.Branch == b.Branch
}

func (s *Controller) ownPublicationDiscrepancy(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, identity DeliveryPublication, pr *pulls.PullRequest) (string, error) {
	current, found, err := CurrentOwnPublication(repo, stream)
	if err != nil {
		return "", err
	}
	if !found || !sameOwnPullRequest(current, identity) {
		return "the current pull request identity changed", nil
	}
	if pr == nil {
		return "the finished pull request head is unavailable", nil
	}
	if pr.Base != current.Base {
		return fmt.Sprintf("pull request base %s does not match published base %s", pr.Base, current.Base), nil
	}
	if current.Commit == "" || current.Commit != pr.HeadCommit {
		return fmt.Sprintf("pull request head %s does not match current published head %s", pr.HeadCommit, current.Commit), nil
	}
	publications, err := Publications(repo, stream)
	if err != nil {
		return "", err
	}
	if latest := publications[len(publications)-1]; latest.Status != PublicationOpened {
		return "a newer publication is unfinished", nil
	}
	report, reviewed, err := LatestFinalReport(repo, stream)
	if err != nil {
		return "", err
	}
	if reviewed && report.Commit != current.Reviewed && report.Commit != current.Commit {
		return fmt.Sprintf("current final review at %s is not covered by the finished publication", report.Commit), nil
	}
	g, err := featureWorkspaces(s.About(repo), repo).Of(stream)
	if err != nil {
		return "", err
	}
	head, exists, err := g.Branch(ctx, current.Branch)
	if err != nil {
		return "", err
	}
	if !exists || head == "" || head != current.Commit && head != current.Reviewed {
		return fmt.Sprintf("current feature head %s is not covered by pull request head %s", head, pr.HeadCommit), nil
	}
	return "", nil
}
