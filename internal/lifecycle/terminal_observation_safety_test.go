package lifecycle_test

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestOwnPollingPreservesUnpublishedWorkAndStopsTerminalLookups(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"assembled head mismatch", "assembled newer work", "delivered head mismatch", "delivered newer work", "closed"} {
		t.Run(name, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			ctx := context.Background()
			delivered := name == "delivered head mismatch" || name == "delivered newer work"
			if delivered {
				p.Approve(t, nil)
				journey.SettleOperation(t, p.S, p.Repository, p.Stream, p.Request(t), p.Publisher())
			}
			newer := name == "assembled newer work" || name == "delivered newer work"
			if newer {
				journey.MoveFeature(t, p.ShedFixture, p.Stream, map[string]string{"MORE.md": "unpublished work\n"})
			}
			tip := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].State = "closed"
			p.Pulls.Prs[0].Draft = false
			p.Pulls.Prs[0].Merged = name != "closed"
			p.Pulls.Prs[0].MergeCommit = "finished-merge"
			if !newer {
				p.Pulls.Prs[0].HeadCommit = "other-head"
			}
			writes := p.Pulls.Updates + p.Pulls.Creates + p.Pulls.Readies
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
			if rev != 1 || outcome.PullRequest == 0 {
				t.Fatalf("terminal evidence=%+v revision=%d", outcome, rev)
			}
			if !delivered && p.Feature(t) != intake.AssembledState {
				t.Fatalf("uncovered work completed: %s", p.Feature(t))
			}
			transitions, err := trace.Read[trace.Transition](p.Repository, p.Stream)
			fixturekit.Must(t, err)
			notices := 0
			for _, tr := range transitions {
				if tr.Cause == "own-pr-reconciliation" && tr.Subject == trace.OperationNoticeSubject {
					notices++
				}
			}
			if notices != 1 {
				t.Errorf("discrepancy notices=%d", notices)
			}
			store, _, err := runtime.Open(runtime.Inputs{Config: p.S.Cfg, Workstreams: map[config.ProjectID][]config.WorkstreamID{p.Repository.Project(): {p.Stream}}})
			fixturekit.Must(t, err)
			t.Cleanup(func() { fixturekit.Must(t, store.Close()) })
			p.S.Store = store
			service.InspectForTest(p.S.Core()).SetFixtureStore(store)
			fixturekit.Must(t, (&lifecycle.MergeArchiver{S: p.S.Lifecycle(), Repository: p.Repository}).Pass(ctx))
			if a, found := intakefixture.ArchiveRecord(t, p.S.Store, p.Stream); found {
				t.Fatalf("unpublished work archived: %+v", a)
			}
			p.Pulls.Mu.Lock()
			finds := p.Pulls.Finds
			p.Pulls.Mu.Unlock()
			p.Reopen(t)
			refresh.Repository = p.Repository
			for range 2 {
				fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
				fixturekit.Must(t, refresh.Pass(ctx))
			}
			if tip != journey.FeatureTip(t, p.ShedFixture, p.Stream) {
				t.Fatal("unpublished branch changed")
			}
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Finds != finds || p.Pulls.Updates+p.Pulls.Creates+p.Pulls.Readies != writes {
				t.Fatalf("terminal observation repeated: finds=%d want=%d writes=%d want=%d", p.Pulls.Finds, finds, p.Pulls.Updates+p.Pulls.Creates+p.Pulls.Readies, writes)
			}
		})
	}
}
