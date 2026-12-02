package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/reconcile"

	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestPublicationTerminalEvidenceRetainsOutstandingWork(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"head", "branch", "review", "older identity"} {
		t.Run(variant, func(t *testing.T) {
			f := newLandFixture(t)
			op := queuePublication(t, f, false)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			f.pulls.Prs[0].Merged, f.pulls.Prs[0].State, f.pulls.Prs[0].MergeCommit = true, "closed", "merge-commit"
			switch variant {
			case "head":
				f.pulls.Prs[0].HeadCommit = f.base
			case "branch":
				f.git("-C", f.cfg.Project.Clone, "update-ref", "refs/heads/"+f.branch, f.base)
			case "review":
				f.record(2, f.base, f.base, f.signed, "none")
				fixturekit.Must(t, (&Publisher{S: f.controller(), Repository: f.repo}).RecordPublication(t.Context(), stream, identity))
			case "older identity":
				f.pulls.Prs[0].Number = 6
			}
			before := f.rev(f.cfg.Project.Clone, "refs/heads/"+f.branch)
			record := replayPublication(t, f, f.pulls)
			outcome, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if variant == "older identity" {
				if rev != 0 || record.Result != nil {
					t.Fatalf("older identity settled current operation: %+v %+v", record, outcome)
				}
			} else if record.Result == nil || record.Result.Outcome == "succeeded" || outcome.MergeCommit != "merge-commit" {
				t.Fatalf("uncovered delivery: result=%+v outcome=%+v", record.Result, outcome)
			}
			if f.feature() != AssembledState || f.rev(f.cfg.Project.Clone, "refs/heads/"+f.branch) != before || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 {
				t.Fatalf("outstanding work changed by %s", op.ID)
			}
		})
	}
}

func TestDraftOwnPullRequestReconcilesFinishedDelivery(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		t.Run(fmtCase(false, merged), func(t *testing.T) {
			f := newLandFixture(t)
			f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", merged, "merge-commit"
			a := &FinalReviewer{S: f.controller(), Repository: f.repo}
			for range 2 {
				pr, reason, err := a.OwnPullRequest(t.Context(), f.pulls, stream, "draft-replay", "acme/widgets", "acme/widgets", "main", f.branch)
				fixturekit.Must(t, err)
				if pr != nil || reason == "" {
					t.Fatalf("finished draft lookup: %+v %s", pr, reason)
				}
			}
			outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if merged && (f.feature() != DeliveredState || outcome.MergeCommit != "merge-commit") {
				t.Fatalf("draft terminal observation did not complete matching delivery: %+v %s", outcome, f.feature())
			}
			if !merged && f.feature() != AssembledState {
				t.Fatal("closed draft completed delivery")
			}
		})
	}
}

func TestPublicationGiveUpReconcilesMerge(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	op := queuePublication(t, f, false)
	f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", true, "merge-commit"
	p := &Publisher{S: publicationController(f), Repository: f.repo}
	result, err := p.GiveUp(t.Context(), op, reconcile.GiveUpReason{})
	fixturekit.Must(t, err)
	if result.Outcome != "succeeded" || f.feature() != DeliveredState || f.notices("stays assembled until") != 0 {
		t.Fatalf("terminal give-up: %+v", result)
	}
}

func TestPublicationUsesTerminalResponseEvenWhenObservationFails(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	queuePublication(t, f, false)
	h := &terminalResponseHost{publicationHost: publicationHost{FakePulls: f.pulls, race: "update"}}
	record := replayPublication(t, f, h)
	if record.Result == nil || record.Result.Outcome != "succeeded" || h.Readies != 0 {
		t.Fatalf("terminal response ignored: result=%+v writes=%d/%d", record.Result, h.Updates, h.Readies)
	}
}

type terminalResponseHost struct{ publicationHost }

func (h *terminalResponseHost) Update(ctx context.Context, repo string, n int, u pulls.Update) (pulls.PullRequest, error) {
	pr, err := h.publicationHost.Update(ctx, repo, n, u)
	h.FindErr = errors.New("observation unavailable")
	return pr, err
}

func TestPublicationLostResponseWaitsForTerminalObservation(t *testing.T) {
	t.Parallel()
	for _, race := range []string{"update", "ready"} {
		t.Run(race, func(t *testing.T) {
			f := newLandFixture(t)
			queuePublication(t, f, false)
			h := &lostObservationHost{publicationHost: publicationHost{FakePulls: f.pulls, race: race, lost: true}}
			first := replayPublication(t, f, h)
			_, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if first.Result != nil || rev != 0 || f.feature() != AssembledState {
				t.Fatal("unavailable response manufactured completion")
			}
			f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
			t.Cleanup(func() { f.repo.Close() })
			h.FindErr = nil
			for range 2 {
				f.clock.Advance(time.Second)
				replayPublication(t, f, h)
			}
			outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if outcome.MergeCommit != "merge-commit" || f.feature() != DeliveredState || h.Updates != 1 || h.Readies > 1 || h.Creates != 0 {
				t.Fatalf("lost response replay: %+v writes=%d/%d", outcome, h.Updates, h.Readies)
			}
		})
	}
}

type lostObservationHost struct{ publicationHost }

func (h *lostObservationHost) Update(ctx context.Context, repo string, n int, u pulls.Update) (pulls.PullRequest, error) {
	pr, err := h.publicationHost.Update(ctx, repo, n, u)
	if h.race == "update" {
		h.FindErr = errors.New("observation unavailable")
	}
	return pr, err
}
func (h *lostObservationHost) Ready(ctx context.Context, repo string, n int) (pulls.PullRequest, error) {
	pr, err := h.publicationHost.Ready(ctx, repo, n)
	if h.race == "ready" {
		h.FindErr = errors.New("observation unavailable")
	}
	return pr, err
}

func TestPublicationRefusalRespectsFinishedEvidence(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	op := queuePublication(t, f, false)
	in, err := DecodePublish(op)
	fixturekit.Must(t, err)
	fixturekit.Must(t, RecordOwnPullRequestOutcome(t.Context(), f.repo, f.clock.Now(), stream, "fixture", 7, OwnPullRequestOutcomeClosed))
	p := &Publisher{S: publicationController(f), Repository: f.repo}
	for range 2 {
		_, err := p.Refuse(t.Context(), stream, in, "the current pull request is finished")
		fixturekit.Must(t, err)
	}
	if f.notices("stays assembled until") != 0 || f.notices("will not be changed") != 1 {
		t.Fatal("terminal refusal advertises readiness retry or duplicates notices")
	}
}

func TestDraftObservationFromAnotherRepositoryCannotFinishCurrentDelivery(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.pulls.Prs[0].State, f.pulls.Prs[0].Merged, f.pulls.Prs[0].MergeCommit = "closed", true, "other-repository-merge"
	a := &FinalReviewer{S: f.controller(), Repository: f.repo}
	pr, reason, err := a.OwnPullRequest(t.Context(), f.pulls, stream, "draft-replay", "other/widgets", "acme/widgets", "main", f.branch)
	fixturekit.Must(t, err)
	outcome, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
	fixturekit.Must(t, err)
	if pr != nil || reason == "" || revision != 0 || f.feature() != AssembledState {
		t.Fatalf("foreign repository completed current delivery: %+v reason=%q outcome=%+v state=%s", pr, reason, outcome, f.feature())
	}
}
