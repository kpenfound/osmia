package lifecycle_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

type resolutionDispositionHost struct {
	*fixturekit.FakePulls
	result     pulls.PullRequest
	err        error
	choice     string
	repository string
	number     int
}

func (h *resolutionDispositionHost) Draft(_ context.Context, repository string, number int) (pulls.PullRequest, error) {
	h.choice, h.repository, h.number = "draft", repository, number
	return h.result, h.err
}

func (h *resolutionDispositionHost) Close(_ context.Context, repository string, number int) (pulls.PullRequest, error) {
	h.choice, h.repository, h.number = "close", repository, number
	return h.result, h.err
}

func TestResolutionHostCancellationDisposition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := pulls.PullRequest{Number: 102, State: "open", Head: "feature", HeadRepository: "owner/repo", Base: "main", HeadCommit: "current"}
	failure := errors.New("disposition unavailable")
	for _, choice := range []string{"draft", "close"} {
		for _, outcome := range []string{"success", "error", "merged"} {
			t.Run(choice+"/"+outcome, func(t *testing.T) {
				result := open
				if outcome == "merged" {
					result.State, result.Merged, result.MergeCommit = "closed", true, "merge"
				} else if choice == "close" {
					result.State = "closed"
				} else {
					result.Draft = true
				}
				host := &resolutionDispositionHost{FakePulls: &fixturekit.FakePulls{}, result: result}
				if outcome == "error" {
					host.err = failure
				}
				wrapped := &resolutionDeliveryPulls{resolutionHost: host, observations: map[resolutionPullRequestKey]pulls.PullRequest{}}
				wrapped.seed(api.DeliveryPublication{Upstream: "upstream/repo", Fork: open.HeadRepository, Branch: open.Head, PullRequest: open.Number, Base: open.Base, Commit: open.HeadCommit})
				disposition, ok := any(wrapped).(pulls.CancellationClient)
				if !ok {
					t.Fatal("resolution host lost cancellation support")
				}
				var got pulls.PullRequest
				var err error
				if choice == "close" {
					got, err = disposition.Close(ctx, "upstream/repo", 102)
				} else {
					got, err = disposition.Draft(ctx, "upstream/repo", 102)
				}
				if got != result || err != host.err || host.choice != choice || host.repository != "upstream/repo" || host.number != 102 {
					t.Fatalf("disposition response or request changed: got=%+v err=%v host=%+v", got, err, host)
				}
				expected := result
				if outcome == "error" {
					expected = open
				}
				found, err := wrapped.Find(ctx, "upstream/repo", open.HeadRepository, open.Head)
				fixturekit.Must(t, err)
				if !slices.Equal(found, []pulls.PullRequest{expected}) {
					t.Fatalf("observation after disposition: got=%+v want=%+v", found, expected)
				}
				host.Prs = []pulls.PullRequest{open}
				found, err = wrapped.Find(ctx, "upstream/repo", open.HeadRepository, open.Head)
				fixturekit.Must(t, err)
				if !slices.Equal(found, host.Prs) {
					t.Fatalf("scripted observation lost precedence: %+v", found)
				}
				host.FindErr = failure
				if _, err := wrapped.Find(ctx, "upstream/repo", open.HeadRepository, open.Head); err != failure {
					t.Fatalf("lookup failure lost precedence: %v", err)
				}
			})
		}
	}
}
