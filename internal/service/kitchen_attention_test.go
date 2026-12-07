package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/attention"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func attentionOrder(t *testing.T, rig *fleetRig) (state.Order, api.ClientConnectResponse) {
	t.Helper()
	connected, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
	if out.status != http.StatusOK {
		t.Fatalf("connect: %s", out.body)
	}
	order, err := rig.s.KitchenStore().CreateOrder(context.Background(), "attention-order", connected.Kitchen.Kitchen, state.Request{Text: "Build filters", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	return order, connected
}

func attentionUpload(t *testing.T, rig *fleetRig, connected api.ClientConnectResponse, order state.Order, id state.EventID, text, failure string) transport.Upload {
	t.Helper()
	at := rig.clock.now()
	upload := transport.Upload{Order: order.ID, Event: state.Event{ID: id, At: at, Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: order.Conversation, Text: text, Error: failure, Source: state.Provenance{Source: "fake-cli", ObservedAt: at}}}}
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true, Uploads: []transport.Upload{upload}}))
	return upload
}

func TestKitchenAttentionExactReadsSurviveServiceRestartAndReplay(t *testing.T) {
	ctx := context.Background()
	rig := newFleetRig(t, "")
	order, connected := attentionOrder(t, rig)
	first := attentionUpload(t, rig, connected, order, "empty", "", "")
	attentionUpload(t, rig, connected, order, "error", "", "Provider failed")
	attentionUpload(t, rig, connected, order, "prose", "Should filters stay inline?", "")
	view, err := rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if view.Unread != 3 || view.ReadThrough != 0 || len(view.Events) != 3 {
		t.Fatalf("observed ends: %+v", view)
	}
	for _, event := range view.Events {
		if !event.InApp || event.Webhook != "skipped" {
			t.Fatal(event)
		}
	}
	view, err = rig.c.ReadKitchenResponses(ctx, order.ID, attention.Read{Events: []state.EventID{"prose"}})
	fixturekit.Must(t, err)
	if view.Unread != 2 || view.ReadThrough != 0 || view.Responses[0].Read || !view.Responses[2].Read {
		t.Fatalf("reading latest consumed older responses: %+v", view)
	}
	_, err = rig.c.ReadKitchenResponses(ctx, order.ID, attention.Read{Events: []state.EventID{"empty", "unknown"}})
	if err == nil {
		t.Fatal("unknown response accepted")
	}
	opts := rig.s.options
	fixturekit.Must(t, rig.s.Close())
	rig.s, rig.c = start(t, opts)
	rig.base = "http://" + rig.s.TailnetAddr()
	connected, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
	if out.status != http.StatusOK {
		t.Fatalf("reconnect: %s", out.body)
	}
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{first}, Reconciled: true}))
	view, err = rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if view.Unread != 2 || len(view.Events) != 3 || view.Responses[0].Read {
		t.Fatalf("restart/replay lost read gaps or duplicated events: %+v", view)
	}
	view, err = rig.c.ReadKitchenResponses(ctx, order.ID, attention.Read{Events: []state.EventID{"empty"}})
	fixturekit.Must(t, err)
	if view.Unread != 1 || view.ReadThrough != view.Responses[0].Sequence {
		t.Fatalf("watermark crossed unread error: %+v", view)
	}
	var history state.OrderView
	fixturekit.Must(t, rig.c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(order.ID), nil, &history))
	if len(history.Conversation) != 3 || history.Conversation[1].Event.Observation.Error != "Provider failed" || history.Conversation[2].Event.Observation.Text != "Should filters stay inline?" {
		t.Fatal("attention changed supplied conversation")
	}
}

