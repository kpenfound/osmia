package transport

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestKitchenJournalsRecoverLostAcknowledgementsAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := config.ResolveRoot(filepath.Join(dir, "server"), "")
	must(t, err)
	store, err := state.Open(ctx, root)
	must(t, err)
	serverDir, err := root.Kitchens()
	must(t, err)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	server, err := NewServer(serverDir, store, func() time.Time { return now }, time.Minute)
	must(t, err)
	localDir := filepath.Join(dir, "client")
	journal, err := OpenJournal(localDir)
	must(t, err)
	hello, err := journal.Hello(ctx, 2, []Capability{{Name: "codex", Available: true, Version: "fixture"}})
	must(t, err)
	connection, session, err := server.Connect(ctx, "node", "Kitchen", hello)
	must(t, err)
	order, err := store.CreateOrder(ctx, "first-order", connection.Kitchen, state.Request{Text: "Repair the filter", Projects: []state.ProjectSelection{{Project: "p_11111111111111111111111111111111", Repository: "https://github.com/example/app", SettingsRevision: 1}}})
	must(t, err)
	_, err = server.Enqueue(ctx, order.Kitchen, Envelope{ID: "order:" + string(order.ID), Order: order.ID, Request: &order})
	must(t, err)
	message, err := store.Append(ctx, order.ID, state.Event{ID: "reply", At: now, Message: &state.Message{Conversation: order.Conversation, Author: state.Owner, Text: "Keep it inline"}})
	must(t, err)
	envelope := Envelope{ID: "event:reply", Order: order.ID, Entry: &message}
	accepted, err := server.Enqueue(ctx, order.Kitchen, envelope)
	must(t, err)
	wake, err := store.Append(ctx, order.ID, state.Event{ID: "wake", At: now, Wake: &state.Wake{Conversation: order.Conversation, Reason: "owner reply", Message: message.Event.ID}})
	must(t, err)
	_, err = server.Enqueue(ctx, order.Kitchen, Envelope{ID: "event:wake", Order: order.ID, Entry: &wake})
	must(t, err)
	req, err := journal.Request(ctx, true)
	must(t, err)
	first, err := server.Sync(ctx, "node", session, req)
	must(t, err)
	if first.Reconciled || len(first.Envelopes) != 0 {
		t.Fatal("dispatch preceded inventory reconciliation")
	}
	second, err := server.Sync(ctx, "node", session, req)
	must(t, err)
	if !second.Reconciled || len(second.Envelopes) != 3 {
		t.Fatalf("dispatch: %+v", second)
	}
	must(t, journal.Receive(ctx, second.Envelopes, now))
	must(t, journal.Receive(ctx, second.Envelopes, now.Add(time.Second)))
	execution := LocalExecution{Execution: Execution{Order: order.ID, Conversation: order.Conversation, Status: "active", ObservedAt: now}, Session: "native-session", Directories: []string{"/work/app"}}
	must(t, journal.PutExecution(ctx, execution))
	observed := Upload{Order: order.ID, Event: state.Event{ID: "turn-observed", At: now, Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: order.Conversation, Source: state.Provenance{Source: "fixture-cli", ObservedAt: now}}}}
	must(t, journal.Buffer(ctx, observed))
	req, err = journal.Request(ctx, true)
	must(t, err)
	lost, err := server.Sync(ctx, "node", session, req)
	must(t, err)
	if len(lost.Uploaded) != 3 || len(lost.Envelopes) != 0 {
		t.Fatalf("persisted upload: %+v", lost)
	}
	must(t, journal.Close())
	must(t, server.Close())
	must(t, store.Close())
	store, err = state.Open(ctx, root)
	must(t, err)
	defer store.Close()
	server, err = NewServer(serverDir, store, func() time.Time { return now }, time.Minute)
	must(t, err)
	defer server.Close()
	journal, err = OpenJournal(localDir)
	must(t, err)
	defer journal.Close()
	if _, err := server.Sync(ctx, "node", session, req); !errors.Is(err, ErrSession) {
		t.Fatalf("old server session accepted: %v", err)
	}
	hello, err = journal.Hello(ctx, 2, nil)
	must(t, err)
	if len(hello.Inventory.Receipts) != 3 || len(hello.Inventory.Executions) != 1 {
		t.Fatalf("lost local inventory: %+v", hello)
	}
	locals, err := journal.Executions(ctx)
	must(t, err)
	if len(locals) != 1 || locals[0].Session != "native-session" || locals[0].Directories[0] != "/work/app" {
		t.Fatalf("lost local execution: %+v", locals)
	}
	_, session, err = server.Connect(ctx, "node", "Kitchen", hello)
	must(t, err)
	req, err = journal.Request(ctx, true)
	must(t, err)
	if len(req.Uploads) != 3 {
		t.Fatal("lost unacknowledged buffered uploads")
	}
	replay, err := server.Sync(ctx, "node", session, req)
	must(t, err)
	if replay.Reconciled || len(replay.Envelopes) != 0 {
		t.Fatal("reconnect dispatched before enumeration")
	}
	replay, err = server.Sync(ctx, "node", session, req)
	must(t, err)
	must(t, journal.Acknowledge(ctx, replay.Uploaded))
	entries, err := store.Entries(ctx, order.ID, 0)
	must(t, err)
	if len(entries) != 5 {
		t.Fatalf("logical records duplicated: %+v", entries)
	}
	view, err := store.View(ctx, order.ID)
	must(t, err)
	if len(view.Delivery) != 2 || view.Delivery[0].Event.Receipt.Stage != state.ReceivedLocally || view.Delivery[1].Event.Receipt.Stage != state.ReceivedLocally {
		t.Fatalf("transport claimed CLI submission: %+v", view.Delivery)
	}
	pending, err := journal.Pending(ctx)
	must(t, err)
	if len(pending) != 3 || pending[0].Request.Request.Text != "Repair the filter" {
		t.Fatalf("unhandled local command lost: %+v", pending)
	}
	req, err = journal.Request(ctx, false)
	must(t, err)
	if len(req.Uploads) != 0 {
		t.Fatal("acknowledged uploads still pending")
	}
	again, err := server.Enqueue(ctx, order.Kitchen, envelope)
	must(t, err)
	if !again.AcceptedAt.Equal(accepted.AcceptedAt) || again.ReceivedAt == nil {
		t.Fatal("retry did not recover acceptance and receipt")
	}
}

