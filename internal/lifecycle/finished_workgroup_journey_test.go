package lifecycle_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestServiceWorkgroupOwnMergeSettlesMaintenanceAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"own merge first", "queued follow-up", "queued final review", "queued publication"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var armed, reached atomic.Bool
			a := newArchivedUpstreamAt(t, func(ctx context.Context, step string) error {
				if step == "auto-archive-selected" {
					return errors.New("archive held for operation replay assertions")
				}
				matches := phase == "queued follow-up" && strings.HasPrefix(step, "mason-implementing:") && strings.Contains(step, ":dependency-update-") ||
					phase == "queued final review" && step == "final-rebase-recorded" ||
					phase == "queued publication" && step == "publish-recorded"
				if armed.Load() && matches {
					reached.Store(true)
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			f := a.f
			defer f.Stop(t)
			_, draft := a.publishDependentDraft(t)
			a.host.Mu.Lock()
			initialWrites := a.host.Creates + a.host.Updates + a.host.Readies + a.host.Closes
			a.host.Mu.Unlock()
			var approved api.DeliveryApproval
			finishOwn := func() {
				a.host.Mu.Lock()
				defer a.host.Mu.Unlock()
				found := false
				for i := range a.host.Prs {
					if a.host.Prs[i].Number == draft.PullRequest {
						a.host.Prs[i].Merged, a.host.Prs[i].State, a.host.Prs[i].MergeCommit = true, "closed", "dependent-merge"
						found = true
					}
				}
				if !found {
					t.Fatal("dependent PR is absent")
				}
			}
			if phase == "own merge first" {
				finishOwn()
				journey.LifecycleAwait(t, f, "own merge before incoming merge", func() bool {
					recorded, err := delivery.RecordedOwnPullRequest(a.dependent(t), f.Stream2)
					fixturekit.Must(t, err)
					return recorded.Finished()
				})
			}
			a.mergeUpstream(t)
			f.Stop(t)
			a.interrupt.Store(false)
			armed.Store(phase != "own merge first")
			f.Start(t)
			if phase == "queued publication" {
				fresh := a.awaitReview(t, 3)
				if !fresh.Maintenance || fresh.Report.EdgeResolved == "" {
					t.Fatalf("update presentation lacks maintenance provenance: %+v", fresh)
				}
				pending, err := followup.Read(a.dependent(t), f.Stream2)
				fixturekit.Must(t, err)
				if len(pending) == 0 {
					t.Fatal("maintenance lacks dependency follow-up")
				}
				for _, update := range pending {
					state, err := a.dependent(t).Workflow(f.Stream2, trace.UnitSubject(update.Unit.ID))
					fixturekit.Must(t, err)
					if state.Value != intake.UnitMerged {
						t.Fatalf("maintenance review precedes landed follow-up: %+v", state)
					}
				}
				reviews, err := a.dependent(t).Operations(f.Stream2)
				fixturekit.Must(t, err)
				reviewFound := false
				for _, review := range reviews {
					if review.Operation.ID != fresh.Report.Operation {
						continue
					}
					in, err := delivery.DecodeFinalReview(review.Operation)
					fixturekit.Must(t, err)
					if review.Operation.Action != lifecycle.DeliveryReviewAction || !in.Maintenance || in.EdgeResolved != fresh.Report.EdgeResolved || in.Review != fresh.Report.Review || review.Result == nil || review.Result.Outcome != "succeeded" {
						t.Fatalf("Update pull request lacks completed maintenance review: %+v input=%+v", review, in)
					}
					reviewFound = true
				}
				if !reviewFound {
					t.Fatal("Update pull request names no recorded final review")
				}
				a.host.Mu.Lock()
				writes := a.host.Creates + a.host.Updates + a.host.Readies + a.host.Closes
				a.host.Mu.Unlock()
				if writes != initialWrites {
					t.Fatal("maintenance escaped its fresh delivery approval")
				}
				approved = a.approve(t, fresh)
			}
			if phase != "own merge first" {
				journey.LifecycleAwait(t, f, "queued maintenance boundary", reached.Load)
			}
			down := a.dependent(t)
			units, err := followup.Read(down, f.Stream2)
			fixturekit.Must(t, err)
			if (phase == "own merge first") != (len(units) == 0) {
				t.Fatalf("follow-up creation for %s: %+v", phase, units)
			}
			ops, err := down.Operations(f.Stream2)
			fixturekit.Must(t, err)
			var queued []string
			for _, op := range ops {
				if op.Result == nil && (op.Operation.Action == lifecycle.DeliveryReviewAction || op.Operation.Action == lifecycle.PublishUpstreamAction) {
					queued = append(queued, op.Operation.ID)
					if phase == "queued publication" && op.Operation.Action == lifecycle.PublishUpstreamAction {
						in, err := delivery.DecodePublish(op.Operation)
						fixturekit.Must(t, err)
						if !in.Maintenance || in.Draft || in.Approval < 2 || in.Commit != approved.Commit || in.DescriptionHash != approved.DescriptionHash {
							t.Fatalf("queued publication lacks fresh approval pins: %+v input=%+v", op, in)
						}
					}
				}
			}
			if (phase == "queued final review" || phase == "queued publication") && len(queued) == 0 {
				t.Fatalf("no persisted maintenance operation at %s", phase)
			}
			clone := f.Repos[1].Clone
			tip := fixturekit.Git(t, clone, "-C", clone, "rev-parse", intake.FeatureBranch(f.Stream2))
			a.host.Mu.Lock()
			writes := a.host.Creates + a.host.Updates + a.host.Readies + a.host.Closes
			a.host.Mu.Unlock()
			if writes != initialWrites {
				t.Fatalf("queued maintenance attempted a host write before application: %d -> %d", initialWrites, writes)
			}
			f.Stop(t)
			if phase != "own merge first" {
				finishOwn()
			}
			armed.Store(false)
			f.Start(t)
			down = a.dependent(t)
			journey.LifecycleAwait(t, f, "terminal reconciliation and queued operation replay", func() bool {
				recorded, err := delivery.RecordedOwnPullRequest(down, f.Stream2)
				fixturekit.Must(t, err)
				if !recorded.Finished() || !recorded.Reconciled {
					return false
				}
				records, err := down.Operations(f.Stream2)
				fixturekit.Must(t, err)
				for _, id := range queued {
					found := false
					for _, record := range records {
						if record.Operation.ID == id {
							found = record.Result != nil && record.Acknowledged
						}
					}
					if !found {
						return false
					}
				}
				return true
			})
			presented, err := f.C.Delivery(ctx, f.Stream2)
			fixturekit.Must(t, err)
			if presented.Maintenance {
				t.Fatalf("finished member requests Update pull request: %+v", presented)
			}
			inbox, err := f.C.Inbox(ctx)
			fixturekit.Must(t, err)
			for _, entry := range inbox.Entries {
				if entry.Workstream == f.Stream2 && entry.Kind == api.InboxDelivery {
					t.Fatalf("finished member requests approval: %+v", entry)
				}
			}
			outcome, revision, err := delivery.OwnPullRequestOutcomeAt(down, f.Stream2)
			fixturekit.Must(t, err)
			if outcome.MergeCommit != "dependent-merge" || outcome.Outcome != delivery.OwnPullRequestOutcomeMerged || revision != 1 {
				t.Fatalf("terminal evidence=%+v revision=%d", outcome, revision)
			}
			passes := a.passes.Load()
			journey.LifecycleAwait(t, f, "repeated maintenance reconciliation", func() bool { return a.passes.Load() > passes+1 })
			f.Stop(t)
			f.Start(t)
			down = a.dependent(t)
			passes = a.passes.Load()
			journey.LifecycleAwait(t, f, "maintenance remains settled after reload", func() bool { return a.passes.Load() > passes+1 })
			if after := fixturekit.Git(t, clone, "-C", clone, "rev-parse", intake.FeatureBranch(f.Stream2)); after != tip {
				t.Fatalf("finished member branch changed: %s -> %s", tip, after)
			}
			after, err := followup.Read(down, f.Stream2)
			fixturekit.Must(t, err)
			if len(after) != len(units) {
				t.Fatalf("reload duplicated maintenance: %+v", after)
			}
			a.host.Mu.Lock()
			defer a.host.Mu.Unlock()
			if after := a.host.Creates + a.host.Updates + a.host.Readies + a.host.Closes; after != writes {
				t.Fatalf("finished PR mutated: writes %d -> %d", writes, after)
			}
			savedOutcome, savedRevision, err := delivery.OwnPullRequestOutcomeAt(down, f.Stream2)
			fixturekit.Must(t, err)
			if savedOutcome != outcome || savedRevision != revision {
				t.Fatalf("reload changed merge evidence: %+v revision=%d", savedOutcome, savedRevision)
			}
			recorded, err := delivery.RecordedOwnPullRequest(down, f.Stream2)
			fixturekit.Must(t, err)
			unpublished := phase == "queued final review" || phase == "queued publication"
			if unpublished && recorded.Covered {
				t.Fatalf("finished PR claimed newer dependency work: %+v", recorded)
			}
			entries, err := down.Outbox(f.Stream2)
			fixturekit.Must(t, err)
			discrepancies := 0
			for _, entry := range entries {
				if strings.Contains(entry.Event.Body, "current work is not confirmed delivered") {
					discrepancies++
				}
				if strings.Contains(entry.Event.Body, "stays assembled until the owner marks it ready again") {
					t.Fatalf("misleading publication retry: %s", entry.Event.Body)
				}
			}
			if unpublished && discrepancies != 1 {
				t.Fatalf("unpublished dependency work has %d discrepancy notices", discrepancies)
			}
		})
	}
}
