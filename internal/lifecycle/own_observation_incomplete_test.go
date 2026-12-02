package lifecycle_test

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
)

func TestTerminalObservationRepairsMissingHeadEvidenceAtCadence(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"head", "base"} {
		t.Run(missing, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			ctx := context.Background()
			identity, _, err := delivery.CurrentOwnPublication(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			p.Pulls.Mu.Lock()
			finds := p.Pulls.Finds
			p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State, p.Pulls.Prs[0].MergeCommit = true, "closed", "merged-tip"
			p.Pulls.SyncHead = false
			if missing == "head" {
				p.Pulls.Prs[0].HeadCommit = ""
			} else {
				p.Pulls.Prs[0].Base = ""
			}
			p.Pulls.Mu.Unlock()
			refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, refresh.ObserveDraftPullRequests(ctx))
			result, err := delivery.RecordedOwnPullRequest(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if !result.Finished() || result.Reconciled || result.Covered || p.Feature(t) != intake.AssembledState {
				t.Fatalf("incomplete terminal observation not repairable: %+v state=%s", result, p.Feature(t))
			}
			p.Reopen(t)
			refresh.Repository = p.Repository
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].HeadCommit, p.Pulls.Prs[0].Base = identity.Commit, identity.Base
			p.Pulls.Mu.Unlock()
			fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
			fixturekit.Must(t, refresh.ObserveDraftPullRequests(ctx))
			result, err = delivery.RecordedOwnPullRequest(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			outcome, _, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if !result.Delivered || !result.Reconciled || outcome.MergeCommit != "merged-tip" {
				t.Fatalf("matching terminal head did not repair delivery: %+v outcome=%+v", result, outcome)
			}
			fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
			fixturekit.Must(t, refresh.Pass(ctx))
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Finds != finds+2 || p.Pulls.Readies+p.Pulls.Updates != 0 {
				t.Fatalf("repair lookups=%d want=%d writes=%d", p.Pulls.Finds, finds+2, p.Pulls.Readies+p.Pulls.Updates)
			}
		})
	}
}

func TestLegacyOwnOutcomeRepairsCoverageAtScheduledObservation(t *testing.T) {
	t.Parallel()
	for _, state := range []string{intake.AssembledState, intake.DeliveredState} {
		t.Run(state, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			ctx := context.Background()
			if state == intake.DeliveredState {
				p.Approve(t, nil)
				journey.SettleOperation(t, p.S, p.Repository, p.Stream, p.Request(t), p.Publisher())
			}
			identity, _, err := delivery.CurrentOwnPublication(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			fixturekit.Must(t, delivery.RecordOwnPullRequestOutcome(ctx, p.Repository, p.S.Now(), p.Stream, "legacy-observation", identity.PullRequest, delivery.OwnPullRequestOutcomeMerged))
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State, p.Pulls.Prs[0].MergeCommit = true, "closed", "merged-tip"
			finds := p.Pulls.Finds
			writes := p.Pulls.Creates + p.Pulls.Readies + p.Pulls.Updates
			p.Pulls.Mu.Unlock()
			p.Reopen(t)
			recorded, err := delivery.RecordedOwnPullRequest(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if !recorded.Finished() || recorded.Reconciled || recorded.Covered {
				t.Fatalf("legacy evidence supplied coverage or lost terminal suppression: %+v", recorded)
			}
			refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, refresh.Pass(ctx))
			if state == intake.DeliveredState {
				_, err := refresh.Apply(ctx, latestBaseRefreshOperation(t, p.Repository, p.Stream))
				fixturekit.Must(t, err)
			}
			recorded, err = delivery.RecordedOwnPullRequest(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			outcome, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if !recorded.Delivered || !recorded.Reconciled || outcome.MergeCommit != "merged-tip" || revision != 2 {
				t.Fatalf("legacy merge did not acquire current coverage: %+v outcome=%+v revision=%d", recorded, outcome, revision)
			}
			p.Reopen(t)
			refresh.Repository = p.Repository
			for range 2 {
				fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
				fixturekit.Must(t, refresh.Pass(ctx))
			}
			_, revision, err = delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Finds != finds+1 || p.Pulls.Creates+p.Pulls.Readies+p.Pulls.Updates != writes || revision != 2 {
				t.Fatalf("legacy repair repeated effects: finds=%d want=%d writes=%d want=%d revision=%d", p.Pulls.Finds, finds+1, p.Pulls.Creates+p.Pulls.Readies+p.Pulls.Updates, writes, revision)
			}
		})
	}
}
