package lifecycle_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

type finishedPRJourney struct {
	p      *journey.PublicationFixture
	passes atomic.Int64
}

func newFinishedPRJourney(t *testing.T) *finishedPRJourney {
	t.Helper()
	j := &finishedPRJourney{p: journey.NewPublicationFixture(t, "commit-per-unit")}
	j.p.Opts.PullRequests = j.p.Pulls
	j.p.Opts.Boundary = func(_ context.Context, step string) error {
		if step == "schedule:archive-on-merge" {
			j.passes.Add(1)
		}
		if step == "auto-archive-prepared" {
			return errors.New("archive held for journey assertions")
		}
		return nil
	}
	return j
}

func (j *finishedPRJourney) start(t *testing.T) {
	t.Helper()
	fixturekit.Must(t, j.p.Repository.Close())
	j.p.Start(t)
	j.p.Repository = j.p.S.Sole().Repository
}

func (j *finishedPRJourney) restart(t *testing.T) {
	t.Helper()
	j.p.Stop(t)
	j.p.Start(t)
	j.p.Repository = j.p.S.Sole().Repository
}

func (j *finishedPRJourney) settled(t *testing.T, op coreadapter.Operation) trace.OperationRecord {
	t.Helper()
	var saved trace.OperationRecord
	j.p.S.Until(t, "publication result and acknowledgment", func() bool {
		ops, err := j.p.Repository.Operations(j.p.Stream)
		fixturekit.Must(t, err)
		for _, r := range ops {
			if r.Operation.ID == op.ID {
				saved = r
				return r.Result != nil && r.Acknowledged
			}
		}
		return false
	})
	return saved
}