func TestKitchenStaleContactRetainsExecutionAndPendingStop(t *testing.T) {
	ctx := context.Background()
	root, err := config.ResolveRoot(t.TempDir(), "")
	must(t, err)
	store, err := state.Open(ctx, root)
	must(t, err)
	defer store.Close()
	dir, err := root.Kitchens()
	must(t, err)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	server, err := NewServer(dir, store, func() time.Time { return now }, time.Minute)
	must(t, err)
	defer server.Close()
	c, session, err := server.Connect(ctx, "node", "Kitchen", Hello{ClientID: "disk", Capacity: 1})
	must(t, err)
	order, err := store.CreateOrder(ctx, "order", c.Kitchen, state.Request{Text: "Work", Projects: []state.ProjectSelection{{Project: "p_11111111111111111111111111111111", Repository: "https://github.com/example/app", SettingsRevision: 1}}})
	must(t, err)
	stop, err := store.Append(ctx, order.ID, state.Event{ID: "stop", At: now, Control: &state.Control{Kind: "interrupt", Stage: "requested"}})
	must(t, err)
	_, err = server.Enqueue(ctx, c.Kitchen, Envelope{ID: "event:stop", Order: order.ID, Entry: &stop})
	must(t, err)
	req := SyncRequest{Reconciled: true, Inventory: Inventory{Executions: []Execution{{Order: order.ID, Conversation: order.Conversation, Status: "active", ObservedAt: now}}}}
	_, err = server.Sync(ctx, "node", session, req)
	must(t, err)
	now = now.Add(2 * time.Minute)
	connections, err := server.Connections(ctx)
	must(t, err)
	if len(connections) != 1 || !connections[0].Stale || connections[0].Reconciled || connections[0].Inventory.Executions[0].Status != "active" {
		t.Fatalf("stale view altered active work: %+v", connections)
	}
	if connections[0].Deliveries[0].ReceivedAt != nil {
		t.Fatal("unacknowledged stop reported received")
	}
	view, err := store.View(ctx, order.ID)
	must(t, err)
	if len(view.Controls) != 1 || view.Controls[0].Event.Control.Stage != "requested" {
		t.Fatal("unreceived command reported as confirmed")
	}
	if _, _, err := server.Connect(ctx, "node", "Kitchen", Hello{ClientID: "replacement-disk", Capacity: 1}); err == nil {
		t.Fatal("missing disk silently replaced retained execution")
	}
	req.Inventory.Receipts = []string{"unknown-command"}
	out, err := server.Sync(ctx, "node", session, req)
	must(t, err)
	if out.Reconciled || len(out.MissingReceipts) != 1 || len(out.Envelopes) != 0 {
		t.Fatal("missing server receipt permitted dispatch")
	}
}

