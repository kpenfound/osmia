package recovery_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryReceiptsAndOwnerResendSurviveRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := config.ResolveRoot(filepath.Join(dir, "root"), "")
	must(t, err)
	store, err := state.Open(ctx, root)
	must(t, err)
	kitchen := transport.KitchenID("node")
	_, err = store.Register(ctx, kitchen, "kitchen")
	must(t, err)
	order, err := store.CreateOrder(ctx, "order", kitchen, state.Request{Text: "Do the work", Projects: []state.ProjectSelection{{Project: "project", Repository: "local", SettingsRevision: 1}}})
	must(t, err)
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	server := recovery.Server{Directory: dir, Store: store, Now: func() time.Time { return now }}
	input := recovery.Input{Operation: "reply", Conversation: order.Conversation, Kind: "message", Text: "Keep the filters inline"}
	accepted, err := server.Accept(ctx, order.ID, input)
	must(t, err)
	now = now.Add(time.Hour)
	repeated, err := server.Accept(ctx, order.ID, input)
	must(t, err)
	if !reflect.DeepEqual(repeated.Entry, accepted.Entry) {
		t.Fatal("retry changed original acceptance")
	}
	input.Text = "changed"
	if _, err := server.Accept(ctx, order.ID, input); !errors.Is(err, state.ErrConflict) {
		t.Fatal("conflicting retry accepted")
	}
	for n, stage := range []state.DeliveryStage{state.ReceivedLocally, state.SubmissionUncertain} {
		at := now.Add(time.Duration(n) * time.Minute)
		_, err := store.Append(ctx, order.ID, state.Event{ID: state.EventID(string(stage)), At: at, Receipt: &state.ClientReceipt{Event: accepted.Entry.Event.ID, Conversation: order.Conversation, Stage: stage, Evidence: "local evidence"}})
		must(t, err)
	}
	must(t, store.Close())
	store, err = state.Open(ctx, root)
	must(t, err)
	defer store.Close()
	server.Store = store
	status, err := server.View(ctx, order.ID)
	must(t, err)
	if len(status.Deliveries) != 1 || status.Deliveries[0].Stage != "submission-uncertain" || status.Deliveries[0].ReceivedAt == nil || status.Deliveries[0].SubmittedAt != nil || status.Deliveries[0].UncertainAt == nil || !status.Deliveries[0].AcceptedAt.Equal(accepted.Entry.AcceptedAt) {
		t.Fatalf("restart lost stages: %+v", status)
	}
	choice := recovery.Choice{Operation: "resend", Action: "resend", Target: accepted.Entry.Event.ID}
	result, err := server.Choose(ctx, order.ID, choice)
	must(t, err)
	again, err := server.Choose(ctx, order.ID, choice)
	must(t, err)
	if result.Entry.Event.ID != again.Entry.Event.ID || result.Entry.Event.ID == accepted.Entry.Event.ID || result.Entry.Event.Message.Text != "Keep the filters inline" {
		t.Fatal("owner resend did not retain a separate stable delivery")
	}
	status, err = server.View(ctx, order.ID)
	must(t, err)
	if len(status.Deliveries) != 2 || status.Deliveries[0].Stage != "resend-authorized" || status.Deliveries[0].UncertainAt == nil || status.Deliveries[1].Stage != "accepted" {
		t.Fatalf("resend invented certainty: %+v", status)
	}
}

func TestReplacementRequiresSafeOfferAndRetainsOriginal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := config.ResolveRoot(filepath.Join(dir, "root"), "")
	must(t, err)
	store, err := state.Open(ctx, root)
	must(t, err)
	defer store.Close()
	_, err = store.Register(ctx, "ki_delivery", "kitchen")
	must(t, err)
	order, err := store.CreateOrder(ctx, "order", "ki_delivery", state.Request{Text: "Do the work", Projects: []state.ProjectSelection{{Project: "project", Repository: "local", SettingsRevision: 1}}})
	must(t, err)
	s := recovery.Server{Directory: dir, Store: store}
	_, err = store.Append(ctx, order.ID, state.Event{ID: "failure", At: time.Now().UTC(), Observation: &state.ExecutionObservation{Conversation: order.Conversation, Kind: "execution-uncertain", Source: state.Provenance{Source: "CLI", ObservedAt: time.Now().UTC()}}})
	must(t, err)
	if _, err := s.Choose(ctx, order.ID, recovery.Choice{Operation: "unsafe", Action: "replace", Target: "failure"}); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("arbitrary failure offered replacement")
	}
	at := time.Now().UTC()
	_, err = store.Append(ctx, order.ID, state.Event{ID: "offer", At: at, Observation: &state.ExecutionObservation{Invocation: "attempt", Conversation: order.Conversation, Kind: "native-resume-unavailable", Text: "Installed CLI proves no task began", Source: state.Provenance{Source: "local-recovery", ObservedAt: at}}})
	must(t, err)
	choice := recovery.Choice{Operation: "replace", Action: "replace", Target: "offer"}
	result, err := s.Choose(ctx, order.ID, choice)
	must(t, err)
	again, err := s.Choose(ctx, order.ID, choice)
	must(t, err)
	if result.Conversation == nil || again.Conversation == nil || result.Conversation.ID != again.Conversation.ID || result.Conversation.Replaces != order.Conversation || result.Conversation.Evidence != "offer" {
		t.Fatalf("replacement provenance: %+v", result)
	}
	view, err := store.View(ctx, order.ID)
	must(t, err)
	if len(view.Conversations) != 2 || view.Order.Conversation != order.Conversation {
		t.Fatal("replacement lost original conversation")
	}
}
