package delivery

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestQueuedPublicationSettlesRecordedClassificationAcrossReload(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ready", "maintenance"} {
		maintenance := mode == "maintenance"
		for _, disposition := range []string{"covered", "uncovered", "closed"} {
			t.Run(mode+"/"+disposition, func(t *testing.T) {
				t.Parallel()
				f := newLandFixture(t)
				op := queuePublication(t, f, maintenance)
				identity, _, err := CurrentOwnPublication(f.repo, stream)
				fixturekit.Must(t, err)
				pr := f.pulls.Prs[0]
				pr.State, pr.Merged = "closed", disposition != "closed"
				if pr.Merged {
					pr.MergeCommit = "merge-commit"
				}
				if disposition == "uncovered" {
					pr.HeadCommit = f.base
				}
				if disposition == "covered" && !maintenance {
					f.hook("own-pr-outcome-recorded", func() error { return errors.New("interrupted before delivery") })
				}
				_, err = f.controller().ReconcileOwnPullRequest(t.Context(), f.repo, stream, identity, &pr)
				if disposition == "covered" && !maintenance {
					if err == nil || f.feature() != AssembledState {
						t.Fatal("completion interruption was not reached")
					}
				} else {
					fixturekit.Must(t, err)
				}
				recorded, err := RecordedOwnPullRequest(f.repo, stream)
				fixturekit.Must(t, err)
				if !recorded.Reconciled || recorded.Covered != (disposition == "covered") {
					t.Fatalf("classification: %+v", recorded)
				}
				if outcome, err := (&Publisher{Repository: f.repo}).Outcome(stream, 1); err != nil || outcome != nil {
					t.Fatalf("publication was already settled: %+v %v", outcome, err)
				}
				_, revision, err := OwnPullRequestOutcomeAt(f.repo, stream)
				fixturekit.Must(t, err)
				if disposition != "covered" {
					f.git("-C", f.cfg.Project.Clone, "update-ref", "-d", "refs/heads/"+f.branch)
				}
				f.pulls.FindErr = errors.New("terminal host unavailable")
				finds := f.pulls.Finds
				for range 3 {
					f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
					t.Cleanup(func() { f.repo.Close() })
					f.clock.Advance(time.Second)
					result := replayPublication(t, f, f.pulls)
					if result.Result == nil || (result.Result.Outcome == "succeeded") != (disposition == "covered") {
						t.Fatalf("classified publication did not settle: result=%+v retry=%v", result.Result, result.RetryAt)
					}
					outcome, replayRevision, err := OwnPullRequestOutcomeAt(f.repo, stream)
					fixturekit.Must(t, err)
					if outcome.MergeCommit != pr.MergeCommit || outcome.PullRequest != identity.PullRequest || replayRevision != revision {
						t.Fatalf("terminal evidence lost: %+v", outcome)
					}
				}
				wantDeliveries := 0
				if disposition == "covered" && !maintenance {
					wantDeliveries = 1
				}
				wantTransitions := wantDeliveries
				if maintenance {
					wantTransitions = 1
				}
				transitions, err := trace.Read[trace.Transition](f.repo, stream)
				fixturekit.Must(t, err)
				deliveries := 0
				for _, transition := range transitions {
					if transition.Subject == trace.FeatureSubject && transition.To == DeliveredState {
						deliveries++
					}
				}
				if f.pulls.Finds != finds || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.upstreamBranch() != f.signed || deliveries != wantTransitions || f.notices("Workstream delivered:") != wantDeliveries || f.notices("head is unavailable") != 0 || f.notices("stays assembled until") != 0 {
					t.Fatalf("replay changed %s: finds=%d want=%d writes=%d head=%s transitions=%d want=%d notices=%d want=%d unavailable=%d readiness=%d", op.ID, f.pulls.Finds, finds, f.pulls.Updates+f.pulls.Readies+f.pulls.Creates, f.upstreamBranch(), deliveries, wantTransitions, f.notices("Workstream delivered:"), wantDeliveries, f.notices("head is unavailable"), f.notices("stays assembled until"))
				}
			})
		}
	}
}

