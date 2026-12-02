package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestQueuedMaintenancePreservesVerifiedMergeAcrossReload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLandFixture(t)
	f.transition("delivered", AssembledState, DeliveredState)
	var queued []coreadapter.Operation
	for review := 2; review <= 3; review++ {
		transition, event := FinalReviewIDs(review)
		input, err := json.Marshal(FinalReviewInput{Maintenance: true, Review: review, Commit: f.signed, Seal: 1, Spec: 1, Plan: 1, Charter: 1})
		fixturekit.Must(t, err)
		op := coreadapter.Operation{ID: trace.OperationID(f.repo.Project(), stream, event), Boundary: coreadapter.RunnerBoundary, Action: deliveryReviewAction, Input: input}
		state, err := f.repo.Workflow(stream, FinalReviewSubject)
		fixturekit.Must(t, err)
		_, err = f.repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version,
			Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: transition, Revision: 1, Project: f.repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: FinalReviewActor, Cause: "fixture"}, Subject: FinalReviewSubject, From: state.Value, To: fmt.Sprintf("requested-%d", review), Reason: "queued maintenance review"},
			Events:     []trace.Event{{ID: event, Kind: deliveryReviewAction, Body: "Run queued maintenance", Operation: &op}}})
		fixturekit.Must(t, err)
		queued = append(queued, op)
	}
	f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", true, "merge-commit"
	f.pulls.Statuses = func(context.Context, string, string) (pulls.CommitStatuses, error) {
		t.Error("obsolete maintenance requested checks")
		return pulls.CommitStatuses{}, errors.New("obsolete checks")
	}
	for i, op := range queued {
		reviewer := &FinalReviewer{S: f.controller(), Repository: f.repo}
		result := intakefixture.SettleOperation(t, f.clock.Now(), FinalReviewActor, f.repo, stream, op, reviewer)
		if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") {
			t.Fatalf("queued maintenance %d did not settle as obsolete: %+v", i, result)
		}
		if i == 0 {
			if f.pulls.Finds != 1 || f.notices("current work is not confirmed delivered") != 0 {
				t.Fatalf("matching live merge: lookups=%d discrepancies=%d", f.pulls.Finds, f.notices("current work is not confirmed delivered"))
			}
			f.pulls.FindErr = errors.New("terminal evidence must avoid another host lookup")
		}
		f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
		t.Cleanup(func() { f.repo.Close() })
	}
	ops, err := f.repo.Operations(stream)
	fixturekit.Must(t, err)
	settled := 0
	for _, record := range ops {
		if record.Operation.Action == deliveryReviewAction {
			settled++
			if record.Result == nil || record.Result.Outcome != "succeeded" || !strings.Contains(record.Result.Evidence, "obsolete") {
				t.Errorf("reload lost the obsolete maintenance result: %+v", record)
			}
		}
	}
	if settled != len(queued) {
		t.Errorf("reload retained %d maintenance operations, want %d", settled, len(queued))
	}
	outcome, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if outcome.PullRequest != 7 || outcome.Outcome != OwnPullRequestOutcomeMerged || outcome.MergeCommit != "merge-commit" || revision != 1 {
		t.Errorf("merge evidence changed: %+v revision=%d", outcome, revision)
	}
	if f.pulls.Finds != 1 || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || f.rev(f.cfg.Project.Clone, f.branch) != f.signed {
		t.Errorf("obsolete maintenance performed host activity or changed branches: lookups=%d updates=%d readies=%d creates=%d", f.pulls.Finds, f.pulls.Updates, f.pulls.Readies, f.pulls.Creates)
	}
	reports, err := FinalReports(f.repo, stream)
	fixturekit.Must(t, err)
	if len(reports) != 1 || f.feature() != DeliveredState {
		t.Errorf("obsolete maintenance changed delivery: reports=%d state=%s", len(reports), f.feature())
	}
	if len(f.transitions(DeliveredState)) != 0 || f.notices("Workstream delivered:") != 0 {
		t.Error("queued maintenance duplicated the recorded delivery")
	}
	if count := f.notices("current work is not confirmed delivered"); count != 0 {
		t.Errorf("unchanged verified merge acquired %d discrepancy notices across maintenance boundaries and reload", count)
	}
}

func TestMaintenanceBoundaryRepairsCoveredDeliveryAcrossReload(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"own-pr-outcome-recorded", "own-pr-delivered"} {
		t.Run(step, func(t *testing.T) {
			f := newLandFixture(t)
			ctx := context.Background()
			f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", true, "merge-commit"
			interrupted := errors.New("interrupted completion")
			f.hook(step, func() error { return interrupted })
			if _, err := f.controller().MaintenanceBoundary(ctx, f.repo, stream); !errors.Is(err, interrupted) {
				t.Fatalf("completion interruption: %v", err)
			}
			f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
			t.Cleanup(func() { f.repo.Close() })
			recorded, err := RecordedOwnPullRequest(f.repo, stream)
			fixturekit.Must(t, err)
			if !recorded.Finished() || !recorded.Reconciled || !recorded.Covered {
				t.Fatalf("interruption lost repair evidence: %+v", recorded)
			}
			f.pulls.FindErr = errors.New("covered replay must remain local")
			for range 2 {
				reason, err := f.controller().MaintenanceBoundary(ctx, f.repo, stream)
				fixturekit.Must(t, err)
				if !strings.Contains(reason, "obsolete") {
					t.Fatalf("covered replay permitted maintenance: %s", reason)
				}
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
			}
			outcome, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if f.feature() != DeliveredState || len(f.transitions(DeliveredState)) != 1 || f.notices("Workstream delivered:") != 1 || f.notices("current work is not confirmed delivered") != 0 || revision != 1 || outcome.MergeCommit != "merge-commit" {
				t.Fatalf("replay did not repair delivery once: state=%s outcome=%+v revision=%d", f.feature(), outcome, revision)
			}
			if f.pulls.Finds != 1 || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || f.rev(f.cfg.Project.Clone, f.branch) != f.signed {
				t.Fatal("covered repair performed host activity or changed the feature branch")
			}
		})
	}
}