func (j *finishedPRJourney) requireFinished(t *testing.T, merge string, writes int) {
	t.Helper()
	p := j.p
	outcome, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	evidence, err := lifecycle.ReadMemberEvidence(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if outcome.MergeCommit != merge || revision != 1 || evidence.Resolution(p.Feature(t)) != "merged" || p.Feature(t) != intake.DeliveredState {
		t.Fatalf("delivery=%s outcome=%+v revision=%d evidence=%+v", p.Feature(t), outcome, revision, evidence)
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
	p.Pulls.Mu.Lock()
	finds := p.Pulls.Finds
	p.Pulls.Mu.Unlock()
	for range 2 {
		view, err := p.C.Delivery(context.Background(), p.Stream)
		fixturekit.Must(t, err)
		if !view.Delivered || view.Maintenance {
			t.Fatalf("finished delivery presentation=%+v", view)
		}
		inbox, err := p.C.Inbox(context.Background())
		fixturekit.Must(t, err)
		for _, e := range inbox.Entries {
			if e.Workstream == p.Stream && (e.Kind == api.InboxDelivery || e.Kind == api.InboxPublication) {
				t.Fatalf("finished PR requests delivery approval: %+v", e)
			}
		}
		_, err = p.C.Status(context.Background(), p.Stream)
		fixturekit.Must(t, err)
		_, err = p.C.Conversation(context.Background(), p.Stream)
		fixturekit.Must(t, err)
	}
	p.Pulls.Mu.Lock()
	defer p.Pulls.Mu.Unlock()
	if p.Pulls.Finds != finds || p.Pulls.Creates+p.Pulls.Updates+p.Pulls.Readies+p.Pulls.Closes != writes {
		t.Fatalf("finished reads or replay reached host: finds %d -> %d, writes=%d want=%d", finds, p.Pulls.Finds, p.Pulls.Creates+p.Pulls.Updates+p.Pulls.Readies+p.Pulls.Closes, writes)
	}
	entries, err := p.Repository.Outbox(p.Stream)
	fixturekit.Must(t, err)
	deliveredNotices := 0
	for _, e := range entries {
		if strings.Contains(e.Event.Body, "Workstream delivered:") && e.Event.Kind == trace.NoticeKind {
			deliveredNotices++
		}
		if strings.Contains(e.Event.Body, "stays assembled until the owner marks it ready again") {
			t.Fatalf("misleading readiness notice: %s", e.Event.Body)
		}
	}
	if deliveredNotices != 1 {
		t.Fatalf("manager delivery notices=%d", deliveredNotices)
	}
}

func TestServiceFastMergeFromAssemblyThroughArchive(t *testing.T) {
	j := newFlowJourney(t)
	ctx := context.Background()
	cleanup := journey.NewLifecycleCleanupGate()
	t.Cleanup(cleanup.Release)
	var archive atomic.Bool
	j.Opts.Boundary = func(ctx context.Context, step string) error {
		if step == "auto-archive-selected" && !archive.Load() {
			return errors.New("archive held for journey assertions")
		}
		return cleanup.Checkpoint(ctx, step)
	}
	j.FinalTurn(1, 1, cleanFinalReport("Uploads resume and skip acknowledged chunks."))
	j.manager.plan(1, briefPlan{Text: briefText})
	j.start(t)
	first := j.awaitPushes(t, 1)[0]
	j.settlePassed(t, first)
	j.awaitReport(t, 1)
	j.awaitEntry(t, j.Stream)
	j.Pulls.Mu.Lock()
	pr := j.Pulls.Prs[0]
	writes := j.Pulls.Creates + j.Pulls.Updates + j.Pulls.Readies + j.Pulls.Closes
	j.Pulls.Prs[0].State, j.Pulls.Prs[0].Draft, j.Pulls.Prs[0].Merged, j.Pulls.Prs[0].MergeCommit = "closed", false, true, "fast-merge"
	j.Pulls.Mu.Unlock()
	if !pr.Draft || first.Commit != pr.HeadCommit || first.PullRequest != pr.Number || j.feature(t) != intake.AssembledState {
		t.Fatalf("assembly/push identity: push=%+v PR=%+v state=%s", first, pr, j.feature(t))
	}
	j.clock.Advance(11 * time.Minute)
	j.S.Until(t, "missed ready state reconciles delivery", func() bool { return j.feature(t) == intake.DeliveredState })
	p := j.PublicationFixture
	p.Repository = j.live()
	connected := &finishedPRJourney{p: p}
	connected.requireFinished(t, "fast-merge", writes)
	if _, ready, err := delivery.ReadyAt(j.live(), j.Stream); err != nil || ready {
		t.Fatalf("external merge requested readiness: %v %v", ready, err)
	}
	if j.pushCount(t) != 1 {
		t.Fatalf("external merge pushed again: %d", j.pushCount(t))
	}
	j.restart(t)
	p = j.PublicationFixture
	p.Repository = j.live()
	connected.p = p
	connected.requireFinished(t, "fast-merge", writes)
	archive.Store(true)
	j.S.Until(t, "eligible merged delivery archives", func() bool {
		_, found := intakefixture.ArchiveRecord(t, j.S.Store, j.Stream)
		return found
	})
	cleanup.Await(t)
	a, _ := intakefixture.ArchiveRecord(t, j.S.Store, j.Stream)
	if !a.Resolved || a.ResolutionEvidence != "merged" || a.MergeCommit != "fast-merge" || a.DeliveryLink != pr.URL || a.Publication.Commit != first.Commit {
		t.Fatalf("archive lost delivery evidence: %+v", a)
	}
	view, err := j.C.Status(ctx, j.Stream)
	fixturekit.Must(t, err)
	if !view.Archived || view.ArchivedBy != api.ArchivedByManager {
		t.Fatalf("archive presentation=%+v", view)
	}
	cleanup.Release()
}

type mergeDuringReadyHost struct {
	*fixturekit.FakePulls
	returnMerged bool
}

func (h *mergeDuringReadyHost) Ready(ctx context.Context, repository string, number int) (pulls.PullRequest, error) {
	if _, err := h.FakePulls.Ready(ctx, repository, number); err != nil {
		return pulls.PullRequest{}, err
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	h.Prs[0].Merged, h.Prs[0].State, h.Prs[0].MergeCommit = true, "closed", "write-merge"
	h.FindErr = errors.New("observation unavailable after merge")
	if h.returnMerged {
		return h.Prs[0], nil
	}
	return pulls.PullRequest{}, errors.New("ready response lost")
}

func TestServicePublicationLostResponseConvergesAfterRestart(t *testing.T) {
	t.Parallel()
	j := newFinishedPRJourney(t)
	p := j.p
	p.Approve(t, nil)
	op := p.Request(t)
	p.Opts.PullRequests = &mergeDuringReadyHost{FakePulls: p.Pulls}
	j.start(t)
	defer p.Stop(t)
	p.S.Until(t, "unknown write result stays retryable", func() bool {
		records, err := p.Repository.Operations(p.Stream)
		fixturekit.Must(t, err)
		for _, r := range records {
			if r.Operation.ID == op.ID {
				return r.Result == nil && !r.RetryAt.IsZero()
			}
		}
		return false
	})
	if p.Feature(t) != intake.AssembledState {
		t.Fatalf("unknown write fabricated delivery: %s", p.Feature(t))
	}
	if _, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream); err != nil || revision != 0 {
		t.Fatalf("unknown response fabricated merge: revision=%d error=%v", revision, err)
	}
	p.Stop(t)
	p.Pulls.Mu.Lock()
	p.Pulls.FindErr = nil
	p.Pulls.Mu.Unlock()
	fixturekit.Jump(p.Clock, p.S.Now().Add(time.Minute))
	p.Start(t)
	p.Repository = p.S.Sole().Repository
	saved := j.settled(t, op)
	if saved.Result.Outcome != "succeeded" {
		t.Fatalf("replayed publication=%+v", saved)
	}
	p.S.Until(t, "observed merge completes delivery", func() bool { return p.Feature(t) == intake.DeliveredState })
	p.Pulls.Mu.Lock()
	writes := p.Pulls.Creates + p.Pulls.Updates + p.Pulls.Readies + p.Pulls.Closes
	p.Pulls.Mu.Unlock()
	j.requireFinished(t, "write-merge", writes)
	p.Pulls.Mu.Lock()
	if p.Pulls.Creates != 1 || p.Pulls.Updates != 0 || p.Pulls.Readies != 1 {
		t.Errorf("publication writes=%d/%d/%d", p.Pulls.Creates, p.Pulls.Updates, p.Pulls.Readies)
	}
	finds := p.Pulls.Finds
	p.Pulls.Mu.Unlock()
	j.restart(t)
	fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
	before := j.passes.Load()
	p.S.Until(t, "repeated reconciliation", func() bool { return j.passes.Load() > before+1 })
	j.requireFinished(t, "write-merge", writes)
	p.Pulls.Mu.Lock()
	defer p.Pulls.Mu.Unlock()
	if p.Pulls.Finds != finds {
		t.Fatalf("terminal replay looked up host: %d -> %d", finds, p.Pulls.Finds)
	}
}

func TestServicePublicationCompletionResumesFromRecordedMerge(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"own-pr-outcome-recorded", "own-pr-delivered"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			j := newFinishedPRJourney(t)
			p := j.p
			p.Approve(t, nil)
			op := p.Request(t)
			p.Opts.PullRequests = &mergeDuringReadyHost{FakePulls: p.Pulls, returnMerged: true}
			checkpoint := p.Opts.Boundary
			var armed, reached atomic.Bool
			armed.Store(true)
			p.Opts.Boundary = func(ctx context.Context, step string) error {
				if armed.Load() && step == boundary {
					reached.Store(true)
					<-ctx.Done()
					return ctx.Err()
				}
				return checkpoint(ctx, step)
			}
			j.start(t)
			defer p.Stop(t)
			p.S.Until(t, "publication interrupted at durable merge boundary", reached.Load)
			outcome, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if outcome.MergeCommit != "write-merge" || revision != 1 {
				t.Fatalf("interrupted outcome=%+v revision=%d", outcome, revision)
			}
			want := intake.AssembledState
			if boundary == "own-pr-delivered" {
				want = intake.DeliveredState
			}
			if p.Feature(t) != want {
				t.Fatalf("delivery at %s=%s want=%s", boundary, p.Feature(t), want)
			}
			records, err := p.Repository.Operations(p.Stream)
			fixturekit.Must(t, err)
			pending := false
			for _, record := range records {
				if record.Operation.ID == op.ID {
					pending = record.Result == nil && !record.Acknowledged
				}
			}
			if !pending {
				t.Fatal("publication settled before the interruption")
			}
			p.Stop(t)
			p.Pulls.Mu.Lock()
			finds := p.Pulls.Finds
			writes := p.Pulls.Creates + p.Pulls.Updates + p.Pulls.Readies + p.Pulls.Closes
			p.Pulls.FindErr = errors.New("terminal recovery must use recorded evidence")
			p.Pulls.Mu.Unlock()
			armed.Store(false)
			fixturekit.Jump(p.Clock, p.S.Now().Add(time.Minute))
			p.Start(t)
			p.Repository = p.S.Sole().Repository
			if saved := j.settled(t, op); saved.Result.Outcome != "succeeded" {
				t.Fatalf("recovered publication=%+v", saved)
			}
			j.requireFinished(t, "write-merge", writes)
			_, err = p.C.Reload(context.Background())
			fixturekit.Must(t, err)
			fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
			before := j.passes.Load()
			p.S.Until(t, "recorded completion after reload", func() bool { return j.passes.Load() > before+1 })
			j.requireFinished(t, "write-merge", writes)
			p.Pulls.Mu.Lock()
			defer p.Pulls.Mu.Unlock()
			if p.Pulls.Finds != finds || p.Pulls.Readies != 1 {
				t.Fatalf("recorded recovery repeated host work: finds %d -> %d ready=%d", finds, p.Pulls.Finds, p.Pulls.Readies)
			}
		})
	}
}

