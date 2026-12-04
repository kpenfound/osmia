package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func (j *climbJourney) briefEvent(t *testing.T, stream config.WorkstreamID, review int) trace.OutboxEntry {
	t.Helper()
	transition, _ := delivery.FinalReviewIDs(review)
	entries, err := j.repository().Outbox(stream)
	fixturekit.Must(t, err)
	i := slices.IndexFunc(entries, func(e trace.OutboxEntry) bool {
		return e.Event.ID == trace.EventID(transition+"-"+delivery.FinalReviewed, trace.ManagerKey)
	})
	if i < 0 {
		t.Fatalf("no notice of final review %d", review)
	}
	return entries[i]
}

func (j *climbJourney) briefTurnsOf(t *testing.T, stream config.WorkstreamID, d trace.TaskDelivery) []trace.QueuedTurn {
	t.Helper()
	manager, err := j.repository().ManagerThread(stream)
	fixturekit.Must(t, err)
	var out []trace.QueuedTurn
	for _, q := range manager.Turns {
		if q.Request.Task == d.Reference {
			out = append(out, q)
		}
	}
	return out
}

func (j *climbJourney) assertBriefDelivered(t *testing.T, stream config.WorkstreamID, attempts int) trace.TaskDelivery {
	t.Helper()
	deliveries, err := j.briefDeliveries()
	fixturekit.Must(t, err)
	if len(deliveries) != 1 {
		t.Fatalf("%d reserved brief decisions: %+v", len(deliveries), deliveries)
	}
	d, event := deliveries[0], j.briefEvent(t, stream, 1)
	want := admission.Task{Family: notificationFamily, Key: delivery.FinalReviewSubject,
		Target: admission.Target{Project: string(j.repository().Project()), Workstream: string(stream), Kind: "notification", ID: delivery.FinalReviewSubject},
		Cause:  event.TransitionID + "/" + event.Event.ID, Decision: "record delivery brief",
		Evidence: []admission.Evidence{{Ref: delivery.FinalReviewSubject, Version: event.TransitionID}}}
	if d.Task.Identity() != want.Identity() || d.Reference.Delivery != want.Identity() || d.Request.Actor != events.Actor || len(d.Requests()) != attempts {
		t.Fatalf("the brief decision %+v, want %+v with %d requests", d, want, attempts)
	}
	if !slices.ContainsFunc(event.History, func(a trace.DeliveryAction) bool { return a.Kind == "claim" && a.Token == want.Identity() }) {
		t.Fatalf("the notice was not claimed for its decision: %+v", event)
	}
	if turns := j.briefTurnsOf(t, stream, d); len(turns) != attempts {
		t.Fatalf("%d brief turns, want %d: %+v", len(turns), attempts, turns)
	}
	return d
}

type briefActivity struct{ judgments, routes int }

func (j *climbJourney) briefActivity(t *testing.T, stream config.WorkstreamID) briefActivity {
	t.Helper()
	docs, err := trace.Documents(j.repository(), stream, false)
	fixturekit.Must(t, err)
	routes, err := router.Records(j.repository(), stream)
	fixturekit.Must(t, err)
	out := briefActivity{routes: len(routes)}
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "judgments/") {
			out.judgments++
		}
	}
	return out
}

func (j *climbJourney) assertCard(t *testing.T, stream config.WorkstreamID) api.InboxEntry {
	t.Helper()
	card := j.deliveryCard(t, stream)
	if !slices.Equal(card.Options, []string{"approve", "decline"}) || card.Decline == nil || card.Decline.Path != card.Answer.Path+"/decline" || !strings.Contains(card.Question, "kept no attempt") || !strings.Contains(card.Question, api.NoBriefRecorded) {
		t.Fatalf("the delivery card %+v", card)
	}
	return card
}

func (j *climbJourney) evaluatorOnly(t *testing.T) config.WorkstreamID {
	t.Helper()
	for n := 1; n <= 3; n++ {
		j.playAttempt(n, map[string]string{"src/a.go": "package src\n"}, "an idea")
	}
	stream := j.calibrated(t)
	j.approve(t, stream)
	if rec := j.awaitConcluded(t, stream); !rec.KeptNone() {
		t.Fatalf("the conclusion %+v", rec)
	}
	j.awaitFeature(t, stream, intake.AssembledState)
	return stream
}

