package lifecycle_test

import (
	"context"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
)

type changedOwnIdentity struct {
	*fixturekit.FakePulls
	once   sync.Once
	change func()
}

func (h *changedOwnIdentity) Find(ctx context.Context, upstream, fork, branch string) ([]pulls.PullRequest, error) {
	found, err := h.FakePulls.Find(ctx, upstream, fork, branch)
	h.once.Do(h.change)
	return found, err
}

func TestDraftObservationRetainsTheIdentityItLookedUp(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"merged", "ready"} {
		t.Run(outcome, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			ctx := context.Background()
			current, _, err := delivery.CurrentOwnPublication(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].Draft = false
			if outcome == "merged" {
				p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State = true, "closed"
			}
			writes := p.Pulls.Creates + p.Pulls.Readies + p.Pulls.Updates
			p.Pulls.Mu.Unlock()
			host := &changedOwnIdentity{FakePulls: p.Pulls, change: func() {
				current.Upstream = "other/project"
				fixturekit.Must(t, p.Publisher().RecordPublication(ctx, p.Stream, current))
				p.Pulls.Mu.Lock()
				p.Pulls.Prs[0].State, p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].Draft = "open", false, true
				p.Pulls.Mu.Unlock()
			}}
			p.S.Options.PullRequests = host
			fixturekit.Must(t, (&journey.BaseRefresher{S: p.S, Repository: p.Repository}).ObserveDraftPullRequests(ctx))
			recorded, rev, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if p.Feature(t) != intake.AssembledState || rev != 0 {
				t.Fatalf("observation of an earlier repository completed current work: state=%s outcome=%+v revision=%d", p.Feature(t), recorded, rev)
			}
			if _, ready, err := delivery.ReadyAt(p.Repository, p.Stream); err != nil || ready {
				t.Fatalf("earlier identity supplied readiness: ready=%v err=%v", ready, err)
			}
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Creates+p.Pulls.Readies+p.Pulls.Updates != writes {
				t.Fatal("stale observation wrote to the host")
			}
		})
	}
}