func TestMaintenanceBoundaryPreservesIncompleteTerminalEvidence(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"legacy", "head", "base"} {
		t.Run(missing, func(t *testing.T) {
			f := newLandFixture(t)
			ctx := context.Background()
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			pr := f.pulls.Prs[0]
			pr.State, pr.Merged, pr.MergeCommit = "closed", true, "merge-commit"
			if missing == "legacy" {
				fixturekit.Must(t, RecordOwnPullRequestOutcome(ctx, f.repo, f.clock.Now(), stream, "legacy", pr.Number, OwnPullRequestOutcomeMerged))
			} else {
				if missing == "head" {
					pr.HeadCommit = ""
				} else {
					pr.Base = ""
				}
				_, err := f.controller().ReconcileOwnPullRequest(ctx, f.repo, stream, identity, &pr)
				fixturekit.Must(t, err)
			}
			for range 2 {
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
				s := f.controller()
				s.PullRequests = nil
				reason, err := s.MaintenanceBoundary(ctx, f.repo, stream)
				fixturekit.Must(t, err)
				recorded, err := RecordedOwnPullRequest(f.repo, stream)
				fixturekit.Must(t, err)
				if !strings.Contains(reason, "obsolete") || !recorded.Finished() || recorded.Reconciled || recorded.Covered || recorded.Delivered || f.feature() != AssembledState {
					t.Fatalf("incomplete evidence was discarded or claimed delivery: reason=%s recorded=%+v", reason, recorded)
				}
			}
			if f.pulls.Finds+f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || len(f.transitions(DeliveredState)) != 0 {
				t.Fatal("incomplete evidence allowed host activity or completed delivery")
			}
		})
	}
}

func TestMaintenanceBoundaryRetainsNewWorkAfterVerifiedMerge(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	ctx := context.Background()
	f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", true, "merge-commit"
	_, err := f.controller().MaintenanceBoundary(ctx, f.repo, stream)
	fixturekit.Must(t, err)
	f.git("-C", f.cfg.Project.Clone, "checkout", "--quiet", f.branch)
	f.write(f.cfg.Project.Clone, "unpublished.txt", "keep this work\n")
	f.commit(f.cfg.Project.Clone, "Additional work")
	head := f.rev(f.cfg.Project.Clone, f.branch)
	f.pulls.FindErr = errors.New("a finished PR cannot deliver newer work")
	for range 2 {
		f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
		t.Cleanup(func() { f.repo.Close() })
		reason, err := f.controller().MaintenanceBoundary(ctx, f.repo, stream)
		fixturekit.Must(t, err)
		recorded, err := RecordedOwnPullRequest(f.repo, stream)
		fixturekit.Must(t, err)
		if !strings.Contains(reason, "obsolete") || !recorded.Finished() || !recorded.Reconciled || recorded.Covered || recorded.Delivered || recorded.Discrepancy == "" {
			t.Fatalf("new work inherited merge coverage: reason=%s recorded=%+v", reason, recorded)
		}
	}
	outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if f.notices("current work is not confirmed delivered") != 1 || f.pulls.Finds != 1 || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || f.rev(f.cfg.Project.Clone, f.branch) != head || outcome.MergeCommit != "merge-commit" || len(f.transitions(DeliveredState)) != 1 {
		t.Fatal("maintenance lost new work, merge evidence or stable discrepancy presentation")
	}
}

func TestMaintenanceBoundaryObservesChangedPublicationIdentity(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"number", "repository"} {
		t.Run(changed, func(t *testing.T) {
			f := newLandFixture(t)
			ctx := context.Background()
			f.pulls.Prs[0].State, f.pulls.Prs[0].Merged = "closed", true
			_, err := f.controller().MaintenanceBoundary(ctx, f.repo, stream)
			fixturekit.Must(t, err)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			if changed == "number" {
				identity.PullRequest++
			} else {
				identity.Upstream, identity.Fork = "other/project", "other/fork"
			}
			fixturekit.Must(t, (&Publisher{S: f.controller(), Repository: f.repo}).RecordPublication(ctx, stream, identity))
			f.pulls.Prs[0].Number, f.pulls.Prs[0].HeadRepository = identity.PullRequest, identity.Fork
			f.pulls.Prs[0].State, f.pulls.Prs[0].Merged = "open", false
			f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
			t.Cleanup(func() { f.repo.Close() })
			reason, err := f.controller().MaintenanceBoundary(ctx, f.repo, stream)
			fixturekit.Must(t, err)
			recorded, err := RecordedOwnPullRequest(f.repo, stream)
			fixturekit.Must(t, err)
			if reason != "" || recorded.Finished() || recorded.Covered || recorded.Delivered || f.pulls.Finds != 2 {
				t.Fatalf("earlier merge suppressed current maintenance: reason=%s recorded=%+v finds=%d", reason, recorded, f.pulls.Finds)
			}
		})
	}
}
