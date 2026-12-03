package delivery

import (
	"context"
	"errors"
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
// not cover. Reconciled identifies durable classification that stops host
// polling. Delivered requires a merged outcome covering the current work.
type OwnPullRequestReconciliation struct {
	Disposition OwnPullRequestDisposition
	Reconciled  bool
	Covered     bool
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
// with classification provenance. Covered evidence repairs an interrupted
// completion without another host lookup; unclassified evidence needs repair.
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
	recorded, err := RecordedOwnPullRequest(repo, stream)
	if err != nil {
		return result, err
	}
	if pr != nil && !matchesOwnPullRequest(current, *pr) {
		result.Disposition = OwnPullRequestStale
		return result, nil
	}
	terminal := false
	if pr != nil {
		_, terminal = PullRequestOutcomeOf(*pr)
	}
	if !terminal && !recorded.Finished() {
		if pr != nil && pr.State == "open" {
			result.Disposition = OwnPullRequestOpen
		}
		return result, nil
	}
	if recorded.Reconciled && !recorded.Covered {
		if terminal {
			if err := recordOwnPullRequestObservation(ctx, repo, s.Now(), stream, "own-pr-reconciliation", *pr); err != nil {
				return result, err
			}
		}
		if recorded.Discrepancy != "" {
			return s.reconcileFinishedOwnPullRequest(ctx, repo, stream, current, nil, recorded, with...)
		}
		return recorded, nil
	}
	if recorded.Reconciled && recorded.Covered {
		mergeCommit := ""
		if pr != nil {
			mergeCommit = pr.MergeCommit
		}
		pr = &pulls.PullRequest{Number: current.PullRequest, URL: current.URL, HeadRepository: current.Fork, Head: current.Branch, HeadCommit: current.Commit, Base: current.Base, Merged: true, State: "closed", MergeCommit: mergeCommit}
	}
	if pr == nil {
		recorded.Discrepancy = "the finished pull request head is unavailable"
		return recorded, nil
	}
	result.Disposition = OwnPullRequestClosed
	if pr.Merged || recorded.Disposition == OwnPullRequestMerged {
		result.Disposition = OwnPullRequestMerged
	}
	evidenceDocs, err := trace.OwnPullRequestDocuments(repo, stream)
	if err != nil {
		return result, err
	}
	_, work, err := trace.OwnPullRequestEvidenceKeys(evidenceDocs)
	if err != nil {
		return result, err
	}
	discrepancy, checkErr := s.ownPublicationDiscrepancy(ctx, repo, stream, current, pr)
	classification := "uncovered"
	if checkErr == nil && discrepancy == "" {
		classification = "covered"
		if result.Disposition == OwnPullRequestClosed {
			classification = "closed"
		}
	}
	missingHead := pr.HeadCommit == "" && current.Commit != ""
	missingBase := pr.Base == "" && current.Base != ""
	mismatchedHead := pr.HeadCommit != "" && pr.HeadCommit != current.Commit
	mismatchedBase := pr.Base != "" && pr.Base != current.Base
	if result.Disposition == OwnPullRequestMerged && (missingHead || missingBase) && !mismatchedHead && !mismatchedBase {
		classification = "pending"
	}
	if checkErr != nil {
		if err := recordOwnPullRequestObservation(ctx, repo, s.Now(), stream, "own-pr-reconciliation", *pr); err != nil {
			return result, err
		}
		return result, checkErr
	}
	terminalPR := *pr
	terminalPR.State, terminalPR.Merged = "closed", result.Disposition == OwnPullRequestMerged
	if err := s.recordOwnPullRequestClassification(ctx, repo, stream, terminalPR, classification, work); err != nil {
		return result, err
	}
	result.Reconciled = classification != "pending"
	result.Covered = classification == "covered" && result.Disposition == OwnPullRequestMerged
	result.Discrepancy = discrepancy
	if result.Discrepancy != "" || result.Disposition == OwnPullRequestClosed {
		result, err = s.reconcileFinishedOwnPullRequest(ctx, repo, stream, current, pr, result, with...)
		if err != nil {
			return result, err
		}
		if s.Step != nil {
			if err := s.Step("own-pr-outcome-recorded"); err != nil {
				return result, err
			}
		}
		return result, nil
	}
	if s.Step != nil {
		if err := s.Step("own-pr-outcome-recorded"); err != nil {
			return result, err
		}
	}
	return s.reconcileFinishedOwnPullRequest(ctx, repo, stream, current, pr, result, with...)
}

func (s *Controller) reconcileFinishedOwnPullRequest(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, current DeliveryPublication, pr *pulls.PullRequest, result OwnPullRequestReconciliation, with ...trace.Transaction) (OwnPullRequestReconciliation, error) {
	discrepancy := result.Discrepancy
	var err error
	if discrepancy == "" {
		discrepancy, err = s.ownPublicationDiscrepancy(ctx, repo, stream, current, pr)
	}
	if err != nil {
		return result, err
	}
	result.Discrepancy = discrepancy
	if discrepancy != "" {
		finished := "merged"
		if result.Disposition == OwnPullRequestClosed {
			finished = "closed without merging"
		}
		docs, err := trace.OwnPullRequestDocuments(repo, stream)
		if err != nil {
			return result, err
		}
		identity, _, err := trace.OwnPullRequestEvidenceKeys(docs)
		if err != nil {
			return result, err
		}
		err = repo.RecordOperationNotice(ctx, stream, trace.OperationNotice{
			ID: identity + "-discrepancy", Operation: "own-pr-reconciliation", Actor: foremanActor, At: s.Now(),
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

func matchesOwnPullRequest(identity DeliveryPublication, pr pulls.PullRequest) bool {
	return pr.Number == identity.PullRequest && pr.HeadRepository == identity.Fork && pr.Head == identity.Branch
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

// RecordedOwnPullRequest reads terminal suppression, durable classification and
// merge coverage without looking up the host or the local branch. Covered
// proves the merge covers current work records. Delivered also requires the
// delivered workflow state. A covered assembled stream can resume locally.
func RecordedOwnPullRequest(repo *trace.Repository, stream config.WorkstreamID) (OwnPullRequestReconciliation, error) {
	docs, err := trace.OwnPullRequestDocuments(repo, stream)
	if err != nil {
		return OwnPullRequestReconciliation{}, err
	}
	finished, classified, covered, err := trace.OwnPullRequestClassification(docs)
	result := OwnPullRequestReconciliation{Disposition: OwnPullRequestUnavailable, Reconciled: classified}
	if err != nil || !finished {
		return result, err
	}
	outcome, _, err := ownPullRequestOutcomeFrom(docs)
	if err != nil {
		return result, err
	}
	result.Disposition = OwnPullRequestDisposition(outcome.Outcome)
	result.Covered = covered && result.Disposition == OwnPullRequestMerged
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return result, err
	}
	result.Delivered = result.Covered && feature.Value == DeliveredState
	if !covered {
		result.Discrepancy = "the terminal pull request does not confirm delivery of current work"
	}
	return result, nil
}

func (s *Controller) recordOwnPullRequestClassification(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, pr pulls.PullRequest, classification, work string) error {
	for range 3 {
		cause := work + "-" + classification
		outcome, _ := PullRequestOutcomeOf(pr)
		doc, write, err := OwnPullRequestOutcomeDocumentFor(repo, stream, s.Now(), cause, pr.Number, outcome, pr.MergeCommit)
		if err != nil {
			return err
		}
		if !write {
			if doc.Cause == cause {
				return nil
			}
			doc.Cause, doc.Revision, doc.At = cause, doc.Revision+1, s.Now()
		}
		state, err := repo.Workflow(stream, "own-pr-evidence")
		if err != nil {
			return err
		}
		var txs []trace.Transaction
		if state.Value != cause {
			h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: cause, Revision: 1, Project: repo.Project(), Workstream: stream, At: s.Now(), Actor: foremanActor, Cause: PublicationDocument}
			txs = []trace.Transaction{{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: "own-pr-evidence", From: state.Value, To: cause, Reason: "Terminal own pull request classified as " + classification + " for the current publication and work"}}}
		}
		_, err = repo.RecordDocumentsWith(ctx, []trace.Document{doc}, txs...)
		if !errors.Is(err, trace.ErrConflict) {
			return err
		}
	}
	return trace.ErrConflict
}
