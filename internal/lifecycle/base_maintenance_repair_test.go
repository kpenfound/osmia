package lifecycle

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestBaseMaintenanceSchedulesIncompleteOwnEvidenceRepair(t *testing.T) {
	t.Parallel()
	cfg, repo, host, refresh, clock := stopFixture(t)
	ctx := context.Background()
	sealStream(t, repo)
	publication := deliverWithPullRequest(t, repo, cfg, 42)
	before, err := repo.WorkstreamBase(stream)
	must(t, err)
	if before.Base == "" {
		t.Fatal("fixture requires an unresolved base dependency")
	}
	refresh.S.MaintenanceBoundary = delivery.New(delivery.Dependencies{
		Now: clock.Now, About: refresh.S.About, PullRequests: host,
	}).MaintenanceBoundary
	must(t, delivery.RecordOwnPullRequestOutcome(ctx, repo, clock.Now(), stream, "legacy", 42, delivery.OwnPullRequestOutcomeMerged))
	host.Prs = []pulls.PullRequest{{Number: 42, State: "closed", Merged: true, Head: publication.Branch, HeadRepository: publication.Fork, HeadCommit: "unpublished-head", Base: publication.Base, MergeCommit: "merged-tip"}}
	must(t, refresh.Pass(ctx))
	op := actionOperation(t, repo, stream, BaseRefreshAction)
	in, err := refresh.Input(op)
	must(t, err)
	if !in.OwnOnly {
		t.Error("incomplete terminal evidence scheduled dependency maintenance instead of own-PR repair")
	}
	result, err := refresh.Apply(ctx, op)
	must(t, err)
	recorded, err := delivery.RecordedOwnPullRequest(repo, stream)
	must(t, err)
	if result.Outcome != "succeeded" || !recorded.Finished() || !recorded.Reconciled || recorded.Covered || recorded.Delivered || recorded.Discrepancy == "" || host.Finds != 1 {
		t.Fatalf("scheduled repair did not classify outstanding work: result=%+v recorded=%+v lookups=%d", result, recorded, host.Finds)
	}
	reopened := fixturekit.ReopenPublication(t, repo, cfg.Root, cfg.Project)
	t.Cleanup(func() { reopened.Close() })
	refresh.Repository = reopened
	for range 2 {
		jump(clock, clock.Now().Add(11*time.Minute))
		must(t, refresh.Pass(ctx))
	}
	outcome, _, err := delivery.OwnPullRequestOutcomeAt(reopened, stream)
	must(t, err)
	after, err := reopened.WorkstreamBase(stream)
	must(t, err)
	if after != before || host.Finds != 1 || host.Updates+host.Readies+host.Creates != 0 || fixturekit.OperationCount(t, reopened, stream, BaseRefreshAction) != 1 || outcome.MergeCommit != "merged-tip" {
		t.Fatal("repair repeated host effects, changed dependency or lost merge evidence")
	}
	if _, revision, err := BaseObservationAt(reopened, stream); err != nil || revision != 0 {
		t.Fatalf("repair claimed dependency integration: revision=%d err=%v", revision, err)
	}
	if strings.Contains(result.Evidence, "delivered") {
		t.Fatalf("uncovered terminal evidence claimed delivery: %+v", result)
	}
}
