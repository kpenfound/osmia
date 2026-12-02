package executionjourney

import (
	"context"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
)

type mergedDraftHost struct{ *fixturekit.FakePulls }

func (h *mergedDraftHost) Create(ctx context.Context, repo string, n pulls.New) (pulls.PullRequest, error) {
	pr, err := h.FakePulls.Create(ctx, repo, n)
	if err != nil {
		return pr, err
	}
	h.Prs[0].State, h.Prs[0].Merged, h.Prs[0].MergeCommit = "closed", true, "draft-merge-commit"
	return h.Prs[0], nil
}

func TestDraftMergeDuringCreationRetainsTerminalEvidence(t *testing.T) {
	t.Parallel()
	p := journey.NewUnpushedPublicationFixture(t, "commit-per-unit", "")
	h := &mergedDraftHost{FakePulls: p.Pulls}
	p.S.Options.PullRequests = h
	reason, err := p.TryPublishDraft(t)
	fixturekit.Must(t, err)
	outcome, _, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if outcome.PullRequest != h.Prs[0].Number || outcome.Outcome != delivery.OwnPullRequestOutcomeMerged || outcome.MergeCommit != "draft-merge-commit" || !strings.Contains(reason, "was pushed") {
		t.Fatalf("draft creation merge lost evidence: %+v reason=%q", outcome, reason)
	}
	if p.Feature(t) != intake.AssembledState || h.Creates != 1 || h.Readies != 0 || h.Updates != 0 {
		t.Fatal("draft merge manufactured delivery or repeated writes")
	}
}
