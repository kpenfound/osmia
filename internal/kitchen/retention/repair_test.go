package retention_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type interruptedCleaner struct{}

func (interruptedCleaner) Cleanup(_ context.Context, _ state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	return authorize(workspace.Inspection{Fingerprint: "clean"}, func(bool) error { return errors.New("acknowledgement lost after removal began") })
}

func TestRemovalIntentHoldsWakesAcrossStoreRestartAndCanBeRepaired(t *testing.T) {
	r := setup(t)
	_, err := r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "dismiss", Action: "dismiss"})
	must(t, err)
	r.now = r.now.Add(retention.Week)
	status, err := r.server.Cleanup(r.ctx, r.order.ID, interruptedCleaner{})
	must(t, err)
	if status.State != "removing" || status.LocalState != "removal-uncertain" {
		t.Fatalf("interrupted removal claimed success: %+v", status)
	}
	must(t, r.store.Close())
	r.store, err = state.Open(r.ctx, r.root)
	must(t, err)
	r.server.Store = r.store
	_, err = r.store.Append(r.ctx, r.order.ID, state.Event{ID: "wake-after-intent", At: r.now, Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "Continue"}})
	if !errors.Is(err, state.ErrLocalUnavailable) {
		t.Fatal("removal intent admitted another wake")
	}
	_, err = r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "inspect-again", Action: "repair"})
	must(t, err)
	status, err = r.server.Cleanup(r.ctx, r.order.ID, &cleaner{})
	must(t, err)
	if status.State != "removed" {
		t.Fatalf("repair did not confirm removal: %+v", status)
	}
	r.append(state.Event{Retention: &state.Retention{Kind: "local-state", LocalState: "retained", Reason: "Delayed old availability upload"}})
	if r.view().State != "removed" {
		t.Fatal("stale availability resurrected removed workspace")
	}
}

func TestRepeatedPRFactsAndDelayedOldTranscriptDoNotShortenRetention(t *testing.T) {
	r := setup(t)
	r.fact(1, "closed")
	r.now = r.now.Add(retention.Week)
	r.turn()
	due := r.now.Add(retention.Week)
	r.now = r.now.Add(retention.Week)
	r.fact(1, "closed")
	if status := r.view(); status.EligibleAt == nil || !status.EligibleAt.Equal(due) {
		t.Fatalf("poll reset or shortened final-turn week: %+v", status)
	}
	old := r.now.Add(-3 * retention.Week)
	_, err := r.store.Append(r.ctx, r.order.ID, state.Event{ID: "delayed-old-turn", At: old, Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Invocation: "old", Conversation: r.order.Conversation, Source: state.Provenance{Source: "old-cli", ObservedAt: old}}})
	must(t, err)
	entries, err := r.store.Entries(r.ctx, r.order.ID, 0)
	must(t, err)
	oldID := entries[len(entries)-1].Event.ID
	if status := r.view(); status.EligibleAt.Before(due) || status.FinalTurn == oldID {
		t.Fatalf("delayed old transcript shortened retention: %+v", status)
	}
}

func TestFinalTurnAfterOwnerResendCanEnterRetention(t *testing.T) {
	r := setup(t)
	r.fact(1, "closed")
	original := r.append(state.Event{Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "Review the resolution"}})
	r.append(state.Event{Receipt: &state.ClientReceipt{Event: original.Event.ID, Conversation: r.order.Conversation, Stage: state.SubmissionUncertain, Evidence: "CLI acknowledgement missing"}})
	r.append(state.Event{Receipt: &state.ClientReceipt{Event: original.Event.ID, Conversation: r.order.Conversation, Stage: state.ResendAuthorized, Evidence: "Owner explicitly authorized another delivery"}})
	resent := r.append(state.Event{Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "Review the resolution"}})
	r.append(state.Event{Receipt: &state.ClientReceipt{Event: resent.Event.ID, Conversation: r.order.Conversation, Stage: state.Submitted, Invocation: "turn", Evidence: "New delivery observed"}})
	r.turn()
	status := r.view()
	if status.EligibleAt == nil || !status.EligibleAt.Equal(r.now.Add(retention.Week)) {
		t.Fatalf("explicit resend could not finish final work: %+v", status)
	}
}

func TestWakeLinkedToSubmittedReplyUsesItsFinalTurn(t *testing.T) {
	r := setup(t)
	r.fact(1, "closed")
	message := r.append(state.Event{Message: &state.Message{Author: state.Owner, Conversation: r.order.Conversation, Text: "Review the resolution"}})
	r.append(state.Event{Receipt: &state.ClientReceipt{Event: message.Event.ID, Conversation: r.order.Conversation, Stage: state.Submitted, Invocation: "turn", Evidence: "Observed reply submission"}})
	r.turn()
	linked := r.append(state.Event{Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "Owner reply", Message: message.Event.ID}})
	r.append(state.Event{Receipt: &state.ClientReceipt{Event: linked.Event.ID, Conversation: r.order.Conversation, Stage: state.Submitted, Evidence: "Referenced reply already submitted"}})
	status := r.view()
	if status.EligibleAt == nil || !status.EligibleAt.Equal(r.now.Add(retention.Week)) {
		t.Fatalf("linked delivery demanded another paid turn: %+v", status)
	}
}