func TestKitchenSubscriptionMuteUsesConfiguredWebhookWithoutReplay(t *testing.T) {
	ctx := context.Background()
	hook := fixturekit.NewWebhook(t)
	rig := newFleetRig(t, fmt.Sprintf("\n[notify]\nwebhook = %q\n", hook.Hook()))
	order, connected := attentionOrder(t, rig)
	defaults, err := rig.c.KitchenSubscriptions(ctx, order.Kitchen)
	fixturekit.Must(t, err)
	if defaults.Webhook || defaults.PREvents {
		t.Fatal(defaults)
	}
	attentionUpload(t, rig, connected, order, "before-enable", "", "")
	_, err = rig.c.SubscribeKitchen(ctx, order.Kitchen, attention.Subscription{Webhook: true})
	fixturekit.Must(t, err)
	rig.s.notifier.kitchenPass(ctx)
	if len(hook.Received()) != 0 {
		t.Fatal("subscription replayed history")
	}
	upload := attentionUpload(t, rig, connected, order, "enabled", "Ordinary response", "")
	rig.s.notifier.kitchenPass(ctx)
	if got := hook.Received(); len(got) != 1 || !strings.Contains(got[0], "Order: "+string(order.ID)) || strings.Contains(got[0], "Workstream:") {
		t.Fatalf("kitchen webhook identity: %q", got)
	}
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{upload}, Reconciled: true}))
	rig.s.notifier.kitchenPass(ctx)
	_, err = rig.c.MuteKitchenOrder(ctx, order.ID, attention.Mute{Muted: true})
	fixturekit.Must(t, err)
	attentionUpload(t, rig, connected, order, "muted", "", "Error while muted")
	view, err := rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if view.Unread != 3 || len(view.Events) != 3 || view.Events[2].InApp {
		t.Fatalf("mute lost unread/history or alerted: %+v", view)
	}
	_, err = rig.c.MuteKitchenOrder(ctx, order.ID, attention.Mute{})
	fixturekit.Must(t, err)
	rig.s.notifier.kitchenPass(ctx)
	if len(hook.Received()) != 1 {
		t.Fatal("replay or unmute repeated alerts")
	}
	attentionUpload(t, rig, connected, order, "fresh", "", "")
	rig.s.notifier.kitchenPass(ctx)
	if len(hook.Received()) != 2 {
		t.Fatal("future unmuted turn did not notify")
	}
	opts := rig.s.options
	fixturekit.Must(t, rig.s.Close())
	rig.s, rig.c = start(t, opts)
	rig.s.notifier.kitchenPass(ctx)
	if len(hook.Received()) != 2 {
		t.Fatal("restart resent settled webhook")
	}
	prefs, err := rig.c.KitchenSubscriptions(ctx, order.Kitchen)
	fixturekit.Must(t, err)
	if !prefs.Webhook || prefs.PREvents {
		t.Fatalf("subscription not durable: %+v", prefs)
	}
}

func TestKitchenAttentionKeepsPRActivityOptInAndExplicitRepairAlerts(t *testing.T) {
	ctx := context.Background()
	rig := newFleetRig(t, "")
	order, connected := attentionOrder(t, rig)
	at := time.Now().UTC()
	appendNews := func(id state.EventID) {
		t.Helper()
		_, err := rig.s.KitchenStore().Append(ctx, order.ID, state.Event{ID: id, At: at, Observation: &state.ExecutionObservation{Kind: "kitchen-pr-news", Text: "CI failed", Source: state.Provenance{Source: "fake-github", ObservedAt: at}}})
		fixturekit.Must(t, err)
	}
	appendNews("pr-default")
	view, err := rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != 0 || view.Unread != 0 {
		t.Fatal("raw PR event alerted by default")
	}
	_, err = rig.c.SubscribeKitchen(ctx, order.Kitchen, attention.Subscription{PREvents: true})
	fixturekit.Must(t, err)
	appendNews("pr-opted-in")
	view, err = rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != 1 || view.Events[0].Kind != "pr-event" || !view.Events[0].InApp || view.Unread != 0 {
		t.Fatalf("PR opt-in: %+v", view)
	}
	for i := 0; i < 2; i++ {
		denied := decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/admit"), control.AdmissionRequest{Order: order.ID, Invocation: "needs-repair", Readiness: control.Readiness{Reconciled: true}}))
		if denied.Allowed {
			t.Fatal("repair was not an explicit admission block")
		}
	}
	view, err = rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != 3 {
		t.Fatalf("repeated admission alerted twice: %+v", view)
	}
	accepted, err := rig.c.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "reply", Conversation: order.Conversation, Kind: "message", Text: "Keep filters inline"})
	fixturekit.Must(t, err)
	receipt := transport.Upload{Order: order.ID, Event: state.Event{ID: "uncertain", At: at, Receipt: &state.ClientReceipt{Event: accepted.Entry.Event.ID, Conversation: order.Conversation, Stage: state.SubmissionUncertain, Evidence: "CLI acknowledgement lost"}}}
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{receipt}}))
	_, err = rig.s.KitchenStore().Append(ctx, order.ID, state.Event{ID: "cleanup-permission", At: at, Retention: &state.Retention{Kind: "permission-required", Reason: "Unpublished work needs owner permission"}})
	fixturekit.Must(t, err)
	view, err = rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != 5 || view.Unread != 0 {
		t.Fatalf("explicit repair/delivery/cleanup blocks: %+v", view)
	}
	delivery, err := rig.c.KitchenDelivery(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(delivery.Deliveries) != 1 || delivery.Deliveries[0].Stage != "submission-uncertain" {
		t.Fatal("attention acknowledged delivery")
	}
	var history state.OrderView
	fixturekit.Must(t, rig.c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(order.ID), nil, &history))
	if len(history.Activity) != 2 || len(history.Retention) != 1 || len(history.Delivery) != 1 {
		t.Fatalf("attention changed Activity/repair history: %+v", history)
	}
}

