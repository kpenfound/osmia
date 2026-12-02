package lifecycle_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
)

func TestOwnObservationRetriesUnavailableAtConfiguredCadence(t *testing.T) {
	t.Parallel()
	for _, delivered := range []bool{false, true} {
		for _, failure := range []string{"missing", "failed"} {
			t.Run(fmt.Sprintf("delivered=%v/%s", delivered, failure), func(t *testing.T) {
				p := journey.NewPublicationFixture(t, "commit-per-unit")
				ctx := context.Background()
				if delivered {
					p.Approve(t, nil)
					journey.SettleOperation(t, p.S, p.Repository, p.Stream, p.Request(t), p.Publisher())
				}
				clock := &fixturekit.FixedClock{At: p.S.Now()}
				p.S.Options.Reconciliation.Now = clock.Now
				p.S.Cfg.Project.PullRequestPoll = "3m"
				p.S.Cfg.Projects[0] = p.S.Cfg.Project
				p.Pulls.Mu.Lock()
				prs := p.Pulls.Prs
				if failure == "missing" {
					p.Pulls.Prs = nil
				} else {
					p.Pulls.FindErr = errors.New("host unavailable")
				}
				finds := p.Pulls.Finds
				p.Pulls.Mu.Unlock()
				refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
				observe := func() {
					t.Helper()
					fixturekit.Must(t, refresh.Pass(ctx))
					if delivered {
						op := latestBaseRefreshOperation(t, p.Repository, p.Stream)
						_, err := refresh.Apply(ctx, op)
						fixturekit.Must(t, err)
					}
				}
				observe()
				outcome, rev, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
				fixturekit.Must(t, err)
				if rev != 0 {
					t.Fatalf("unavailable observation supplied terminal evidence: %+v", outcome)
				}
				clock.Advance(3*time.Minute - time.Nanosecond)
				fixturekit.Must(t, refresh.Pass(ctx))
				p.Pulls.Mu.Lock()
				if p.Pulls.Finds != finds+1 {
					t.Fatalf("lookups before cadence=%d want=%d", p.Pulls.Finds, finds+1)
				}
				p.Pulls.Prs, p.Pulls.FindErr = prs, nil
				p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State = true, "closed"
				p.Pulls.Mu.Unlock()
				clock.Advance(time.Nanosecond)
				observe()
				outcome, rev, err = delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
				fixturekit.Must(t, err)
				if rev != 1 || outcome.Outcome != delivery.OwnPullRequestOutcomeMerged {
					t.Fatalf("due observation did not retry: %+v revision=%d", outcome, rev)
				}
				p.Pulls.Mu.Lock()
				defer p.Pulls.Mu.Unlock()
				if p.Pulls.Finds != finds+2 {
					t.Fatalf("due lookups=%d want=%d", p.Pulls.Finds, finds+2)
				}
			})
		}
	}
}
