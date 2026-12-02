package lifecycle_test

import (
	"context"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

type blockedOwnLookup struct {
	*fixturekit.FakePulls
	branch                       string
	entered, unrelated, canceled chan struct{}
	enter, other, cancel         sync.Once
}

func (h *blockedOwnLookup) Find(ctx context.Context, upstream, fork, branch string) ([]pulls.PullRequest, error) {
	if branch == h.branch {
		h.enter.Do(func() { close(h.entered) })
		<-ctx.Done()
		h.cancel.Do(func() { close(h.canceled) })
		return nil, ctx.Err()
	}
	h.other.Do(func() { close(h.unrelated) })
	return h.FakePulls.Find(ctx, upstream, fork, branch)
}

func TestSlowOwnPullRequestDoesNotBlockOtherWorkstreamObservation(t *testing.T) {
	t.Parallel()
	for _, slowState := range []string{intake.AssembledState, intake.DeliveredState} {
		t.Run(slowState, func(t *testing.T) {
			ctx := context.Background()
			opts, clone := journey.ProjectFixture(t)
			slow := config.WorkstreamID("w_00000000000000000000000000000994")
			fast := config.WorkstreamID("w_00000000000000000000000000000995")
			host := &blockedOwnLookup{FakePulls: &fixturekit.FakePulls{}, branch: intake.FeatureBranch(slow), entered: make(chan struct{}), unrelated: make(chan struct{}), canceled: make(chan struct{})}
			opts.PullRequests = host
			s, c := journey.StartT(t, opts)
			_, err := c.AddProject(ctx, fixturekit.Request(clone))
			fixturekit.Must(t, err)
			repo := s.Sole().Repository
			prepare := func(stream config.WorkstreamID, state string, number int) {
				t.Helper()
				fixturekit.Must(t, repo.CreateWorkstream(ctx, stream, s.Now(), intake.OwnerActor))
				p := api.DeliveryPublication{Push: 1, Status: delivery.PublicationOpened, Upstream: "owner/project", Fork: "owner/fork", Base: "main", Branch: intake.FeatureBranch(stream), Commit: "published-tip", PullRequest: number, Draft: true}
				host.Mu.Lock()
				host.Prs = append(host.Prs, pulls.PullRequest{Number: number, HeadRepository: p.Fork, Head: p.Branch, HeadCommit: p.Commit, Base: p.Base, State: "open", Draft: true})
				host.Mu.Unlock()
				fixturekit.OwnerResolutionDocument(t, repo, stream, delivery.PublicationDocument, delivery.PublicationPath, p)
				h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "ready-for-observation", Revision: 1, Project: repo.Project(), Workstream: stream, At: s.Now(), Actor: intake.OwnerActor, Cause: "fixture"}
				_, err := repo.SetFeatureState(ctx, h, state, "Published workstream awaiting observation")
				fixturekit.Must(t, err)
			}
			prepare(slow, slowState, 7)
			fixturekit.AwaitPollSignal(t, host.entered)
			fastState := intake.DeliveredState
			if slowState == intake.DeliveredState {
				fastState = intake.AssembledState
			}
			prepare(fast, fastState, 8)
			fixturekit.AwaitPollSignal(t, host.unrelated)
			select {
			case <-host.canceled:
				t.Fatal("unrelated observation required releasing the slow lookup")
			default:
			}
			fixturekit.Must(t, s.Close())
			fixturekit.AwaitPollSignal(t, host.canceled)
			host.Mu.Lock()
			defer host.Mu.Unlock()
			if host.Creates+host.Readies+host.Updates != 0 {
				t.Fatal("observing open pull requests wrote to the host")
			}
		})
	}
}
