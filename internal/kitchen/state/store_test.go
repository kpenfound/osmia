package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

const projectID config.ProjectID = "p_11111111111111111111111111111111"

var observedAt = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func rootAt(t *testing.T, dir string) config.Root {
	t.Helper()
	root, err := config.ResolveRoot(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func openStore(t *testing.T, root config.Root) *Store {
	t.Helper()
	s, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func request() Request {
	return Request{
		Text: "Build filters across the selected applications.",
		Projects: []ProjectSelection{
			{Project: projectID, Repository: "https://github.com/example/web", SettingsRevision: 3},
			{Project: "p_22222222222222222222222222222222", Repository: "https://github.com/example/api", SettingsRevision: 7},
		},
		Design: &DesignPin{Project: projectID, Session: "design-a", BriefRevision: 4},
	}
}

func orderAt(t *testing.T, s *Store, operation OperationID) Order {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Register(ctx, "ki_test", "Test kitchen"); err != nil {
		t.Fatal(err)
	}
	o, err := s.CreateOrder(ctx, operation, "ki_test", request())
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func appendEvent(t *testing.T, s *Store, order OrderID, event Event) Entry {
	t.Helper()
	entry, err := s.Append(context.Background(), order, event)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestKitchenReopenPreservesSnapshotConversationAndEvidence(t *testing.T) {
	ctx := context.Background()
	root := rootAt(t, filepath.Join(t.TempDir(), "osmia"))
	s := openStore(t, root)
	o := orderAt(t, s, "hand-in")
	first := appendEvent(t, s, o.ID, Event{ID: "reply", At: observedAt, Message: &Message{Conversation: o.Conversation, Author: Owner, Text: "Keep filters inline."}})
	appendEvent(t, s, o.ID, Event{ID: "wake", At: observedAt, Wake: &Wake{Conversation: o.Conversation, Message: "reply", Reason: "owner reply"}})
	for i, stage := range []DeliveryStage{ReceivedLocally, SubmissionUncertain, Submitted} {
		appendEvent(t, s, o.ID, Event{ID: EventID(fmt.Sprint("receipt-", i)), At: observedAt, Receipt: &ClientReceipt{Event: "reply", Conversation: o.Conversation, Stage: stage, Evidence: "durable client reconciliation"}})
	}
	appendEvent(t, s, o.ID, Event{ID: "answer", At: observedAt.Add(-time.Hour), Message: &Message{Conversation: o.Conversation, Author: Chef, Text: "Inline filters are implemented."}})
	appendEvent(t, s, o.ID, Event{ID: "turn-end", At: observedAt, Observation: &ExecutionObservation{Conversation: o.Conversation, Kind: "turn-ended", Source: Provenance{Source: "cli-output", ObservedAt: observedAt}}})
	appendEvent(t, s, o.ID, Event{ID: "interrupt", At: observedAt, Control: &Control{Kind: "interrupt", Stage: "requested"}})
	appendEvent(t, s, o.ID, Event{ID: "stop-confirmed", At: observedAt, Control: &Control{Kind: "interrupt", Command: "interrupt", Stage: "confirmed"}})
	eligible := observedAt.Add(7 * 24 * time.Hour)
	appendEvent(t, s, o.ID, Event{ID: "retain", At: observedAt, Retention: &Retention{Kind: "retained", EligibleAt: &eligible, FinalTurn: "turn-end"}})
	want, err := s.View(ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, root)
	got, err := s.View(ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reopen changed retained records: got %+v, want %+v", got, want)
	}
	if got.Order.Request.Text != "Build filters across the selected applications." || got.Order.Request.Design.BriefRevision != 4 ||
		got.Order.Request.Projects[0].Repository != "https://github.com/example/web" || got.Order.Request.Projects[1].SettingsRevision != 7 {
		t.Fatalf("pinned request: %+v", got.Order.Request)
	}
	if len(got.Conversation) != 3 || got.Conversation[0].Event.ID != "reply" || got.Conversation[1].Event.ID != "answer" || got.Conversation[2].Event.Observation.Kind != TurnEnded || got.Through != 10 {
		t.Fatalf("conversation acceptance order: %+v", got)
	}
	if got.Delivery[0].Event.Receipt.Stage != ReceivedLocally || got.Delivery[1].Event.Receipt.Stage != SubmissionUncertain || got.Delivery[2].Event.Receipt.Stage != Submitted {
		t.Fatalf("delivery stages: %+v", got.Delivery)
	}
	if got.Controls[1].Event.Control.Command != "interrupt" || got.Retention[0].Event.Retention.FinalTurn != "turn-end" {
		t.Fatalf("control/retention identities: %+v", got)
	}
	recovered := appendEvent(t, s, o.ID, first.Event)
	if !reflect.DeepEqual(recovered, first) {
		t.Fatalf("retry changed accepted result: %+v != %+v", recovered, first)
	}
}

func TestKitchenIdentityRetriesCannotRewriteRequestsOrEvents(t *testing.T) {
	ctx := context.Background()
	root := rootAt(t, filepath.Join(t.TempDir(), "osmia"))
	s := openStore(t, root)
	o := orderAt(t, s, "hand-in")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, root)
	retry, err := s.CreateOrder(ctx, "hand-in", "ki_test", request())
	if err != nil || !reflect.DeepEqual(retry, o) {
		t.Fatalf("same operation: %+v, %v", retry, err)
	}
	for _, mutate := range []func(*Request){
		func(r *Request) { r.Text = "different brief" },
		func(r *Request) { r.Projects[0], r.Projects[1] = r.Projects[1], r.Projects[0] },
		func(r *Request) { r.Design.BriefRevision++ },
	} {
		r := request()
		mutate(&r)
		if _, err := s.CreateOrder(ctx, "hand-in", "ki_test", r); !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting request: %v", err)
		}
	}
	e := Event{ID: "reply", At: observedAt, Message: &Message{Conversation: o.Conversation, Author: Owner, Text: "Inline"}}
	first := appendEvent(t, s, o.ID, e)
	e.Message.Text = "Drawer"
	if _, err := s.Append(ctx, o.ID, e); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting event: %v", err)
	}
	o.Request.Text = "caller mutation"
	o.Request.Projects[0].Repository = "caller mutation"
	first.Event.Message.Text = "caller mutation"
	fresh, err := s.View(ctx, retry.ID)
	if err != nil || fresh.Order.Request.Text != request().Text || fresh.Conversation[0].Event.Message.Text != "Inline" {
		t.Fatalf("snapshot overwritten: %+v, %v", fresh, err)
	}
}

func TestKitchenConcurrentDuplicateAcceptanceHasOneResult(t *testing.T) {
	ctx := context.Background()
	root := rootAt(t, filepath.Join(t.TempDir(), "osmia"))
	stores := []*Store{openStore(t, root), openStore(t, root)}
	if _, err := stores[0].Register(ctx, "ki_test", "Test kitchen"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := stores[i%2]
			o, err := s.CreateOrder(ctx, "hand-in", "ki_test", request())
			if err == nil {
				_, err = s.Append(ctx, o.ID, Event{ID: "wake", At: observedAt, Wake: &Wake{Conversation: o.Conversation, Reason: "continue"}})
			}
			if err == nil {
				_, err = s.Append(ctx, o.ID, Event{ID: EventID(fmt.Sprint("news-", i)), At: observedAt, Wake: &Wake{Conversation: o.Conversation, Reason: "independent news"}})
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	orders, err := stores[0].Orders(ctx, "ki_test")
	if err != nil || len(orders) != 1 {
		t.Fatalf("orders: %+v, %v", orders, err)
	}
	entries, err := stores[0].Entries(ctx, orders[0].ID, 0)
	if err != nil || len(entries) != 17 || entries[0].Sequence != 1 {
		t.Fatalf("duplicate wake acceptance: %+v, %v", entries, err)
	}
	seen := map[EventID]bool{}
	for i, e := range entries {
		if e.Sequence != int64(i+1) || seen[e.Event.ID] {
			t.Fatalf("concurrent event ordering: %+v", entries)
		}
		seen[e.Event.ID] = true
	}
	tail, err := stores[1].Entries(ctx, orders[0].ID, 8)
	if err != nil || len(tail) != 9 || tail[0].Sequence != 9 || tail[8].Sequence != 17 {
		t.Fatalf("reconnect cursor: %+v, %v", tail, err)
	}
}

func TestKitchenConversationReplacementAndLinkedOrdersKeepHistory(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, rootAt(t, filepath.Join(t.TempDir(), "osmia")))
	original := orderAt(t, s, "original")
	appendEvent(t, s, original.ID, Event{ID: "unavailable", At: observedAt, Observation: &ExecutionObservation{Conversation: original.Conversation, Kind: "native-resume-unavailable", Source: Provenance{Source: "cli-no-start", ObservedAt: observedAt}}})
	replacement, err := s.ReplaceConversation(ctx, "replace", original.ID, original.Conversation, "native resume unavailable before start", "unavailable")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := s.ReplaceConversation(ctx, "replace", original.ID, original.Conversation, "native resume unavailable before start", "unavailable")
	if err != nil || !reflect.DeepEqual(retry, replacement) {
		t.Fatalf("replacement retry: %+v, %v", retry, err)
	}
	appendEvent(t, s, original.ID, Event{ID: "pending", At: observedAt, Message: &Message{Conversation: original.Conversation, Author: Owner, Text: "Continue the requested fix"}})
	appendEvent(t, s, original.ID, Event{ID: "replacement-delivery", At: observedAt, Receipt: &ClientReceipt{Event: "pending", Conversation: replacement.ID, Stage: Submitted, Evidence: "CLI acknowledged the pending input in the owner-chosen replacement"}})
	for _, stage := range []DeliveryStage{ReceivedLocally, ResendAuthorized} {
		if _, err := s.Append(ctx, original.ID, Event{ID: EventID(stage), At: observedAt, Receipt: &ClientReceipt{Event: "pending", Conversation: replacement.ID, Stage: stage, Evidence: "client"}}); err == nil {
			t.Fatal("replacement rewrote local receipt or resend provenance")
		}
	}
	appendEvent(t, s, original.ID, Event{ID: "new-input", At: observedAt, Message: &Message{Conversation: replacement.ID, Author: Owner, Text: "Review this result"}})
	if _, err := s.Append(ctx, original.ID, Event{ID: "reverse-delivery", At: observedAt, Receipt: &ClientReceipt{Event: "new-input", Conversation: original.Conversation, Stage: Submitted, Evidence: "client"}}); err == nil {
		t.Fatal("receipt sent replacement input to a retired ancestor")
	}
	appendEvent(t, s, original.ID, Event{ID: "replacement-answer", At: observedAt, Message: &Message{Conversation: replacement.ID, Author: Chef, Text: "Continuing with the supplied transcript."}})
	for _, reason := range []LinkReason{FollowUp, LostMachine} {
		r := request()
		r.Design = nil
		r.Parent = &OrderLink{Order: original.ID, Reason: reason}
		linked, err := s.CreateOrder(ctx, OperationID(reason), "ki_test", r)
		if err != nil || linked.ID == original.ID || linked.Conversation == original.Conversation {
			t.Fatalf("linked new order: %+v, %v", linked, err)
		}
	}
	view, err := s.View(ctx, original.ID)
	if err != nil || len(view.Conversations) != 2 || view.Conversations[0].ID != original.Conversation || view.Conversations[1].Replaces != original.Conversation {
		t.Fatalf("preserved conversations: %+v, %v", view, err)
	}
}

func TestKitchenReferencesCannotCrossOrdersOrInventSubmission(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, rootAt(t, filepath.Join(t.TempDir(), "osmia")))
	a := orderAt(t, s, "a")
	b := orderAt(t, s, "b")
	appendEvent(t, s, a.ID, Event{ID: "reply-a", At: observedAt, Message: &Message{Conversation: a.Conversation, Author: Owner, Text: "A"}})
	for _, event := range []Event{
		{ID: "cross-conversation", At: observedAt, Message: &Message{Conversation: a.Conversation, Author: Owner, Text: "B"}},
		{ID: "cross-receipt", At: observedAt, Receipt: &ClientReceipt{Event: "reply-a", Conversation: b.Conversation, Stage: Submitted, Evidence: "client"}},
		{ID: "invented-receipt", At: observedAt, Receipt: &ClientReceipt{Event: "missing", Conversation: b.Conversation, Stage: Submitted, Evidence: "client"}},
	} {
		if _, err := s.Append(ctx, b.ID, event); !errors.Is(err, ErrNotFound) {
			t.Fatalf("cross-order or missing reference accepted: %v", err)
		}
	}
	if _, err := s.Append(ctx, a.ID, Event{ID: "reply-a", At: observedAt, Wake: &Wake{Conversation: a.Conversation, Reason: "reuse"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-kind identity reuse: %v", err)
	}
	if _, err := s.Append(ctx, a.ID, Event{ID: "ambiguous", At: observedAt, Wake: &Wake{Conversation: a.Conversation, Reason: "wake"}, Control: &Control{Kind: "interrupt", Stage: "requested"}}); err == nil {
		t.Fatal("multiple event payloads accepted")
	}
	if _, err := s.Append(ctx, a.ID, Event{ID: "unbound-turn", At: observedAt, Observation: &ExecutionObservation{Kind: TurnEnded, Source: Provenance{Source: "cli", ObservedAt: observedAt}}}); err == nil {
		t.Fatal("turn end without a conversation accepted")
	}
	entries, err := s.Entries(ctx, b.ID, 0)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected operations left events: %+v, %v", entries, err)
	}
}

func TestKitchenInitializationPreservesFactoryStores(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	root := rootAt(t, filepath.Join(base, "osmia"))
	project := config.Project{ID: projectID, Clone: filepath.Join(base, "target")}
	factory, err := trace.Create(ctx, root, project, observedAt, trace.Actor{Kind: "owner", ID: "local"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { factory.Close() })
	before, err := factory.Workstreams()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := root.ProjectTrace(projectID)
	if err != nil {
		t.Fatal(err)
	}
	factoryDB, err := os.ReadFile(trace.TraceDatabase(dir))
	if err != nil {
		t.Fatal(err)
	}
	s := openStore(t, root)
	order := orderAt(t, s, "kitchen")
	if _, err := config.ParseWorkstreamID(string(order.ID)); err == nil {
		t.Fatal("kitchen order accepted as workstream ID")
	}
	if _, err := s.Register(ctx, KitchenID("w_11111111111111111111111111111111"), "worker"); err == nil {
		t.Fatal("worker identity accepted as kitchen")
	}
	after, err := factory.Workstreams()
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("kitchen registered as factory workstream: %v, %v", after, err)
	}
	currentDB, err := os.ReadFile(trace.TraceDatabase(dir))
	if err != nil || !reflect.DeepEqual(factoryDB, currentDB) {
		t.Fatalf("factory database modified: %v", err)
	}
	if _, err := os.Stat(project.Clone); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target clone touched: %v", err)
	}
}

func TestKitchenInterruptedInitializationIsRerunnable(t *testing.T) {
	if path := os.Getenv("OSMIA_KITCHEN_INIT_CRASH"); path != "" {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(schema); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA application_id = %d", applicationID)); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	root := rootAt(t, filepath.Join(t.TempDir(), "osmia"))
	dir, err := root.Kitchens()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestKitchenInterruptedInitializationIsRerunnable$")
	cmd.Env = append(os.Environ(), "OSMIA_KITCHEN_INIT_CRASH="+filepath.Join(dir, "kitchen.db"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialization interruption: %v\n%s", err, out)
	}
	s := openStore(t, root)
	o := orderAt(t, s, "after-interruption")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, root)
	got, err := reopened.Order(context.Background(), o.ID)
	if err != nil || !reflect.DeepEqual(got, o) {
		t.Fatalf("recovered initialization: %+v, %v", got, err)
	}
}

func TestKitchenOpenRefusesForeignDatabaseAndRedirects(t *testing.T) {
	t.Run("foreign database", func(t *testing.T) {
		root := rootAt(t, filepath.Join(t.TempDir(), "osmia"))
		dir, err := root.Kitchens()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(dir, "kitchen.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("CREATE TABLE preserved(value TEXT); INSERT INTO preserved VALUES('keep me')"); err != nil {
			t.Fatal(err)
		}
		if s, err := Open(context.Background(), root); err == nil {
			s.Close()
			t.Fatal("foreign database accepted")
		}
		var got string
		if err := db.QueryRow("SELECT value FROM preserved").Scan(&got); err != nil || got != "keep me" {
			t.Fatalf("foreign store overwritten: %q, %v", got, err)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		base := t.TempDir()
		root := rootAt(t, filepath.Join(base, "osmia"))
		if err := os.MkdirAll(root.String(), 0700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(base, "target")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root.String(), "kitchens")); err != nil {
			t.Fatal(err)
		}
		if s, err := Open(context.Background(), root); err == nil {
			s.Close()
			t.Fatal("redirected store accepted")
		}
		entries, err := os.ReadDir(target)
		if err != nil || len(entries) != 0 {
			t.Fatalf("redirect target modified: %v, %v", entries, err)
		}
	})
}
