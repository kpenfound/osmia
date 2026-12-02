package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

func TestOwnPullRequestReconciliationDispositions(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		observe     func(*pulls.PullRequest)
		missing     bool
		disposition OwnPullRequestDisposition
		terminal    bool
	}{
		{name: "open", disposition: OwnPullRequestOpen},
		{name: "missing", missing: true, disposition: OwnPullRequestUnavailable},
		{name: "unknown state", observe: func(pr *pulls.PullRequest) { pr.State = "" }, disposition: OwnPullRequestUnavailable},
		{name: "closed", observe: func(pr *pulls.PullRequest) { pr.State = "closed" }, disposition: OwnPullRequestClosed, terminal: true},
		{name: "older number", observe: func(pr *pulls.PullRequest) { pr.Number = 3; pr.Merged = true }, disposition: OwnPullRequestStale},
		{name: "different repository", observe: func(pr *pulls.PullRequest) { pr.HeadRepository = "other/widgets"; pr.Merged = true }, disposition: OwnPullRequestStale},
		{name: "different branch", observe: func(pr *pulls.PullRequest) { pr.Head = "other"; pr.Merged = true }, disposition: OwnPullRequestStale},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newLandFixture(t)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			pr := f.pulls.Prs[0]
			if c.observe != nil {
				c.observe(&pr)
			}
			observed := &pr
			if c.missing {
				observed = nil
			}
			result, err := f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, observed)
			fixturekit.Must(t, err)
			if result.Disposition != c.disposition || result.Finished() != c.terminal || result.Delivered || f.feature() != AssembledState {
				t.Fatalf("disposition %+v state %s", result, f.feature())
			}
			outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if (rev > 0) != c.terminal || c.terminal && (outcome.PullRequest != 7 || outcome.Outcome != OwnPullRequestOutcomeClosed) {
				t.Fatalf("terminal evidence %+v revision %d", outcome, rev)
			}
		})
	}
}

func TestMergedOwnPullRequestRetainsUnpublishedWork(t *testing.T) {
	t.Parallel()
	testFinishedOwnPullRequestRetainsUnpublishedWork(t, true)
}

func TestClosedOwnPullRequestRetainsUnpublishedWork(t *testing.T) {
	t.Parallel()
	testFinishedOwnPullRequestRetainsUnpublishedWork(t, false)
}

func testFinishedOwnPullRequestRetainsUnpublishedWork(t *testing.T, merged bool) {
	t.Helper()
	for _, name := range []string{"head mismatch", "new local work", "new review", "unfinished publication", "base mismatch", "delivered maintenance"} {
		t.Run(name, func(t *testing.T) {
			f := newLandFixture(t)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			pr := f.pulls.Prs[0]
			pr.Merged, pr.State = merged, "closed"
			outcomeName, mergeCommit, notice := OwnPullRequestOutcomeClosed, "", "closed without merging, but current work is not confirmed delivered"
			if merged {
				outcomeName, mergeCommit, notice = OwnPullRequestOutcomeMerged, "merge-commit", "merged, but current work is not confirmed delivered"
			}
			pr.MergeCommit = mergeCommit
			switch name {
			case "head mismatch":
				pr.HeadCommit = f.base
			case "base mismatch":
				pr.Base = "another-base"
			case "new local work", "delivered maintenance":
				if name == "delivered maintenance" {
					f.transition("delivered", AssembledState, DeliveredState)
				}
				f.git("-C", f.cfg.Project.Clone, "checkout", "--quiet", f.branch)
				f.write(f.cfg.Project.Clone, "unpublished.txt", "new work\n")
				f.commit(f.cfg.Project.Clone, "unpublished work")
			case "new review":
				report, _, err := LatestFinalReport(f.repo, stream)
				fixturekit.Must(t, err)
				report.Commit = f.base
				data, err := json.Marshal(report)
				fixturekit.Must(t, err)
				revision, err := nextRevision(f.repo, stream, FinalReportDocument)
				fixturekit.Must(t, err)
				fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: FinalReportDocument, Revision: revision, Project: f.repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: foremanActor, Cause: "new-review"}, Path: FinalReportPath, Content: string(data)}}))
			case "unfinished publication":
				next := identity
				next.Status, next.Commit = PublicationPushing, f.base
				fixturekit.Must(t, (&Publisher{S: f.controller(), Repository: f.repo}).RecordPublication(context.Background(), stream, next))
			}
			before := f.rev(f.cfg.Project.Clone, "refs/heads/"+f.branch)
			state := f.feature()
			for range 2 {
				result, err := f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, &pr)
				fixturekit.Must(t, err)
				if !result.Finished() || result.Delivered || result.Discrepancy == "" || f.feature() != state {
					t.Fatalf("reconciled %+v state %s", result, f.feature())
				}
			}
			outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if outcome.MergeCommit != mergeCommit || outcome.Outcome != outcomeName || rev != 1 || f.notices(notice) != 1 || f.rev(f.cfg.Project.Clone, "refs/heads/"+f.branch) != before {
				t.Fatalf("evidence %+v rev %d notices %d", outcome, rev, f.notices("current work is not confirmed delivered"))
			}
		})
	}
}

