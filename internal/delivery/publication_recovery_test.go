package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/reconcile"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

type publicationHost struct {
	*fixturekit.FakePulls
	race string
	lost bool
}

func (h *publicationHost) finish() (pulls.PullRequest, error) {
	h.Prs[0].State, h.Prs[0].Merged, h.Prs[0].MergeCommit = "closed", true, "merge-commit"
	if h.lost {
		return pulls.PullRequest{}, errors.New("response lost")
	}
	return h.Prs[0], nil
}
func (h *publicationHost) Update(ctx context.Context, repo string, n int, change pulls.Update) (pulls.PullRequest, error) {
	if h.race == "update" {
		h.Updates++
		return h.finish()
	}
	return h.FakePulls.Update(ctx, repo, n, change)
}
func (h *publicationHost) Ready(ctx context.Context, repo string, n int) (pulls.PullRequest, error) {
	if h.race == "ready" {
		h.Readies++
		return h.finish()
	}
	return h.FakePulls.Ready(ctx, repo, n)
}

func publicationController(f *landFixture) *Controller {
	c := f.controller()
	c.ChangeRepositoryHeld = func(*trace.Repository, config.WorkstreamID, coreadapter.Operation) (bool, error) { return false, nil }
	c.UpstreamDeliveryPending = func(*trace.Repository, *config.Config, config.WorkstreamID) (bool, error) { return true, nil }
	c.CanonicalPublication = func(DeliveryPublication, *config.Config) bool { return true }
	return c
}

func queuePublication(t *testing.T, f *landFixture, maintenance bool) coreadapter.Operation {
	t.Helper()
	f.cfg.Project.Landing = "commit-per-unit"
	report, _, err := LatestFinalReport(f.repo, stream)
	fixturekit.Must(t, err)
	if maintenance {
		f.transition("delivered", AssembledState, DeliveredState)
		report.Maintenance = true
		data, err := json.Marshal(report)
		fixturekit.Must(t, err)
		fixturekit.Must(t, f.repo.RecordDocuments(t.Context(), []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: FinalReportDocument, Revision: 2, Project: f.repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: foremanActor, Cause: "fixture"}, Path: FinalReportPath, Content: string(data)}}))
	}
	review, _, _, err := DeliveryDocuments(f.repo, stream)
	fixturekit.Must(t, err)
	approval := DeliveryApproval{Review: report.Review, ReviewRevision: review.Revision, Commit: report.Commit, Seal: report.Seal, SpecHash: report.SpecHash, Spec: report.Spec, Plan: report.Plan, Charter: report.Charter, Style: f.cfg.Project.Landing, Title: "Approved", Description: "Approved body", DescriptionHash: DescriptionHash("Approved body"), Messages: []workspace.DeliveryMessage{{Message: "Approved"}}}
	data, err := json.Marshal(approval)
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.repo.RecordDocuments(t.Context(), []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: DeliveryDocument, Revision: 1, Project: f.repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: ownerActor, Cause: "fixture"}, Path: DeliveryPath, Content: string(data)}}))
	p := &Publisher{S: publicationController(f), Repository: f.repo}
	fixturekit.Must(t, p.Request(t.Context(), stream))
	ops, err := f.repo.Operations(stream)
	fixturekit.Must(t, err)
	if len(ops) != 1 {
		t.Fatalf("queued operations: %+v", ops)
	}
	return ops[0].Operation
}

func replayPublication(t *testing.T, f *landFixture, host pulls.Client) trace.OperationRecord {
	t.Helper()
	c := publicationController(f)
	c.PullRequests = host
	p := &Publisher{S: c, Repository: f.repo}
	r, err := reconcile.New(f.repo, reconcile.Options{Worker: "publication-test", Now: f.clock.Now, RetryDelay: time.Nanosecond, Adapters: map[coreadapter.OperationBoundary]coreadapter.Reconciler{coreadapter.RepositoryBoundary: p}})
	fixturekit.Must(t, err)
	fixturekit.Must(t, r.Pass(t.Context()))
	records, err := f.repo.Operations(stream)
	fixturekit.Must(t, err)
	if len(records) != 1 {
		t.Fatalf("operations: %+v", records)
	}
	return records[0]
}

func TestQueuedPublicationSettlesFinishedOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, maintenance := range []bool{false, true} {
		for _, merged := range []bool{false, true} {
			t.Run(fmtCase(maintenance, merged), func(t *testing.T) {
				f := newLandFixture(t)
				queuePublication(t, f, maintenance)
				f.pulls.Prs[0].State, f.pulls.Prs[0].Merged = "closed", merged
				if merged {
					f.pulls.Prs[0].MergeCommit = "merge-commit"
				}
				record := replayPublication(t, f, f.pulls)
				if record.Result == nil {
					t.Fatalf("terminal publication remains pending: %+v", record.History)
				}
				outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
				fixturekit.Must(t, err)
				if outcome.PullRequest != 7 || (outcome.Outcome == OwnPullRequestOutcomeMerged) != merged {
					t.Fatalf("outcome: %+v", outcome)
				}
				if (record.Result.Outcome == "succeeded") != merged {
					t.Fatalf("result: %+v", record.Result)
				}
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
				finds := f.pulls.Finds
				for range 2 {
					replayPublication(t, f, f.pulls)
				}
				if f.pulls.Finds != finds || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || f.notices("stays assembled until the owner marks it ready again") != 0 {
					t.Fatal("finished publication retried or advertised readiness")
				}
				c := publicationController(f)
				if _, reason, err := c.DeliveryGate(t.Context(), f.repo, stream, "Approved body"); err != nil || reason == "" {
					t.Fatalf("finished delivery has approval gate: %q %v", reason, err)
				}
				if presented, api := c.PresentDelivery(t.Context(), f.repo.Project(), stream, f.repo); api == nil && (presented.Maintenance || !presented.Delivered) {
					t.Fatalf("stale approval presentation: %+v", presented)
				}
			})
		}
	}
}

func fmtCase(maintenance, merged bool) string {
	if maintenance {
		if merged {
			return "maintenance merged"
		}
		return "maintenance closed"
	}
	if merged {
		return "ready merged"
	}
	return "ready closed"
}

func TestPublicationWriteMergeRecovery(t *testing.T) {
	t.Parallel()
	for _, race := range []string{"update", "ready"} {
		for _, fault := range []string{"response", "lost", "write-response", "own-pr-outcome-recorded", "own-pr-delivered"} {
			t.Run(race+"/"+fault, func(t *testing.T) {
				f := newLandFixture(t)
				queuePublication(t, f, false)
				h := &publicationHost{FakePulls: f.pulls, race: race, lost: fault == "lost"}
				if fault != "response" && fault != "lost" {
					boundary := fault
					if fault == "write-response" {
						boundary = "ready-update-response"
						if race == "ready" {
							boundary = "ready-response"
						}
					}
					f.hook(boundary, func() error { return errors.New("interrupted") })
				}
				first := replayPublication(t, f, h)
				if fault == "response" || fault == "lost" {
					if first.Result == nil || first.Result.Outcome != "succeeded" {
						t.Errorf("detected merge not settled: result=%+v retry=%v", first.Result, first.RetryAt)
					}
				}
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
				finds := h.Finds
				for range 2 {
					f.clock.Advance(time.Second)
					replayPublication(t, f, h)
				}
				if (first.Result != nil || fault == "own-pr-delivered") && h.Finds != finds {
					t.Fatal("settled publication repeated a host observation")
				}
				outcome, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
				fixturekit.Must(t, err)
				if revision != 1 || outcome.MergeCommit != "merge-commit" || f.feature() != DeliveredState || f.notices("stays assembled until the owner marks it ready again") != 0 || f.notices("Workstream delivered:") != 1 {
					t.Fatalf("merge recovery: %+v state %s", outcome, f.feature())
				}
				wantUpdates, wantReady := 1, 0
				if race == "ready" {
					wantReady = 1
				}
				if h.Updates != wantUpdates || h.Readies != wantReady || h.Creates != 0 {
					t.Fatalf("obsolete writes: update=%d ready=%d create=%d", h.Updates, h.Readies, h.Creates)
				}
			})
		}
	}
}