func TestKitchenRetryExhaustionProducesOneDurableOperationalAlert(t *testing.T) {
	ctx := context.Background()
	opts := fixture(t)
	clock := &fleetClock{t: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	opts.Reconciliation.Now = clock.now
	s, owner := start(t, opts)
	_, err := s.KitchenStore().Register(ctx, "ki_retry_attention", "Retry attention")
	fixturekit.Must(t, err)
	order, err := s.KitchenStore().CreateOrder(ctx, "retry-attention", "ki_retry_attention", state.Request{Text: "Retain the work", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	observe := func(invocation string) {
		t.Helper()
		for _, kind := range []state.ObservationKind{state.ProviderLimited, state.TurnEnded} {
			_, err := s.KitchenStore().Append(ctx, order.ID, state.Event{ID: state.EventID(invocation + ":" + string(kind)), At: clock.now(), Observation: &state.ExecutionObservation{Invocation: invocation, Conversation: order.Conversation, Kind: kind, Source: state.Provenance{Source: "fake-provider", ObservedAt: clock.now()}}})
			fixturekit.Must(t, err)
		}
	}
	observe("initial")
	for i := 0; i < 6; i++ {
		status, err := owner.KitchenRetry(ctx, order.ID)
		fixturekit.Must(t, err)
		if status.NextEligibleAt == nil {
			t.Fatal("retry ended before six attempts")
		}
		clock.advance(status.NextEligibleAt.Sub(clock.now()))
		invocation := fmt.Sprintf("retry-%d", i)
		allowed, err := s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: order.ID, Invocation: invocation, Readiness: control.Readiness{Prepared: true, Authenticated: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
		fixturekit.Must(t, err)
		if !allowed.Allowed {
			t.Fatal(allowed.Holds)
		}
		fixturekit.Must(t, s.KitchenControls().Complete(ctx, control.Outcome{Order: order.ID, Invocation: invocation, Acceptance: "accepted", Evidence: "Fake CLI accepted retry"}))
		observe(invocation)
	}
	view, err := owner.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if view.Unread != 7 || len(view.Events) != 8 || view.Events[7].Kind != "operational-block" || !view.Events[7].InApp {
		t.Fatalf("retry exhaustion: %+v", view)
	}
	fixturekit.Must(t, s.Close())
	s, owner = start(t, opts)
	again, err := owner.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(again.Events) != 8 || again.Events[7].ID != view.Events[7].ID {
		t.Fatalf("restart repeated exhausted retry alert: %+v", again)
	}
}

func TestKitchenExecutionAttentionRequiresExplicitUncertainEvidence(t *testing.T) {
	ctx := context.Background()
	rig := newFleetRig(t, "")
	order, connected := attentionOrder(t, rig)
	for i := 0; i < 2; i++ {
		decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
	}
	grant := decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/admit"), control.AdmissionRequest{Order: order.ID, Invocation: "lead", Readiness: control.Readiness{Prepared: true, Authenticated: true, Reconciled: true}}))
	if !grant.Allowed {
		t.Fatal(grant.Holds)
	}
	view, err := rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != 0 {
		t.Fatalf("admission reservation inferred an actionable failure: %+v", view)
	}
	for i := 0; i < 2; i++ {
		decodeReply[api.MutationResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/outcome"), control.Outcome{Order: order.ID, Invocation: "lead", Acceptance: "unknown", Evidence: "CLI acknowledgement lost"}))
	}
	at := rig.clock.now()
	upload := transport.Upload{Order: order.ID, Event: state.Event{ID: "execution-unknown", At: at, Observation: &state.ExecutionObservation{Kind: "execution-uncertain", Invocation: "lead", Conversation: order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: at}}}}
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{upload}}))
	view, err = rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != 1 || view.Events[0].Reason != attention.ExecutionRepair || !view.Events[0].InApp {
		t.Fatalf("explicit evidence repeated or failed to alert: %+v", view)
	}
}

func TestKitchenExecutionEvidenceDoesNotReplayAfterRepairAndRestart(t *testing.T) {
	for _, route := range []string{"outcome", "reconcile"} {
		for _, muted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/muted=%t", route, muted), func(t *testing.T) {
				ctx := context.Background()
				hook := fixturekit.NewWebhook(t)
				rig := newFleetRig(t, fmt.Sprintf("\n[notify]\nwebhook = %q\n", hook.Hook()))
				order, connected := attentionOrder(t, rig)
				post := func(action string, body any) {
					t.Helper()
					decodeReply[api.MutationResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/"+action), body))
				}
				admit := func(invocation string) {
					t.Helper()
					for range 2 {
						decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
					}
					grant := decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/admit"), control.AdmissionRequest{Order: order.ID, Invocation: invocation, Readiness: control.Readiness{Prepared: true, Authenticated: true, Reconciled: true}}))
					if !grant.Allowed {
						t.Fatal(grant.Holds)
					}
				}
				evidence := func(invocation string) any {
					if route == "outcome" {
						return control.Outcome{Order: order.ID, Invocation: invocation, Acceptance: "unknown", Evidence: "CLI acknowledgement lost"}
					}
					return control.Reconciliation{Order: order.ID, Invocation: invocation, Status: "uncertain", Acceptance: "unknown", Evidence: "CLI acknowledgement lost"}
				}
				_, err := rig.c.SubscribeKitchen(ctx, order.Kitchen, attention.Subscription{Webhook: true})
				fixturekit.Must(t, err)
				_, err = rig.c.MuteKitchenOrder(ctx, order.ID, attention.Mute{Muted: muted})
				fixturekit.Must(t, err)
				admit("first")
				post(route, evidence("first"))
				rig.s.notifier.kitchenPass(ctx)
				view, err := rig.c.KitchenAttention(ctx, order.ID)
				fixturekit.Must(t, err)
				if len(view.Events) != 1 || view.Events[0].InApp == muted {
					t.Fatalf("initial uncertainty: %+v", view)
				}
				at := rig.clock.now()
				upload := transport.Upload{Order: order.ID, Event: state.Event{ID: "turn-end", At: at, Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Invocation: "first", Conversation: order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: at}}}}
				decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true, Uploads: []transport.Upload{upload}}))
				rig.s.notifier.kitchenPass(ctx)
				_, err = rig.c.MuteKitchenOrder(ctx, order.ID, attention.Mute{})
				fixturekit.Must(t, err)
				opts := rig.s.options
				fixturekit.Must(t, rig.s.Close())
				rig.s, rig.c = start(t, opts)
				rig.base = "http://" + rig.s.TailnetAddr()
				var out reply
				connected, out = rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
				if out.status != http.StatusOK {
					t.Fatalf("reconnect: %s", out.body)
				}
				post(route, evidence("first"))
				rig.s.notifier.kitchenPass(ctx)
				view, err = rig.c.KitchenAttention(ctx, order.ID)
				fixturekit.Must(t, err)
				posts := 2
				if muted {
					posts = 0
				}
				if len(view.Events) != 2 || view.Unread != 1 || len(hook.Received()) != posts {
					t.Fatalf("replayed evidence alerted after repair/restart: posts=%d view=%+v", len(hook.Received()), view)
				}
				post("reconcile", control.Reconciliation{Order: order.ID, Invocation: "first", Status: "quiet", Acceptance: "accepted", Evidence: "Session and side effects reconciled"})
				admit("second")
				post(route, evidence("second"))
				rig.s.notifier.kitchenPass(ctx)
				view, err = rig.c.KitchenAttention(ctx, order.ID)
				fixturekit.Must(t, err)
				if len(view.Events) != 3 || !view.Events[2].InApp || len(hook.Received()) != posts+1 {
					t.Fatalf("new invocation failed to alert: posts=%d view=%+v", len(hook.Received()), view)
				}
			})
		}
	}
}