func TestOwnPullRequestReconciliationResumesAfterInterruption(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"own-pr-outcome-recorded", "own-pr-delivered"} {
		t.Run(step, func(t *testing.T) {
			f := newLandFixture(t)
			f.pulls.Prs[0].Merged, f.pulls.Prs[0].State, f.pulls.Prs[0].MergeCommit = true, "closed", "merge-commit"
			f.hook(step, func() error { return errors.New("interrupted") })
			markReady := func() (coreadapter.OperationResult, error) {
				report, _, err := LatestFinalReport(f.repo, stream)
				fixturekit.Must(t, err)
				return (&Publisher{S: f.controller(), Repository: f.repo}).MarkReady(context.Background(), stream, coreadapter.Operation{ID: "publish-1"},
					PublishInput{Approval: 1, Style: "commit-per-unit"}, DeliveryApproval{Style: "commit-per-unit", Messages: []workspace.DeliveryMessage{{Message: "Approved"}}}, report, f.cfg)
			}
			if _, err := markReady(); err == nil {
				t.Fatal("the interruption was not reached")
			}
			if step == "own-pr-delivered" {
				recorded, err := (&Publisher{Repository: f.repo}).Outcome(stream, 1)
				fixturekit.Must(t, err)
				if recorded == nil || recorded.Outcome != "succeeded" {
					t.Fatalf("delivery did not atomically settle publication: %+v", recorded)
				}
			}
			f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
			t.Cleanup(func() { f.repo.Close() })
			for range 2 {
				result, err := markReady()
				fixturekit.Must(t, err)
				if result.Outcome != "succeeded" {
					t.Fatalf("result %+v", result)
				}
			}
			outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if outcome.MergeCommit != "merge-commit" || rev != 1 || f.feature() != DeliveredState || len(f.transitions(DeliveredState)) != 1 || f.notices("Workstream delivered:") != 1 {
				t.Fatalf("evidence %+v rev %d state %s notices %d", outcome, rev, f.feature(), f.notices("Workstream delivered:"))
			}
			docs, err := trace.Read[trace.Document](f.repo, stream)
			fixturekit.Must(t, err)
			evidence, err := trace.MemberResolutionFrom(docs)
			fixturekit.Must(t, err)
			if evidence.Resolution(f.feature()) != "merged" || f.documents(DeliveryDocument) != 0 || f.pulls.Updates+f.pulls.Creates+f.pulls.Readies != 0 {
				t.Fatal("merge reconciliation did not resolve the current publication without approval or host writes")
			}
		})
	}
}

func TestStaleOwnPullRequestObservationPreservesCurrentOutcome(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	identity, _, err := CurrentOwnPublication(f.repo, stream)
	fixturekit.Must(t, err)
	fixturekit.Must(t, RecordOwnPullRequestOutcome(context.Background(), f.repo, f.clock.Now(), stream, "fixture", 7, OwnPullRequestOutcomeClosed))
	old := identity
	old.PullRequest = 3
	pr := f.pulls.Prs[0]
	pr.Number, pr.Merged, pr.MergeCommit = 3, true, "older-merge"
	result, err := f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, old, &pr)
	fixturekit.Must(t, err)
	fixturekit.Must(t, RecordOwnPullRequestOutcomeFromFind(context.Background(), f.repo, f.clock.Now(), stream, "late-observation", 3, []pulls.PullRequest{pr}))
	outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if result.Disposition != OwnPullRequestStale || result.Finished() || rev != 1 || outcome.PullRequest != 7 || outcome.Outcome != OwnPullRequestOutcomeClosed || f.feature() != AssembledState {
		t.Fatalf("result %+v outcome %+v rev %d", result, outcome, rev)
	}
}

func TestMarkReadyObservationErrorSuppliesNoTerminalEvidence(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.pulls.FindErr = errors.New("host unavailable")
	report, _, err := LatestFinalReport(f.repo, stream)
	fixturekit.Must(t, err)
	_, err = (&Publisher{S: f.controller(), Repository: f.repo}).MarkReady(context.Background(), stream, coreadapter.Operation{ID: "publish-1"},
		PublishInput{Approval: 1, Style: "commit-per-unit"}, DeliveryApproval{Style: "commit-per-unit", Messages: []workspace.DeliveryMessage{{Message: "Approved"}}}, report, f.cfg)
	if !errors.Is(err, f.pulls.FindErr) {
		t.Fatalf("lookup error %v", err)
	}
	_, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if rev != 0 || f.feature() != AssembledState {
		t.Fatal("failed lookup supplied terminal evidence")
	}
}