func TestServiceTerminalObservationDistinguishesUnpublishedWork(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"closed", "missing", "error", "older identity", "head mismatch", "newer work"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			j := newFinishedPRJourney(t)
			p := j.p
			p.Approve(t, nil)
			op := p.Request(t)
			if variant == "newer work" {
				journey.MoveFeature(t, p.ShedFixture, p.Stream, map[string]string{"UNPUBLISHED.md": "Keep this work\n"})
			}
			tip := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			p.Pulls.Mu.Lock()
			p.Pulls.Prs[0].State, p.Pulls.Prs[0].Merged, p.Pulls.Prs[0].MergeCommit = "closed", variant != "closed", "observed-merge"
			valid := p.Pulls.Prs[0]
			switch variant {
			case "missing":
				p.Pulls.Prs = nil
			case "error":
				p.Pulls.FindErr = errors.New("host unavailable")
			case "older identity":
				p.Pulls.Prs[0].Number--
			case "head mismatch":
				p.Pulls.Prs[0].HeadCommit = "unrelated-head"
			}
			writes := p.Pulls.Creates + p.Pulls.Updates + p.Pulls.Readies + p.Pulls.Closes
			p.Pulls.Mu.Unlock()
			j.start(t)
			defer p.Stop(t)
			terminal := variant == "closed" || variant == "head mismatch" || variant == "newer work"
			if terminal {
				result := j.settled(t, op)
				if result.Result.Outcome == "succeeded" {
					t.Fatalf("uncovered or closed delivery succeeded: %+v", result)
				}
			} else {
				p.S.Until(t, "unavailable publication remains retryable", func() bool {
					records, err := p.Repository.Operations(p.Stream)
					fixturekit.Must(t, err)
					for _, r := range records {
						if r.Operation.ID == op.ID {
							return r.Result == nil && !r.RetryAt.IsZero()
						}
					}
					return false
				})
			}
			outcome, revision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if terminal != (revision > 0) || p.Feature(t) != intake.AssembledState {
				t.Fatalf("observation=%s state=%s outcome=%+v revision=%d", variant, p.Feature(t), outcome, revision)
			}
			if variant == "closed" && outcome.Outcome != delivery.OwnPullRequestOutcomeClosed {
				t.Fatalf("closure was presented as merge: %+v", outcome)
			}
			evidence, err := lifecycle.ReadMemberEvidence(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if evidence.Resolution(p.Feature(t)) == "merged" {
				t.Fatalf("uncovered work resolved: %+v", evidence)
			}
			if _, found := intakefixture.ArchiveRecord(t, p.S.Store, p.Stream); found {
				t.Fatal("unresolved delivery archived")
			}
			p.Pulls.Mu.Lock()
			finds := p.Pulls.Finds
			p.Pulls.Mu.Unlock()
			j.restart(t)
			fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
			before := j.passes.Load()
			p.S.Until(t, "reconcile after reload", func() bool { return j.passes.Load() > before+1 })
			if got := journey.FeatureTip(t, p.ShedFixture, p.Stream); got != tip {
				t.Fatalf("unpublished branch changed: %s -> %s", tip, got)
			}
			p.Pulls.Mu.Lock()
			if p.Pulls.Creates+p.Pulls.Updates+p.Pulls.Readies+p.Pulls.Closes != writes {
				t.Errorf("negative observation allowed host writes: %+v", outcome)
			}
			p.Pulls.Mu.Unlock()
			if terminal {
				inbox, err := p.C.Inbox(context.Background())
				fixturekit.Must(t, err)
				for _, entry := range inbox.Entries {
					if entry.Workstream == p.Stream && (entry.Kind == api.InboxDelivery || entry.Kind == api.InboxPublication) {
						t.Fatalf("terminal delivery requests obsolete publication: %+v", entry)
					}
				}
				saved, savedRevision, err := delivery.OwnPullRequestOutcomeAt(p.Repository, p.Stream)
				fixturekit.Must(t, err)
				if saved != outcome || savedRevision != revision {
					t.Fatalf("terminal evidence changed after reload: %+v revision=%d", saved, savedRevision)
				}
				p.Pulls.Mu.Lock()
				terminalFinds := p.Pulls.Finds
				p.Pulls.Mu.Unlock()
				if terminalFinds != finds {
					t.Fatalf("classified terminal observation repeated lookups: %d -> %d", finds, terminalFinds)
				}
				active, err := trace.MemberDocumentsActive(p.Repository, p.Stream)
				fixturekit.Must(t, err)
				if !active {
					t.Fatal("unresolved work documents retired")
				}
			} else {
				p.Stop(t)
				p.Pulls.Mu.Lock()
				p.Pulls.FindErr = nil
				p.Pulls.Prs = []pulls.PullRequest{valid}
				p.Pulls.Mu.Unlock()
				fixturekit.Jump(p.Clock, p.S.Now().Add(time.Minute))
				p.Start(t)
				p.Repository = p.S.Sole().Repository
				j.settled(t, op)
				p.S.Until(t, "fresh matching observation completes delivery", func() bool { return p.Feature(t) == intake.DeliveredState })
				j.requireFinished(t, "observed-merge", writes)
			}
		})
	}
}