func TestKitchenIgnoredExecutionEvidencePreservesCurrentAttention(t *testing.T) {
	ctx := context.Background()
	hook := fixturekit.NewWebhook(t)
	rig := newFleetRig(t, fmt.Sprintf("\n[notify]\nwebhook = %q\n", hook.Hook()))
	order, connected := attentionOrder(t, rig)
	post := func(action string, body any) {
		t.Helper()
		decodeReply[api.MutationResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/"+action), body))
	}
	accepted, err := rig.c.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "reply", Conversation: order.Conversation, Kind: "message", Text: "Keep the filters inline"})
	fixturekit.Must(t, err)
	for range 2 {
		decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
	}
	grant := decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/admit"), control.AdmissionRequest{Order: order.ID, Invocation: "released", Readiness: control.Readiness{Prepared: true, Authenticated: true, Reconciled: true}}))
	if !grant.Allowed {
		t.Fatal(grant.Holds)
	}
	at := rig.clock.now()
	upload := transport.Upload{Order: order.ID, Event: state.Event{ID: "uncertain-receipt", At: at, Receipt: &state.ClientReceipt{Event: accepted.Entry.Event.ID, Invocation: "released", Conversation: order.Conversation, Stage: state.SubmissionUncertain, Evidence: "CLI acknowledgement lost"}}}
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{upload}}))
	_, err = rig.c.RecoverKitchen(ctx, order.ID, recovery.Choice{Operation: "resend", Action: "resend", Target: accepted.Entry.Event.ID})
	fixturekit.Must(t, err)
	var history state.OrderView
	fixturekit.Must(t, rig.c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(order.ID), nil, &history))
	var choice state.EventID
	for _, entry := range history.Controls {
		if entry.Event.Control.Kind == "delivery-resend" {
			choice = entry.Event.ID
		}
	}
	if choice == "" {
		t.Fatal("owner resend command missing")
	}
	post("reconcile", control.Reconciliation{Order: order.ID, Invocation: "released", Status: "quiet", Acceptance: "unknown", Evidence: "Owner accepts unresolved submission", OwnerChoice: choice})
	_, err = rig.c.SubscribeKitchen(ctx, order.Kitchen, attention.Subscription{Webhook: true})
	fixturekit.Must(t, err)
	before, err := rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(before.Events) != 1 || before.Events[0].Reason != "CLI acknowledgement lost" {
		t.Fatalf("release inferred an execution block: %+v", before)
	}
	post("outcome", control.Outcome{Order: order.ID, Invocation: "released", Acceptance: "unknown", Evidence: "Late outcome for released invocation"})
	post("reconcile", control.Reconciliation{Order: order.ID, Invocation: "released", Status: "uncertain", Acceptance: "unknown", Evidence: "Late proof for released invocation"})
	rig.s.notifier.kitchenPass(ctx)
	view, err := rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != len(before.Events) || len(hook.Received()) != 0 {
		t.Fatalf("ignored released evidence alerted: posts=%d view=%+v", len(hook.Received()), view)
	}
	for range 2 {
		decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
	}
	grant = decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/admit"), control.AdmissionRequest{Order: order.ID, Invocation: "current", Readiness: control.Readiness{Prepared: true, Authenticated: true, Reconciled: true}}))
	if !grant.Allowed {
		t.Fatal(grant.Holds)
	}
	post("reconcile", control.Reconciliation{Order: order.ID, Invocation: "current", Status: "uncertain", Acceptance: "unknown", Evidence: "Current execution needs reconciliation"})
	post("reconcile", control.Reconciliation{Order: order.ID, Invocation: "obsolete", Status: "quiet", Acceptance: "not-started", Evidence: "Old invocation did not start"})
	post("reconcile", control.Reconciliation{Order: order.ID, Invocation: "current", Status: "uncertain", Acceptance: "unknown", Evidence: "Current session still needs reconciliation"})
	rig.s.notifier.kitchenPass(ctx)
	view, err = rig.c.KitchenAttention(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Events) != len(before.Events)+1 || len(hook.Received()) != 1 {
		t.Fatalf("ignored stale repair cleared current block: posts=%d view=%+v", len(hook.Received()), view)
	}
}