func TestOwnPullRequestMergeEvidenceSurvivesSparseObservations(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	pr := f.pulls.Prs[0]
	pr.Merged, pr.MergeCommit = true, "merge-commit"
	fixturekit.Must(t, RecordOwnPullRequestOutcomeFromFind(context.Background(), f.repo, f.clock.Now(), stream, "merged", 7, []pulls.PullRequest{pr}))
	pr.MergeCommit = ""
	fixturekit.Must(t, RecordOwnPullRequestOutcomeFromFind(context.Background(), f.repo, f.clock.Now(), stream, "sparse", 7, []pulls.PullRequest{pr}))
	doc, write, err := OwnPullRequestOutcomeDocumentFor(f.repo, stream, f.clock.Now(), "sparse", 7, OwnPullRequestOutcomeMerged, "")
	fixturekit.Must(t, err)
	if write {
		t.Fatalf("a sparse observation would replace the merge evidence: %+v", doc)
	}
	f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
	t.Cleanup(func() { f.repo.Close() })
	outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if outcome.MergeCommit != "merge-commit" || rev != 1 {
		t.Fatalf("evidence %+v revision %d", outcome, rev)
	}
}

func TestConcurrentOwnPullRequestReconciliationCommitsDeliveryOnce(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	identity, _, err := CurrentOwnPublication(f.repo, stream)
	fixturekit.Must(t, err)
	pr := f.pulls.Prs[0]
	pr.Merged, pr.State, pr.MergeCommit = true, "closed", "merge-commit"
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	s := f.controller()
	s.Step = func(name string) error {
		if name == "own-pr-outcome-recorded" {
			arrived <- struct{}{}
			<-release
		}
		return nil
	}
	type completed struct {
		result OwnPullRequestReconciliation
		err    error
	}
	completedCalls := make(chan completed, 2)
	for range 2 {
		go func() {
			result, err := s.ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, &pr)
			completedCalls <- completed{result, err}
		}()
	}
	<-arrived
	<-arrived
	close(release)
	for range 2 {
		call := <-completedCalls
		fixturekit.Must(t, call.err)
		if !call.result.Delivered {
			t.Fatalf("reconciliation %+v", call.result)
		}
	}
	outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if rev != 1 || outcome.MergeCommit != "merge-commit" || len(f.transitions(DeliveredState)) != 1 || f.notices("Workstream delivered:") != 1 {
		t.Fatalf("outcome %+v revision %d delivery notices %d", outcome, rev, f.notices("Workstream delivered:"))
	}
}

func TestFoundTerminalObservationMustMatchCurrentRepositoryAndBranch(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"repository", "branch"} {
		t.Run(field, func(t *testing.T) {
			f := newLandFixture(t)
			pr := f.pulls.Prs[0]
			pr.Merged, pr.MergeCommit = true, "stale-merge"
			if field == "repository" {
				pr.HeadRepository = "other/fork"
			} else {
				pr.Head = "other-branch"
			}
			fixturekit.Must(t, RecordOwnPullRequestOutcomeFromFind(context.Background(), f.repo, f.clock.Now(), stream, "late-observation", pr.Number, []pulls.PullRequest{pr}))
			outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			finished, err := OwnPullRequestFinished(f.repo, stream)
			fixturekit.Must(t, err)
			if rev != 0 || finished {
				t.Fatalf("stale observation became terminal evidence: %+v revision=%d finished=%v", outcome, rev, finished)
			}
		})
	}
}

func TestUnclassifiedOutcomeCannotFinishANewRepositorysSameNumber(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	fixturekit.Must(t, RecordOwnPullRequestOutcome(context.Background(), f.repo, f.clock.Now(), stream, "host-observation", 7, OwnPullRequestOutcomeMerged))
	identity, _, err := CurrentOwnPublication(f.repo, stream)
	fixturekit.Must(t, err)
	identity.Upstream, identity.Fork = "other/project", "other/fork"
	fixturekit.Must(t, (&Publisher{S: f.controller(), Repository: f.repo}).RecordPublication(context.Background(), stream, identity))
	pr := f.pulls.Prs[0]
	pr.HeadRepository = identity.Fork
	result, err := f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, &pr)
	fixturekit.Must(t, err)
	if result.Disposition != OwnPullRequestOpen || result.Finished() || result.Delivered || f.feature() != AssembledState {
		t.Fatalf("unclassified earlier merge completed a different repository's current open PR: %+v state=%s", result, f.feature())
	}
	pr.State = "closed"
	result, err = f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, &pr)
	fixturekit.Must(t, err)
	outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if result.Disposition != OwnPullRequestClosed || result.Delivered || outcome.Outcome != OwnPullRequestOutcomeClosed {
		t.Fatalf("current closure inherited an unclassified earlier merge: %+v outcome=%+v", result, outcome)
	}

}
