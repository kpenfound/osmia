package lifecycle_test

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestAssembledPollingReconcilesFastMerge(t *testing.T) {
	t.Parallel()
	p := journey.NewPublicationFixture(t, "squash")
	ctx := context.Background()
	refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
	fixturekit.Must(t, refresh.ObserveDraftPullRequests(ctx))
	p.Pulls.Mu.Lock()
	before := p.Pulls.Finds
	writes := p.Pulls.Readies + p.Pulls.Creates + p.Pulls.Updates
	p.Pulls.Prs[0].State, p.Pulls.Prs[0].Draft, p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].MergeCommit = "closed", false, true, "host-merge"
	number := p.Pulls.Prs[0].Number
	p.Pulls.Mu.Unlock()
	fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
	fixturekit.Must(t, refresh.ObserveDraftPullRequests(ctx))
	outcome, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	evidence, err := lifecycle.ReadMemberEvidence(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if p.Feature(t) != intake.DeliveredState || outcome.PullRequest != number || outcome.MergeCommit != "host-merge" || revision != 1 || evidence.Resolution(p.Feature(t)) != "merged" {
		t.Fatalf("fast merge: state=%s outcome=%+v revision=%d evidence=%+v", p.Feature(t), outcome, revision, evidence)
	}
	if _, ready, err := delivery.ReadyAt(p.Repository, p.Stream); err != nil || ready {
		t.Fatalf("merge requested readiness: ready=%v err=%v", ready, err)
	}
	p.Reopen(t)
	refresh.Repository = p.Repository
	for range 2 {
		fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
		fixturekit.Must(t, refresh.Pass(ctx))
	}
	p.Pulls.Mu.Lock()
	defer p.Pulls.Mu.Unlock()
	if p.Pulls.Finds != before+1 || p.Pulls.Readies+p.Pulls.Creates+p.Pulls.Updates != writes {
		t.Fatalf("terminal replay: finds=%d want=%d writes=%d want=%d", p.Pulls.Finds, before+1, p.Pulls.Readies+p.Pulls.Creates+p.Pulls.Updates, writes)
	}
	transitions, err := trace.Read[trace.Transition](p.Repository, p.Stream)
	fixturekit.Must(t, err)
	deliveries := 0
	for _, tr := range transitions {
		if tr.Subject == trace.FeatureSubject && tr.To == intake.DeliveredState {
			deliveries++
		}
	}
	if deliveries != 1 {
		t.Fatalf("delivery transitions=%d", deliveries)
	}
}

func TestMergedDeliveryPresentationUsesRecordedEvidence(t *testing.T) {
	t.Parallel()
	p := journey.NewPublicationFixture(t, "commit-per-unit")
	p.Pulls.Mu.Lock()
	p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].State = true, "closed"
	p.Pulls.Mu.Unlock()
	fixturekit.Must(t, (&journey.BaseRefresher{S: p.S, Repository: p.Repository}).Pass(context.Background()))
	p.Pulls.Mu.Lock()
	finds := p.Pulls.Finds
	p.Pulls.Mu.Unlock()
	for range 2 {
		view, apiErr := p.S.WorkstreamStatus(string(p.Stream))
		if apiErr != nil || (view.State == nil || *view.State != intake.DeliveredState) {
			t.Fatalf("recorded status=%+v error=%v", view, apiErr)
		}
		p.S.StatusList()
		if _, apiErr := p.S.DeliveryPresentation(context.Background(), string(p.Stream)); apiErr != nil {
			t.Fatal(apiErr)
		}
		active, err := trace.MemberDocumentsActive(p.Repository, p.Stream)
		fixturekit.Must(t, err)
		if active {
			t.Fatal("covered merged delivery kept member documents active")
		}
	}
	p.Pulls.Mu.Lock()
	defer p.Pulls.Mu.Unlock()
	if p.Pulls.Finds != finds {
		t.Fatal("ordinary reads looked up the host")
	}
}
