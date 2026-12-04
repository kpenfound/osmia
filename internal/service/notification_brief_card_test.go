package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type briefNotice struct {
	*briefReview
	at    time.Time
	calls int
}

func newBriefNotice(t *testing.T) *briefNotice {
	t.Helper()
	b := &briefNotice{briefReview: newBriefReview(t), at: time.Now().UTC().Add(time.Hour)}
	b.f.s.setSole(&activeProject{id: b.repository.Project(), repository: b.repository})
	_, err := b.repository.EnsureManager(context.Background(), b.stream, b.at, serviceActor)
	fixturekit.Must(t, err)
	b.c.ManagerThread = func(_ context.Context, repository *trace.Repository, stream config.WorkstreamID) (trace.Thread, bool, error) {
		th, err := repository.ManagerThread(stream)
		return th, err == nil, err
	}
	return b
}

func (b *briefNotice) observe(ctx context.Context, stream config.WorkstreamID, entry trace.OutboxEntry) (admission.Task, admission.Assessment) {
	return b.f.s.notificationTask(ctx, b.repository, stream, entry)
}

func (b *briefNotice) pass(observe func(context.Context, config.WorkstreamID, trace.OutboxEntry) (admission.Task, admission.Assessment)) {
	b.t.Helper()
	d, err := events.New(b.repository, events.Options{Now: func() time.Time { return b.at }, Profile: func() (coreadapter.Profile, error) {
		return coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, nil
	}, Observe: observe, Enqueue: b.f.s.enqueueNotification})
	fixturekit.Must(b.t, err)
	fixturekit.Must(b.t, d.Pass(context.Background()))
}

func (b *briefNotice) run(assess func(context.Context, trace.TurnRequest) admission.Assessment) {
	b.t.Helper()
	runner := thread.Runner{Store: b.repository, Now: func() time.Time { return b.at }, Assess: assess, Turns: stallTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		b.calls++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "session"}, FinalResponse: "Read"}, nil
	})}
	_, err := runner.RunNext(context.Background(), b.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(b.t.TempDir(), "manager")})
	if err != nil {
		b.t.Logf("run ended with %v", err)
	}
}

func (b *briefNotice) expect(turns, calls int, acknowledged bool) {
	b.t.Helper()
	th, err := b.repository.ManagerThread(b.stream)
	fixturekit.Must(b.t, err)
	deliveries, err := b.repository.TaskDeliveries(b.stream)
	fixturekit.Must(b.t, err)
	entries, err := b.repository.Outbox(b.stream)
	fixturekit.Must(b.t, err)
	settled := false
	for _, e := range entries {
		if e.TransitionID == "final-review-2-reviewed" && e.Event.Operation == nil {
			settled = e.Acknowledged
		}
	}
	if len(th.Turns) != turns || len(deliveries) != min(turns, 1) || b.calls != calls || settled != acknowledged {
		b.t.Fatalf("%d turns, %d deliveries, %d model calls, acknowledged %v; want %d turns, %d calls, acknowledged %v: %+v", len(th.Turns), len(deliveries), b.calls, settled, turns, calls, acknowledged, th.Turns)
	}
}

func unknownBrief(context.Context, trace.TurnRequest) admission.Assessment {
	return notificationObservation(admission.Unknown, "delivery evidence is unavailable")
}

func TestTheDeliveryCardOpensWhenItsBriefDecisionEndsWithoutABrief(t *testing.T) {
	t.Parallel()
	b := newBriefNotice(t)
	b.pass(b.observe)
	b.expect(1, 0, false)
	b.state(delivery.BriefWaiting, false, false)
	b.run(b.f.s.assessTurn(b.repository))
	b.state(delivery.BriefNoneRecorded, true, true)
	for range 2 {
		b.pass(b.observe)
	}
	b.expect(1, 1, true)
	b.state(delivery.BriefNoneRecorded, true, true)
}

func TestAnObsoleteBriefDecisionSettlesWithoutAModelAndLeavesTheCardOpen(t *testing.T) {
	t.Parallel()
	b := newBriefNotice(t)
	b.pass(b.observe)
	b.state(delivery.BriefWaiting, false, false)
	b.record(2, b.revision, "Recorded before its turn ran.")
	b.run(b.f.s.assessTurn(b.repository))
	for range 2 {
		b.pass(b.observe)
	}
	b.expect(1, 0, true)
	b.state(delivery.BriefRecorded, true, false)
}

func TestAnUnknownBriefDecisionHoldsTheCardUntilItIsObserved(t *testing.T) {
	for _, stage := range []string{"before enqueue", "queued"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			b := newBriefNotice(t)
			queued := 0
			if stage == "queued" {
				b.pass(b.observe)
				queued = 1
			}
			for range 3 {
				if stage == "queued" {
					b.run(unknownBrief)
				}
				b.pass(func(context.Context, config.WorkstreamID, trace.OutboxEntry) (admission.Task, admission.Assessment) {
					return admission.Task{}, notificationObservation(admission.Unknown, "delivery evidence is unavailable")
				})
				b.expect(queued, 0, false)
				b.state(delivery.BriefWaiting, false, false)
				b.at = b.at.Add(2 * time.Minute)
			}
			b.pass(b.observe)
			b.run(b.f.s.assessTurn(b.repository))
			b.pass(b.observe)
			b.expect(1, 1, true)
			b.state(delivery.BriefNoneRecorded, true, true)
		})
	}
}