func TestKitchenConcurrentLocalReceiptHasOneLogicalRecord(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a, err := OpenJournal(dir)
	must(t, err)
	defer a.Close()
	b, err := OpenJournal(dir)
	must(t, err)
	defer b.Close()
	envelope := Envelope{ID: "event:message", Order: "order", Entry: &state.Entry{Order: "order", Event: state.Event{ID: "message", Message: &state.Message{Conversation: "conversation", Author: state.Owner, Text: "reply"}}}}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- b.Receive(ctx, []Envelope{envelope}, time.Now().UTC()) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	req, err := a.Request(ctx, true)
	must(t, err)
	if len(req.Inventory.Receipts) != 1 || len(req.Uploads) != 1 {
		t.Fatalf("duplicate receipt: %+v", req)
	}
	changed := envelope
	changed.Order = "other"
	if err := a.Receive(ctx, []Envelope{changed}, time.Now()); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("conflicting reuse: %v", err)
	}
}

func TestKitchenBufferedBacklogDrainsBeforeDispatchReadiness(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	journal, err := OpenJournal(dir)
	must(t, err)
	for i := 0; i < 140; i++ {
		must(t, journal.Buffer(ctx, Upload{Order: "order", Event: state.Event{ID: state.EventID(fmt.Sprintf("observed-%d", i)), At: time.Now().UTC(), Message: &state.Message{Conversation: "conversation", Author: state.Chef, Text: "supplied narration"}}}))
	}
	must(t, journal.Close())
	journal, err = OpenJournal(dir)
	must(t, err)
	defer journal.Close()
	first, err := journal.Request(ctx, true)
	must(t, err)
	if first.Reconciled || len(first.Uploads) == 0 || len(first.Uploads) >= 140 {
		t.Fatalf("backlog did not hold dispatch and bound its upload: %+v", first)
	}
	ids := []state.EventID{}
	for _, u := range first.Uploads {
		ids = append(ids, u.Event.ID)
	}
	must(t, journal.Acknowledge(ctx, ids))
	last, err := journal.Request(ctx, true)
	must(t, err)
	if !last.Reconciled || len(last.Uploads)+len(first.Uploads) != 140 {
		t.Fatalf("backlog lost records: %+v", last)
	}
	for _, u := range last.Uploads {
		ids = append(ids, u.Event.ID)
	}
	must(t, journal.Acknowledge(ctx, ids))
	final, err := journal.Request(ctx, true)
	must(t, err)
	if len(final.Uploads) != 0 {
		t.Fatal("acknowledged backlog still pending")
	}
}
