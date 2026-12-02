package delivery

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

func TestMarkReadyHonorsRecordedTerminalEvidence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"merged then open", "merged then closed", "merged then sparse merged", "closed then open"} {
		t.Run(name, func(t *testing.T) {
			f := newLandFixture(t)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			pr := f.pulls.Prs[0]
			pr.State = "closed"
			merged := name != "closed then open"
			if merged {
				pr.Merged, pr.MergeCommit = true, "merge-commit"
			}
			f.hook("own-pr-outcome-recorded", func() error { return errors.New("interrupted") })
			if _, err := f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, &pr); err == nil {
				t.Fatal("the interruption was not reached")
			}
			f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
			t.Cleanup(func() { f.repo.Close() })
			if name == "merged then closed" {
				f.pulls.Prs[0].State = "closed"
			}
			if name == "merged then sparse merged" {
				f.pulls.Prs[0].State, f.pulls.Prs[0].Merged = "closed", true
			}
			report, _, err := LatestFinalReport(f.repo, stream)
			fixturekit.Must(t, err)
			markReady := func() (coreadapter.OperationResult, error) {
				return (&Publisher{S: f.controller(), Repository: f.repo}).MarkReady(context.Background(), stream, coreadapter.Operation{ID: "publish-1"},
					PublishInput{Approval: 1, Style: "commit-per-unit"}, DeliveryApproval{Style: "commit-per-unit", Messages: []workspace.DeliveryMessage{{Message: "Approved"}}}, report, f.cfg)
			}
			if merged {
				f.hook("own-pr-delivered", func() error { return errors.New("interrupted after delivery") })
				if _, err := markReady(); err == nil {
					t.Fatal("the delivery interruption was not reached")
				}
				recorded, err := (&Publisher{Repository: f.repo}).Outcome(stream, 1)
				fixturekit.Must(t, err)
				if recorded == nil || recorded.Outcome != "succeeded" {
					t.Fatalf("terminal replay did not atomically settle publication: %+v", recorded)
				}
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
			}
			for range 2 {
				result, err := markReady()
				if err != nil {
					t.Errorf("MarkReady: %v (host mutations: update=%d ready=%d create=%d)", err, f.pulls.Updates, f.pulls.Readies, f.pulls.Creates)
				}
				if (result.Outcome == "succeeded") != merged {
					t.Errorf("publication outcome %+v for recorded merged=%v", result, merged)
				}
			}
			outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			wantState, wantOutcome, wantCommit, deliveries := AssembledState, OwnPullRequestOutcomeClosed, "", 0
			if merged {
				wantState, wantOutcome, wantCommit, deliveries = DeliveredState, OwnPullRequestOutcomeMerged, "merge-commit", 1
			}
			if outcome.PullRequest != 7 || outcome.Outcome != wantOutcome || outcome.MergeCommit != wantCommit || rev != 1 || f.feature() != wantState || len(f.transitions(DeliveredState)) != deliveries || f.notices("Workstream delivered:") != deliveries {
				t.Errorf("evidence %+v rev %d state %s delivery notices %d", outcome, rev, f.feature(), f.notices("Workstream delivered:"))
			}
			if f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || f.documents(DeliveryDocument) != 0 || f.notices("stays assembled until the owner marks it ready again") != 0 {
				t.Fatal("recorded terminal evidence permitted host writes, approval or readiness retry presentation")
			}
		})
	}
}

func TestRecordedTerminalEvidenceSuppressesMutationWithoutObservation(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{OwnPullRequestOutcomeMerged, OwnPullRequestOutcomeClosed} {
		t.Run(outcome, func(t *testing.T) {
			f := newLandFixture(t)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			fixturekit.Must(t, RecordOwnPullRequestOutcome(context.Background(), f.repo, f.clock.Now(), stream, "fixture", 7, outcome))
			result, err := f.controller().ReconcileOwnPullRequest(context.Background(), f.repo, stream, identity, nil)
			fixturekit.Must(t, err)
			if !result.Finished() || result.Disposition != OwnPullRequestDisposition(outcome) || result.Delivered || result.Discrepancy == "" || f.feature() != AssembledState {
				t.Fatalf("recorded terminal evidence without head coverage: %+v", result)
			}
			docs, err := trace.Read[trace.Document](f.repo, stream)
			fixturekit.Must(t, err)
			evidence, err := trace.MemberResolutionFrom(docs)
			fixturekit.Must(t, err)
			if evidence.Resolution(f.feature()) == "merged" {
				t.Fatal("terminal outcome without head coverage declared merge delivery")
			}
		})
	}
}

func TestMarkReadyReconcilesMergedCurrentPush(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", true, "merge-commit"
	report, _, err := LatestFinalReport(f.repo, stream)
	fixturekit.Must(t, err)
	p := &Publisher{S: f.controller(), Repository: f.repo}
	result, err := p.MarkReady(context.Background(), stream, coreadapter.Operation{ID: "publish-1"}, PublishInput{Approval: 1, Style: "commit-per-unit"}, DeliveryApproval{Style: "commit-per-unit", Messages: []workspace.DeliveryMessage{{Message: "Approved"}}}, report, f.cfg)
	fixturekit.Must(t, err)
	outcome, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	t.Logf("result=%+v feature=%s outcome=%+v revision=%d retry notices=%d host writes: update=%d ready=%d create=%d", result, f.feature(), outcome, revision, f.notices("stays assembled until the owner marks it ready again"), f.pulls.Updates, f.pulls.Readies, f.pulls.Creates)
	if f.pulls.Updates != 0 || f.pulls.Readies != 0 || f.pulls.Creates != 0 || f.upstreamBranch() != f.signed {
		t.Fatal("reconciling a merged pull request wrote to the host")
	}
	if result.Outcome != "succeeded" || f.feature() != DeliveredState || outcome.MergeCommit != "merge-commit" || f.notices("stays assembled until the owner marks it ready again") != 0 {
		t.Fatal("the current merged push did not complete delivery with accurate evidence and presentation")
	}
}

func TestFoundOwnPullRequestPreservesMergeCommit(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = true, "merge-commit"
	fixturekit.Must(t, RecordOwnPullRequestOutcomeFromFind(context.Background(), f.repo, f.clock.Now(), stream, "observation", 7, f.pulls.Prs))
	outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if outcome.MergeCommit != "merge-commit" {
		t.Fatalf("merge evidence: %+v", outcome)
	}
}
