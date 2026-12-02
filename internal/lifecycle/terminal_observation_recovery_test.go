package lifecycle_test

import (
	"context"
	"errors"
	"strings"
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

func TestFastMergePollingRepairsRecordedOutcomeWithoutHostLookup(t *testing.T) {
	t.Parallel()
	p := journey.NewPublicationFixture(t, "squash")
	ctx := context.Background()
	p.Pulls.Mu.Lock()
	p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State, p.Pulls.Prs[0].MergeCommit = true, "closed", "merged-tip"
	finds := p.Pulls.Finds
	p.Pulls.Mu.Unlock()
	p.S.Boundary = func(step string) error {
		if step == "own-pr-outcome-recorded" {
			return errors.New("interrupted before delivery")
		}
		return nil
	}
	refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
	if err := refresh.ObserveDraftPullRequests(ctx); err == nil {
		t.Fatal("outcome interruption not reached")
	}
	if p.Feature(t) != intake.AssembledState {
		t.Fatal("delivery completed before interruption")
	}
	outcome, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if outcome.MergeCommit != "merged-tip" || revision != 1 {
		t.Fatalf("recorded outcome=%+v revision=%d", outcome, revision)
	}
	p.Reopen(t)
	p.S.ClearBoundary()
	refresh.Repository = p.Repository
	fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
	fixturekit.Must(t, refresh.Pass(ctx))
	if p.Feature(t) != intake.DeliveredState {
		t.Fatal("recorded matching merge did not resume delivery")
	}
	fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
	fixturekit.Must(t, refresh.Pass(ctx))
	p.Pulls.Mu.Lock()
	defer p.Pulls.Mu.Unlock()
	if p.Pulls.Finds != finds+1 || p.Pulls.Readies+p.Pulls.Updates != 0 {
		t.Fatalf("recovery host effects: finds=%d want=%d ready=%d update=%d", p.Pulls.Finds, finds+1, p.Pulls.Readies, p.Pulls.Updates)
	}
}

func TestMergeCoverageDoesNotRetireWorkAddedAfterCompletion(t *testing.T) {
	t.Parallel()
	for _, newer := range []string{"branch", "review", "publication", "branch during archive"} {
		t.Run(newer, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			ctx := context.Background()
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State, p.Pulls.Prs[0].MergeCommit = true, "closed", "merged-tip"
			p.Pulls.Mu.Unlock()
			refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, refresh.Pass(ctx))
			publication, _, err := delivery.CurrentOwnPublication(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			switch newer {
			case "branch":
				journey.MoveFeature(t, p.ShedFixture, p.Stream, map[string]string{"MORE.md": "unpublished\n"})
			case "review":
				report := p.Report
				report.Commit = "new-review"
				fixturekit.OwnerResolutionDocument(t, p.Repository, p.Stream, delivery.FinalReportDocument, delivery.FinalReportPath, report)
			case "branch during archive":
				p.S.Boundary = func(step string) error {
					if step == "auto-archive-prepared" {
						journey.MoveFeature(t, p.ShedFixture, p.Stream, map[string]string{"MORE.md": "unpublished\n"})
					}
					return nil
				}
			case "publication":
				publication.Status = delivery.PublicationPushing
				publication.Commit = "pending-publication"
				fixturekit.Must(t, p.Publisher().RecordPublication(ctx, p.Stream, publication))
			}
			tip := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			store, _, err := runtime.Open(runtime.Inputs{Config: p.S.Cfg, Workstreams: map[config.ProjectID][]config.WorkstreamID{p.Repository.Project(): {p.Stream}}})
			fixturekit.Must(t, err)
			t.Cleanup(func() { fixturekit.Must(t, store.Close()) })
			p.S.Store = store
			service.InspectForTest(p.S.Core()).SetFixtureStore(store)
			fixturekit.Must(t, (&lifecycle.MergeArchiver{S: p.S.Lifecycle(), Repository: p.Repository}).Pass(ctx))
			if _, archived := intakefixture.ArchiveRecord(t, store, p.Stream); archived {
				t.Fatal("work added after merge was archived")
			}
			evidence, err := lifecycle.ReadMemberEvidence(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			active, err := trace.MemberDocumentsActive(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if evidence.Resolution(p.Feature(t)) != "unresolved" || !active {
				t.Fatal("new work inherited merge coverage")
			}
			if newer == "branch during archive" {
				tip = journey.FeatureTip(t, p.ShedFixture, p.Stream)
			}
			p.S.ClearBoundary()
			p.Reopen(t)
			refresh.Repository = p.Repository
			p.Pulls.Mu.Lock()
			finds := p.Pulls.Finds
			p.Pulls.Mu.Unlock()
			fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
			fixturekit.Must(t, refresh.Pass(ctx))
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Finds != finds || journey.FeatureTip(t, p.ShedFixture, p.Stream) != tip {
				t.Fatal("terminal polling retried or changed unpublished work")
			}
		})
	}
}

func TestTerminalEvidenceDoesNotSuppressAnotherRepositorysSameNumber(t *testing.T) {
	t.Parallel()
	p := journey.NewPublicationFixture(t, "commit-per-unit")
	ctx := context.Background()
	p.Pulls.Mu.Lock()
	p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State, p.Pulls.Prs[0].MergeCommit = true, "closed", "earlier-merge"
	p.Pulls.Mu.Unlock()
	refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
	fixturekit.Must(t, refresh.Pass(ctx))
	publication, _, err := delivery.CurrentOwnPublication(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	publication.Upstream, publication.Fork = "other/project", "other/fork"
	fixturekit.Must(t, p.Publisher().RecordPublication(ctx, p.Stream, publication))
	recorded, err := delivery.RecordedOwnPullRequest(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if recorded.Finished() || recorded.Delivered || recorded.Reconciled {
		t.Fatalf("another identity inherited evidence: %+v", recorded)
	}
	p.Pulls.Mu.Lock()
	p.Pulls.Prs[0].HeadRepository = publication.Fork
	p.Pulls.Prs[0].State, p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].MergeCommit = "open", false, ""
	finds := p.Pulls.Finds
	p.Pulls.Mu.Unlock()
	fixturekit.Must(t, refresh.Pass(ctx))
	op := latestBaseRefreshOperation(t, p.Repository, p.Stream)
	_, err = refresh.Apply(ctx, op)
	fixturekit.Must(t, err)
	p.Pulls.Mu.Lock()
	actual := p.Pulls.Finds
	p.Pulls.Prs[0].State = "closed"
	p.Pulls.Mu.Unlock()
	if actual != finds+1 {
		t.Fatalf("current identity not observed: finds=%d want=%d", actual, finds+1)
	}
	fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
	fixturekit.Must(t, refresh.Pass(ctx))
	op = latestBaseRefreshOperation(t, p.Repository, p.Stream)
	_, err = refresh.Apply(ctx, op)
	fixturekit.Must(t, err)
	outcome, _, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	evidence, err := lifecycle.ReadMemberEvidence(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if outcome.Outcome != delivery.OwnPullRequestOutcomeClosed || outcome.MergeCommit != "" || evidence.Merged() {
		t.Fatalf("current closure inherited the earlier repository's merge: %+v", outcome)
	}

}

func TestDeliveredOwnObservationResumesWithItsTerminalOutcome(t *testing.T) {
	t.Parallel()
	for _, terminal := range []string{"merged", "closed"} {
		t.Run(terminal, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			ctx := context.Background()
			p.Approve(t, nil)
			journey.SettleOperation(t, p.S, p.Repository, p.Stream, p.Request(t), p.Publisher())
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].State, p.Pulls.Prs[0].Merged = "closed", terminal == "merged"
			finds := p.Pulls.Finds
			p.Pulls.Mu.Unlock()
			refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, refresh.Pass(ctx))
			op := latestBaseRefreshOperation(t, p.Repository, p.Stream)
			p.S.Boundary = func(step string) error {
				if step == "own-pr-outcome-recorded" {
					return errors.New("interrupted before observation settles")
				}
				return nil
			}
			if _, err := refresh.Apply(ctx, op); err == nil {
				t.Fatal("outcome interruption not reached")
			}
			p.Reopen(t)
			p.S.ClearBoundary()
			refresh.Repository = p.Repository
			for range 2 {
				result, err := refresh.Apply(ctx, op)
				fixturekit.Must(t, err)
				if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, terminal) {
					t.Fatalf("recorded terminal observation settled inaccurately: %+v", result)
				}
			}
			_, rev, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if rev != 1 {
				t.Fatalf("replay duplicated outcome: revision=%d", rev)
			}
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Finds != finds+1 {
				t.Fatalf("terminal replay looked up the host: finds=%d want=%d", p.Pulls.Finds, finds+1)
			}
		})
	}
}