func TestQueuedPublicationUnavailableRemainsRetryable(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		t.Run(fmtCase(false, missing), func(t *testing.T) {
			f := newLandFixture(t)
			queuePublication(t, f, false)
			if missing {
				f.pulls.Prs = nil
			} else {
				f.pulls.FindErr = errors.New("host unavailable")
			}
			record := replayPublication(t, f, f.pulls)
			_, rev, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if record.Result != nil || rev != 0 || f.feature() != AssembledState {
				t.Fatalf("unavailable observation settled: result=%+v revision=%d", record.Result, rev)
			}
		})
	}
}

func prepareMaintenancePublication(t *testing.T, f *landFixture) coreadapter.Operation {
	t.Helper()
	p := &Publisher{S: publicationController(f), Repository: f.repo}
	current, _, err := CurrentOwnPublication(f.repo, stream)
	fixturekit.Must(t, err)
	current.Title, current.Description = f.pulls.Prs[0].Title, f.pulls.Prs[0].Body
	fixturekit.Must(t, p.RecordPublication(t.Context(), stream, current))
	op := queuePublication(t, f, true)
	in, err := DecodePublish(op)
	fixturekit.Must(t, err)
	approval, err := ApprovalAt(f.repo, stream, 1)
	fixturekit.Must(t, err)
	fixturekit.Must(t, p.RecordPublication(t.Context(), stream, DeliveryPublication{
		Approval: 1, Operation: op.ID, Status: PublicationPushing, Style: in.Style, Fork: in.Fork, Remote: "upstream", Branch: f.branch, Reviewed: in.Commit, Commit: f.signed, Upstream: in.Upstream, Base: in.Base, Title: approval.Title, Description: approval.Description, DescriptionHash: approval.DescriptionHash,
	}))
	return op
}

func TestMaintenancePublicationWriteMergeRecovery(t *testing.T) {
	t.Parallel()
	for _, race := range []string{"update", "ready"} {
		for _, fault := range []string{"response", "lost", "write-response", "own-pr-outcome-recorded"} {
			t.Run(race+"/"+fault, func(t *testing.T) {
				f := newLandFixture(t)
				prepareMaintenancePublication(t, f)
				h := &publicationHost{FakePulls: f.pulls, race: race, lost: fault == "lost"}
				if fault == "write-response" {
					boundary := "publish-retarget-response"
					if race == "ready" {
						boundary = "publish-ready-response"
					}
					f.hook(boundary, func() error { return errors.New("interrupted") })
				}
				if fault == "own-pr-outcome-recorded" {
					f.hook(fault, func() error { return errors.New("interrupted") })
				}
				first := replayPublication(t, f, h)
				if fault == "response" || fault == "lost" {
					if first.Result == nil {
						t.Fatal("terminal maintenance remains pending")
					}
				}
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
				for range 2 {
					f.clock.Advance(time.Second)
					replayPublication(t, f, h)
				}
				outcome, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
				fixturekit.Must(t, err)
				if revision != 1 || outcome.MergeCommit != "merge-commit" || f.upstreamBranch() != f.signed || h.Updates != 1 || h.Readies > 1 || h.Creates != 0 || f.notices("stays assembled until") != 0 {
					t.Fatalf("maintenance recovery: %+v writes=%d/%d/%d", outcome, h.Updates, h.Readies, h.Creates)
				}
			})
		}
	}
}

func TestPublicationOpenMaintenanceRequiresFreshApproval(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(fmtCase(true, fresh), func(t *testing.T) {
			f := newLandFixture(t)
			prepareMaintenancePublication(t, f)
			if !fresh {
				f.record(2, f.reviewed, f.base, f.signed, "passed")
			}
			record := replayPublication(t, f, f.pulls)
			if record.Result == nil || (record.Result.Outcome == "succeeded") != fresh {
				t.Fatalf("fresh=%v result=%+v", fresh, record.Result)
			}
			want := 0
			if fresh {
				want = 1
			}
			if f.pulls.Updates != want || f.pulls.Readies != want || f.pulls.Creates != 0 {
				t.Fatalf("approval did not govern writes: %+v", record.Result)
			}
		})
	}
}
