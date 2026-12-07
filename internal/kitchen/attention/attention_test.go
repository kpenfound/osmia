package attention_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/attention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func attentionFixture(t *testing.T) (attention.Controller, state.Order) {
	t.Helper()
	ctx := context.Background()
	root, err := config.ResolveRoot(filepath.Join(t.TempDir(), "osmia"), "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if _, err := store.Register(ctx, "ki_test", "Test kitchen"); err != nil {
		t.Fatal(err)
	}
	order, err := store.CreateOrder(ctx, "attention-order", "ki_test", state.Request{Text: "Build filters", Projects: []state.ProjectSelection{{Project: "p_11111111111111111111111111111111", Repository: "local", SettingsRevision: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := root.Kitchens()
	if err != nil {
		t.Fatal(err)
	}
	return attention.Controller{Directory: dir, Store: store, WebhookConfigured: true}, order
}

func end(t *testing.T, c attention.Controller, order state.Order, id state.EventID) {
	t.Helper()
	at := time.Now().UTC()
	_, err := c.Store.Append(context.Background(), order.ID, state.Event{ID: id, At: at, Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: at}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestKitchenAttentionClaimsWebhookBeforeUncertainPost(t *testing.T) {
	ctx := context.Background()
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed", true: "interrupted"}[interrupted], func(t *testing.T) {
			c, order := attentionFixture(t)
			if _, err := c.Subscribe(ctx, order.Kitchen, attention.Subscription{Webhook: true}); err != nil {
				t.Fatal(err)
			}
			end(t, c, order, "end")
			calls := 0
			func() {
				defer func() {
					if got := recover(); got != nil && got != "interrupted" {
						panic(got)
					}
				}()
				err := c.Deliver(ctx, order.Kitchen, func(context.Context, state.OrderID, attention.Event) error {
					calls++
					if interrupted {
						panic("interrupted")
					}
					return errors.New("request may have reached webhook")
				})
				if err != nil {
					t.Fatal(err)
				}
			}()
			reopened := attention.Controller{Directory: c.Directory, Store: c.Store, WebhookConfigured: true}
			if err := reopened.Deliver(ctx, order.Kitchen, func(context.Context, state.OrderID, attention.Event) error { calls++; return nil }); err != nil {
				t.Fatal(err)
			}
			view, err := reopened.View(ctx, order.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := "failed"
			if interrupted {
				want = "attempted"
			}
			if calls != 1 || len(view.Events) != 1 || view.Events[0].Webhook != want || view.Unread != 1 || !view.Events[0].InApp {
				t.Fatalf("uncertain webhook replayed or lost unread access: calls=%d view=%+v", calls, view)
			}
		})
	}
}

func TestKitchenAttentionConcurrentReadAndDeliveryPreserveGaps(t *testing.T) {
	ctx := context.Background()
	c, order := attentionFixture(t)
	if _, err := c.Subscribe(ctx, order.Kitchen, attention.Subscription{Webhook: true}); err != nil {
		t.Fatal(err)
	}
	end(t, c, order, "first")
	end(t, c, order, "last")
	var wg sync.WaitGroup
	var mu sync.Mutex
	calls := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.MarkRead(ctx, order.ID, attention.Read{Events: []state.EventID{"last"}}); err != nil {
				t.Error(err)
			}
			if err := c.Deliver(ctx, order.Kitchen, func(context.Context, state.OrderID, attention.Event) error {
				mu.Lock()
				calls++
				mu.Unlock()
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	view, err := c.View(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || view.Unread != 1 || view.ReadThrough != 0 || view.Responses[0].Read || !view.Responses[1].Read {
		t.Fatalf("calls=%d view=%+v", calls, view)
	}
}

func TestKitchenAttentionPreferenceBoundaryConsumesUnseenHistory(t *testing.T) {
	ctx := context.Background()
	c, order := attentionFixture(t)
	end(t, c, order, "before-subscription")
	if _, err := c.Subscribe(ctx, order.Kitchen, attention.Subscription{Webhook: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetMute(ctx, order.ID, attention.Mute{Muted: true}); err != nil {
		t.Fatal(err)
	}
	end(t, c, order, "during-mute")
	if _, err := c.SetMute(ctx, order.ID, attention.Mute{}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	post := func(context.Context, state.OrderID, attention.Event) error { calls++; return nil }
	if err := c.Deliver(ctx, order.Kitchen, post); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("enabling or unmuting replayed history")
	}
	end(t, c, order, "after-unmute")
	if err := c.Deliver(ctx, order.Kitchen, post); err != nil {
		t.Fatal(err)
	}
	view, err := c.View(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || view.Unread != 3 || len(view.Events) != 3 || view.Events[1].InApp || !view.Events[2].InApp {
		t.Fatalf("calls=%d view=%+v", calls, view)
	}
}

func TestKitchenAttentionOperationalBlocksAlertOnNewOccurrence(t *testing.T) {
	ctx := context.Background()
	c, order := attentionFixture(t)
	for _, reason := range []string{"Login repair required", "Login repair required", "", "Login repair required"} {
		if err := c.Report(ctx, order.ID, "login", reason); err != nil {
			t.Fatal(err)
		}
	}
	var signals []attention.Signal
	c.Signals = func(context.Context, state.Order) ([]attention.Signal, error) { return signals, nil }
	signals = []attention.Signal{{Key: "skills", Reason: "Skills synchronization failed"}}
	for i := 0; i < 2; i++ {
		if _, err := c.View(ctx, order.ID); err != nil {
			t.Fatal(err)
		}
	}
	signals = nil
	if _, err := c.View(ctx, order.ID); err != nil {
		t.Fatal(err)
	}
	signals = []attention.Signal{{Key: "skills", Reason: "Skills synchronization failed"}}
	view, err := c.View(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Events) != 4 || view.Unread != 0 {
		t.Fatalf("blocks repeated or invented responses: %+v", view)
	}
	for _, event := range view.Events {
		if !event.InApp || event.Webhook != "skipped" {
			t.Fatal(event)
		}
	}
}

func TestKitchenMuteSuppressesOnlyItsOrderAndQueuedWebhook(t *testing.T) {
	ctx := context.Background()
	c, first := attentionFixture(t)
	second, err := c.Store.CreateOrder(ctx, "another-order", first.Kitchen, first.Request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Subscribe(ctx, first.Kitchen, attention.Subscription{Webhook: true}); err != nil {
		t.Fatal(err)
	}
	end(t, c, first, "queued-before-mute")
	if _, err := c.SetMute(ctx, first.ID, attention.Mute{Muted: true}); err != nil {
		t.Fatal(err)
	}
	end(t, c, first, "muted")
	end(t, c, second, "other-order")
	var delivered []state.OrderID
	if err := c.Deliver(ctx, first.Kitchen, func(_ context.Context, id state.OrderID, _ attention.Event) error {
		delivered = append(delivered, id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || delivered[0] != second.ID {
		t.Fatalf("per-order mute: %v", delivered)
	}
	view, err := c.View(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Unread != 2 || view.Events[0].Webhook != "suppressed" || view.Events[1].InApp {
		t.Fatal(view)
	}
	if _, err := c.SetMute(ctx, first.ID, attention.Mute{}); err != nil {
		t.Fatal(err)
	}
	c.WebhookConfigured = false
	end(t, c, first, "channel-unconfigured")
	if err := c.Deliver(ctx, first.Kitchen, func(_ context.Context, id state.OrderID, _ attention.Event) error {
		delivered = append(delivered, id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.WebhookConfigured = true
	if err := c.Deliver(ctx, first.Kitchen, func(_ context.Context, id state.OrderID, _ attention.Event) error {
		delivered = append(delivered, id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 {
		t.Fatal("unmute or configured channel replayed history")
	}
}

func TestKitchenPRSubscriptionDeduplicatesUnchangedPollSamples(t *testing.T) {
	ctx := context.Background()
	c, order := attentionFixture(t)
	fact := state.PullRequestFact{Project: order.Request.Projects[0].Project, Repository: "example/app", Number: 1, Head: "first", State: "open", Confirmed: true, Association: state.Provenance{Source: "owner", ObservedAt: time.Now().UTC()}}
	sample := func(id state.EventID) {
		t.Helper()
		fact.ObservedAt = time.Now().UTC()
		_, err := c.Store.Append(ctx, order.ID, state.Event{ID: id, At: fact.ObservedAt, Observation: &state.ExecutionObservation{Kind: "kitchen-pr-observed", PullRequest: &fact, Source: state.Provenance{Source: "fake-github", ObservedAt: fact.ObservedAt}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	sample("before-subscription")
	if _, err := c.Subscribe(ctx, order.Kitchen, attention.Subscription{PREvents: true}); err != nil {
		t.Fatal(err)
	}
	sample("same-facts-after-subscription")
	view, err := c.View(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Events) != 0 {
		t.Fatal("enabling PR alerts replayed existing facts")
	}
	fact.Head = "second"
	sample("new-head")
	sample("same-head-again")
	view, err = c.View(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Events) != 1 || view.Events[0].ID != "new-head" || !view.Events[0].InApp || view.Unread != 0 {
		t.Fatalf("PR sample deduplication: %+v", view)
	}
	if _, err := c.SetMute(ctx, order.ID, attention.Mute{Muted: true}); err != nil {
		t.Fatal(err)
	}
	fact.State = "closed"
	sample("closed-while-muted")
	if _, err := c.SetMute(ctx, order.ID, attention.Mute{}); err != nil {
		t.Fatal(err)
	}
	c = attention.Controller{Directory: c.Directory, Store: c.Store}
	sample("closed-after-restart")
	view, err = c.View(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Events) != 2 || view.Events[1].InApp {
		t.Fatalf("unmute/restart replayed PR facts: %+v", view)
	}
}