func TestTheEvaluatorOnlyCardWaitsForItsRunningBriefTurn(t *testing.T) {
	t.Parallel()
	j := newClimbJourney(t, newEvaluatorEngine(100, 103, 101, 99, 98, 97, 100), climbLoopSpec)
	release := make(chan struct{})
	started := j.scriptBriefTurns(func(ctx context.Context, _ bool) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	stream := j.evaluatorOnly(t)
	within(t, "the brief turn to start", func() bool { return len(started.started()) == 1 })
	before := j.briefActivity(t, stream)

	held := j.presented(t, stream)
	if held.Brief == nil || held.Brief.State != api.BriefWaiting {
		t.Fatalf("the brief of a running turn: %+v", held.Brief)
	}
	if card := j.deliveryCard(t, stream); card.Kind != "" {
		t.Fatalf("the card is listed while the brief turn runs: %+v", card)
	}
	awaitGateScans(t, j.scans)
	d := j.assertBriefDelivered(t, stream, 1)
	if event := j.briefEvent(t, stream, 1); event.Acknowledged || j.briefTurnsOf(t, stream, d)[0].Status() != "running" {
		t.Fatalf("the held decision %+v", event)
	}

	close(release)
	settled := j.briefSettled(t, stream)
	if settled.Brief.State != api.BriefNoneRecorded || settled.DraftHash != held.DraftHash {
		t.Fatalf("the settled brief %+v", settled.Brief)
	}
	card := j.assertCard(t, stream)
	if card.Answer.Body["draft_hash"] != settled.DraftHash || card.Revision != settled.ReviewRevision {
		t.Fatalf("the card %+v is not for the presentation %+v", card, settled)
	}
	within(t, "the notice to settle", func() bool { return j.briefEvent(t, stream, 1).Acknowledged })
	awaitGateScans(t, j.scans)
	j.assertBriefDelivered(t, stream, 1)
	if n := len(started.started()); n != 1 || j.briefActivity(t, stream) != before {
		t.Fatalf("one brief decision started %d models; activity %+v, was %+v", n, j.briefActivity(t, stream), before)
	}
}

func TestTheEvaluatorOnlyCardStaysListedWhileAFailedBriefTurnIsRetried(t *testing.T) {
	t.Parallel()
	j := newClimbJourney(t, newEvaluatorEngine(100, 103, 101, 99, 98, 97, 100), climbLoopSpec)
	release := make(chan struct{})
	started := j.scriptBriefTurns(func(ctx context.Context, first bool) error {
		if first {
			return errors.New("the brief's model failed")
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	stream := j.evaluatorOnly(t)
	within(t, "the retry to start", func() bool {
		starts := started.started()
		return len(starts) > 1 && starts[len(starts)-1] != starts[0]
	})
	before := j.briefActivity(t, stream)

	p := j.presented(t, stream)
	if p.Brief == nil || p.Brief.State != api.BriefNoneRecorded {
		t.Fatalf("the brief of a failed turn being retried: %+v", p.Brief)
	}
	card := j.assertCard(t, stream)
	d := j.assertBriefDelivered(t, stream, 2)
	turns := j.briefTurnsOf(t, stream, d)
	if turns[0].Status() != "failed" || len(turns[0].Attempts) != len(started.started())-1 || turns[1].Status() != "running" || turns[1].Request.ParentTurn != turns[0].Request.TurnID || turns[1].Request.Cause != turns[0].Response.ID {
		t.Fatalf("the retried decision %+v", turns)
	}

	close(release)
	within(t, "the notice to settle", func() bool { return j.briefEvent(t, stream, 1).Acknowledged })
	awaitGateScans(t, j.scans)
	j.assertBriefDelivered(t, stream, 2)
	if after := j.assertCard(t, stream); after.Question != card.Question || after.Revision != card.Revision {
		t.Fatalf("the card changed with the retry: %+v, was %+v", after, card)
	}
	if n := len(started.started()); n != len(turns[0].Attempts)+1 || j.briefActivity(t, stream) != before {
		t.Fatalf("the brief decision started %d models; activity %+v, was %+v", n, j.briefActivity(t, stream), before)
	}
}