func TestQueuedPublicationRetainsWorkAfterRecordedMerge(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"review", "local branch", "identity", "repository identity"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			queuePublication(t, f, false)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			pr := f.pulls.Prs[0]
			pr.State, pr.Merged, pr.MergeCommit = "closed", true, "merge-commit"
			_, err = f.controller().ReconcileOwnPullRequest(t.Context(), f.repo, stream, identity, &pr)
			fixturekit.Must(t, err)
			changedIdentity := change == "identity" || change == "repository identity"
			switch change {
			case "review":
				f.record(2, f.base, f.base, f.signed, "none")
			case "local branch":
				f.git("-C", f.cfg.Project.Clone, "update-ref", "refs/heads/"+f.branch, f.base)
			case "identity":
				identity.PullRequest, identity.URL = 8, "https://github.com/acme/widgets/pull/8"
				fixturekit.Must(t, (&Publisher{S: f.controller(), Repository: f.repo}).RecordPublication(t.Context(), stream, identity))
			case "repository identity":
				identity.Upstream, identity.URL = "other/widgets", "https://github.com/other/widgets/pull/7"
				fixturekit.Must(t, (&Publisher{S: f.controller(), Repository: f.repo}).RecordPublication(t.Context(), stream, identity))
			}
			before := f.rev(f.cfg.Project.Clone, "refs/heads/"+f.branch)
			f.pulls.FindErr = errors.New("host unavailable")
			finds := f.pulls.Finds
			for range 2 {
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
				f.clock.Advance(time.Second)
				result := replayPublication(t, f, f.pulls)
				if changedIdentity {
					if result.Result != nil || f.pulls.Finds == finds {
						t.Fatal("another identity inherited terminal coverage")
					}
				} else if result.Result == nil || result.Result.Outcome == "succeeded" || f.pulls.Finds != finds {
					t.Fatalf("outstanding work was delivered or retried: %+v", result.Result)
				}
			}
			outcome, _, err := OwnPullRequestOutcomeAt(f.repo, stream)
			fixturekit.Must(t, err)
			if outcome.MergeCommit != "merge-commit" || f.rev(f.cfg.Project.Clone, "refs/heads/"+f.branch) != before || f.pulls.Updates+f.pulls.Readies+f.pulls.Creates != 0 || f.notices("head is unavailable") != 0 || f.notices("stays assembled until") != 0 {
				t.Fatal("outstanding work or terminal evidence lost")
			}
			if !changedIdentity && f.notices("current work is not confirmed delivered") != 1 {
				t.Fatal("genuine discrepancy was not reported once")
			}
		})
	}
}

func TestQueuedPublicationRepairsIncompleteTerminalEvidence(t *testing.T) {
	t.Parallel()
	for _, evidence := range []string{"missing head", "missing base", "unclassified outcome"} {
		legacy := evidence == "unclassified outcome"
		t.Run(evidence, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			queuePublication(t, f, false)
			identity, _, err := CurrentOwnPublication(f.repo, stream)
			fixturekit.Must(t, err)
			pr := f.pulls.Prs[0]
			pr.State, pr.Merged, pr.MergeCommit = "closed", true, "merge-commit"
			if legacy {
				fixturekit.Must(t, recordOwnPullRequestObservation(t.Context(), f.repo, f.clock.Now(), stream, "legacy", pr))
			} else {
				if evidence == "missing head" {
					pr.HeadCommit = ""
				} else {
					pr.Base = ""
				}
				_, err = f.controller().ReconcileOwnPullRequest(t.Context(), f.repo, stream, identity, &pr)
				fixturekit.Must(t, err)
			}
			f.pulls.FindErr = errors.New("host unavailable")
			for range 2 {
				f.repo = fixturekit.ReopenPublication(t, f.repo, f.cfg.Root, f.cfg.Project)
				t.Cleanup(func() { f.repo.Close() })
				f.clock.Advance(time.Second)
				result := replayPublication(t, f, f.pulls)
				if result.Result != nil || f.feature() != AssembledState {
					t.Fatal("incomplete terminal evidence claimed delivery")
				}
			}
			f.pulls.FindErr = nil
			f.clock.Advance(time.Second)
			f.pulls.Prs[0] = pr
			if !legacy {
				result := replayPublication(t, f, f.pulls)
				if result.Result != nil {
					t.Fatalf("incomplete observation permanently settled publication: %+v", result.Result)
				}
			}
			f.pulls.Prs[0].HeadCommit, f.pulls.Prs[0].Base = f.signed, identity.Base
			f.clock.Advance(time.Second)
			result := replayPublication(t, f, f.pulls)
			if result.Result == nil || result.Result.Outcome != "succeeded" || f.feature() != DeliveredState || strings.Contains(result.Result.Evidence, "unavailable") {
				t.Fatalf("complete observation did not repair publication: result=%+v retry=%v", result.Result, result.RetryAt)
			}
		})
	}
}
