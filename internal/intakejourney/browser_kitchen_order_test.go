package intakejourney

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/browsertest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
)

type kitchenOrderBrowser struct {
	s       *journey.Service
	c       *journey.Client
	p       *browsertest.Page
	order   state.Order
	kitchen transport.Connection
	session string
	clock   atomic.Int64
}

func newKitchenOrderBrowser(t *testing.T) *kitchenOrderBrowser {
	t.Helper()
	f := &kitchenOrderBrowser{p: browsertest.OpenBrowser(t)}
	chromedp.ListenTarget(f.p.Ctx, func(event any) {
		if e, ok := event.(*runtime.EventExceptionThrown); ok {
			t.Logf("browser exception: %+v", e.ExceptionDetails)
		}
	})
	s, c, project, _ := newDesignEnforcementFixture(t, true)
	f.clock.Store(time.Now().Unix())
	options := s.Options
	options.Reconciliation.Now = f.now
	options.Fleet.Now = f.now
	c.Close()
	fixturekit.Must(t, s.Close())
	f.s, f.c = journey.StartT(t, options)
	ctx := context.Background()
	var err error
	f.kitchen, f.session, err = f.s.KitchenTransport().Connect(ctx, "detail-kitchen", "Workshop", transport.Hello{
		ClientID: "disk", Capacity: 1, Capabilities: []transport.Capability{{Name: "skills synchronization", Repair: "Approved supplier unavailable; preparation pending"}},
	})
	fixturekit.Must(t, err)
	accepted, err := f.c.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "detail-order", Kitchen: f.kitchen.Kitchen, Projects: []config.ProjectID{project}, Text: "Keep the filters inline."})
	fixturekit.Must(t, err)
	f.order = accepted.Order
	_, err = f.s.KitchenTransport().Sync(ctx, "detail-kitchen", f.session, transport.SyncRequest{Reconciled: true})
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.s.KitchenControls().InitializeCapacity(ctx, f.kitchen.Kitchen, 1))
	return f
}

func (f *kitchenOrderBrowser) now() time.Time { return time.Unix(f.clock.Load(), 0).UTC() }

func (f *kitchenOrderBrowser) append(t *testing.T, event state.Event) {
	t.Helper()
	event.At = f.now()
	_, err := f.s.KitchenStore().Append(context.Background(), f.order.ID, event)
	fixturekit.Must(t, err)
}

func (f *kitchenOrderBrowser) open() {
	f.p.Run(chromedp.EmulateViewport(1280, 900), chromedp.Navigate("http://"+f.s.WebAddr()+"/#kitchen-order="+string(f.order.ID)))
	f.p.AwaitText("#kitchen-detail-status", "Workshop")
	f.p.Await("reply form", "!document.querySelector('#kitchen-reply-form').hidden")
}

func kitchenBrowserAction(p *browsertest.Page, label string) {
	p.T.Helper()
	p.Click("button[data-kitchen-action='" + label + "']")
	p.Await("action settled", "!document.querySelector('#kitchen-detail-pending').textContent.includes('Action pending')")
}

func TestBrowserKitchenConversationReplyReceiptsAndMutedUnread(t *testing.T) {
	t.Parallel()
	f := newKitchenOrderBrowser(t)
	p := f.p
	f.append(t, state.Event{ID: "question", Message: &state.Message{Conversation: f.order.Conversation, Author: state.Chef, Text: "Should the filters stay inline?"}})
	f.append(t, state.Event{ID: "question-end", Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: f.order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}}})

	cost := 1.25
	f.append(t, state.Event{ID: "approximate-cost", Observation: &state.ExecutionObservation{Kind: "cost", Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}, Cost: &state.Cost{USD: &cost, Coverage: state.Approximate, Helpers: "Helper cost unavailable", Source: state.Provenance{Source: "fake-accounting", ObservedAt: f.now()}}}})
	f.open()
	p.AwaitText("#kitchen-conversation-entries", "Should the filters stay inline?")
	p.AwaitText("#kitchen-response-access", "First unread response (2)")
	p.Click("button[data-kitchen-action='First unread response (2)']")
	p.Await("unread focus", "document.activeElement.id === 'kitchen-event-question'")
	p.Click("#kitchen-read-question")
	p.AwaitText("#kitchen-response-access", "First unread response (1)")
	attention, err := f.c.KitchenAttention(context.Background(), f.order.ID)
	fixturekit.Must(t, err)
	if attention.Unread != 1 || attention.Responses[1].Read {
		t.Fatalf("read acknowledged unseen turn end: %+v", attention)
	}
	p.Click("[data-disclosure='notifications'] > summary")
	kitchenBrowserAction(p, "Mute order")
	p.AwaitText("#kitchen-order-controls", "Order muted")
	f.append(t, state.Event{ID: "empty-error-end", Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: f.order.Conversation, Error: "Provider connection failed", Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}}})
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-response-access", "First unread response (2)")
	p.AwaitText("#kitchen-conversation-entries", "Provider connection failed")

	p.Eval("(() => { const original = window.fetch; let lost = false; window.fetch = async (...args) => { const response = await original(...args); if (!lost && String(args[0]).endsWith('/messages')) { lost = true; throw new Error('Simulated lost response'); } return response; }; })()", nil)
	p.TypeInto("#kitchen-reply", "Keep the filters inline, please.")

	p.Click("#kitchen-reply-send")
	p.AwaitText("#kitchen-detail-result", "Acceptance unconfirmed")
	p.Run(chromedp.Reload())
	p.AwaitText("#kitchen-detail-pending", "Recover the exact saved action")
	p.Click("#kitchen-action-recover")
	p.AwaitText("#kitchen-detail-result", "Reply accepted by the server")

	p.AwaitText("#kitchen-conversation-entries", "Accepted by server; awaiting local receipt")
	view, err := f.c.KitchenOrder(context.Background(), f.order.ID)
	fixturekit.Must(t, err)
	var reply state.EventID
	replyCount := 0
	for _, e := range view.Conversation {
		if e.Event.Message != nil && e.Event.Message.Author == state.Owner {
			reply = e.Event.ID
			replyCount++
		}
	}
	if reply == "" || replyCount != 1 {
		t.Fatal("browser reply was not accepted")
	}
	for i, stage := range []state.DeliveryStage{state.ReceivedLocally, state.SubmissionUncertain, state.Submitted} {
		f.append(t, state.Event{ID: state.EventID(fmt.Sprintf("receipt-%d", i)), Receipt: &state.ClientReceipt{Event: reply, Conversation: f.order.Conversation, Stage: stage, Evidence: "fake CLI receipt"}})
		p.Click("#kitchen-detail-refresh")
		want := map[state.DeliveryStage]string{state.ReceivedLocally: "Received locally; awaiting CLI submission", state.SubmissionUncertain: "Submission uncertain; reconciliation required", state.Submitted: "Submitted to the intended CLI conversation"}[stage]
		p.AwaitText("#kitchen-conversation-entries", want)
	}
	p.Run(chromedp.Reload())
	p.AwaitText("#kitchen-conversation-entries", "Submitted to the intended CLI conversation")
	p.Click("[data-disclosure='notifications'] > summary")

	p.AwaitText("#kitchen-order-controls", "Order muted")
	kitchenBrowserAction(p, "Enable kitchen webhook")
	p.AwaitText("#kitchen-order-controls", "Kitchen webhook subscription on")
	kitchenBrowserAction(p, "Enable PR event alerts")
	p.AwaitText("#kitchen-order-controls", "Kitchen PR event alerts on")
	subscription, err := f.c.KitchenSubscriptions(context.Background(), f.kitchen.Kitchen)
	fixturekit.Must(t, err)
	if !subscription.Webhook || !subscription.PREvents {
		t.Fatalf("subscription actions not persisted: %+v", subscription)
	}
	p.Click("[data-disclosure='spend'] > summary")
	p.AwaitText("#kitchen-order-controls", "fake-accounting")
	p.AwaitText("#kitchen-order-controls", "Helper cost unavailable")
	p.AwaitText("#kitchen-order-controls", "$1.25")
	attention, err = f.c.KitchenAttention(context.Background(), f.order.ID)
	fixturekit.Must(t, err)
	if !attention.Muted || attention.Unread != 2 {
		t.Fatalf("mute or delivery changed unread access: %+v", attention)
	}

	p.Eval("(() => { const original = window.fetch; window.restoreKitchenFetch = () => { window.fetch = original; }; window.fetch = (...args) => String(args[0]).includes('/kitchens/orders/') && args[1]?.method === 'GET' ? Promise.reject(new Error('Simulated read outage')) : original(...args); })()", nil)
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-detail-status", "Order refresh failed; showing the last received conversation")
	p.AwaitText("#kitchen-conversation-entries", "Should the filters stay inline?")
	p.Eval("window.restoreKitchenFetch()", nil)
	p.Click("#kitchen-detail-refresh")
	p.Await("order reread", "!document.querySelector('#kitchen-detail-status').textContent.includes('Order refresh failed')")
	for _, size := range []struct {
		name          string
		width, height int64
	}{{"desktop", 1280, 900}, {"phone", 390, 844}} {
		p.Run(chromedp.EmulateViewport(size.width, size.height))
		p.Await("no horizontal overflow", "document.documentElement.scrollWidth <= innerWidth && document.querySelector('#main').scrollWidth <= document.querySelector('#main').clientWidth")
		p.Audit("kitchen conversation "+size.name, size.name == "phone")
		p.Screenshot("kitchen-conversation-"+size.name, "document.getElementById('main').scrollTop = 0")
	}
	fixturekit.Must(t, f.s.Close())
	p.Await("server outage", "document.body.dataset.connection === 'lost'")
	p.AwaitText("#kitchen-detail-status", "Server contact lost; current kitchen activity unknown")
	p.AwaitText("#kitchen-conversation-entries", "Should the filters stay inline?")
}

func TestBrowserKitchenOfflineStopAndProviderRetryHolds(t *testing.T) {
	t.Parallel()
	f := newKitchenOrderBrowser(t)
	ctx := context.Background()
	f.append(t, state.Event{ID: "initial-limit", Observation: &state.ExecutionObservation{Kind: state.ProviderLimited, Invocation: "initial", Conversation: f.order.Conversation, Source: state.Provenance{Source: "fake-provider", ObservedAt: f.now()}}})
	for index := range 6 {
		status, err := f.c.KitchenOrderControls(ctx, f.order.ID)
		fixturekit.Must(t, err)
		if status.Retry.NextEligibleAt == nil {
			t.Fatalf("missing due time: %+v", status)
		}
		f.clock.Store(status.Retry.NextEligibleAt.Unix())
		invocation := fmt.Sprintf("retry-%d", index)
		grant, err := f.s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: f.order.ID, Invocation: invocation, Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
		fixturekit.Must(t, err)
		if !grant.Allowed {
			t.Fatalf("retry fixture held: %+v", grant)
		}
		fixturekit.Must(t, f.s.KitchenControls().Complete(ctx, control.Outcome{Order: f.order.ID, Invocation: invocation, Acceptance: "accepted", Evidence: "fake CLI accepted"}))
		f.append(t, state.Event{ID: state.EventID("limit-" + invocation), Observation: &state.ExecutionObservation{Kind: state.ProviderLimited, Invocation: invocation, Conversation: f.order.Conversation, Source: state.Provenance{Source: "fake-provider", ObservedAt: f.now()}}})
		f.append(t, state.Event{ID: state.EventID("end-" + invocation), Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Invocation: invocation, Conversation: f.order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}}})
	}
	f.open()
	p := f.p
	p.Click("[data-disclosure='retry'] > summary")
	p.AwaitText("#kitchen-order-controls", "6 of 6")
	p.AwaitText("#kitchen-order-controls", "exhausted")
	p.Click("[data-disclosure='holds'] > summary")
	kitchenBrowserAction(p, "Interrupt order")
	p.AwaitText("#kitchen-order-controls", "Owner interruption is set")
	kitchenBrowserAction(p, "Restart bounded schedule")
	p.AwaitText("#kitchen-order-controls", "0 of 6")
	status, err := f.c.KitchenOrderControls(ctx, f.order.ID)
	fixturekit.Must(t, err)
	if !status.Interrupted || status.Retry.Attempts != 0 || status.Retry.NextEligibleAt == nil {
		t.Fatalf("schedule reset cleared independent hold: %+v", status)
	}
	kitchenBrowserAction(p, "Wait")
	p.AwaitText("#kitchen-order-controls", "wait")
	kitchenBrowserAction(p, "Clear owner interruption")
	kitchenBrowserAction(p, "Cancel automatic retry")
	grant, err := f.s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: f.order.ID, Invocation: "offline-active", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if grant.Allowed {
		t.Fatal("cancelled provider retry admitted a turn")
	}

	accepted, err := f.c.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "active-order", Kitchen: f.kitchen.Kitchen, Projects: []config.ProjectID{f.order.Request.Projects[0].Project}, Text: "Continue the other app."})
	fixturekit.Must(t, err)
	f.order = accepted.Order
	grant, err = f.s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: f.order.ID, Invocation: "offline-active", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if !grant.Allowed {
		t.Fatalf("active order held: %+v", grant)
	}
	fixturekit.Must(t, f.s.KitchenControls().Complete(ctx, control.Outcome{Order: f.order.ID, Invocation: "offline-active", Acceptance: "accepted", Evidence: "fake CLI accepted"}))
	f.append(t, state.Event{ID: "active-start", Observation: &state.ExecutionObservation{Kind: state.TurnStarted, Invocation: "offline-active", Conversation: f.order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}}})
	f.clock.Add(90)
	f.open()
	p.Click("[data-disclosure='holds'] > summary")
	kitchenBrowserAction(p, "Hard pause kitchen")
	p.AwaitText("#kitchen-detail-status", "Disconnected; current activity unknown")
	p.AwaitText("#kitchen-order-controls", "requested")
	status, err = f.c.KitchenOrderControls(ctx, f.order.ID)
	fixturekit.Must(t, err)
	if len(status.Stops) != 1 || status.Stops[0].Stage != "requested" {
		t.Fatalf("offline pause claimed cessation: %+v", status)
	}
	f.append(t, state.Event{ID: "stop-confirmation", Control: &state.Control{Kind: "hard-pause", Command: status.Stops[0].ID, Invocation: "offline-active", Stage: "confirmed", Reason: "Verified owned process stopped; helpers not observed"}})
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-order-controls", "confirmed")
	p.AwaitText("#kitchen-order-controls", "helpers not observed")

	p.Run(chromedp.SetValue("#kitchen-capacity", "2", chromedp.ByQuery))
	p.Click("#kitchen-capacity-form button")
	p.AwaitText("#kitchen-detail-result", "Decision recorded")
	settings, err := f.c.KitchenControlStatus(ctx, f.kitchen.Kitchen)
	fixturekit.Must(t, err)
	if settings.Settings.ActiveSlots != 2 || settings.ActiveOrders != 1 {
		t.Fatalf("capacity action lost active reservation: %+v", settings)
	}
	p.TypeInto("#kitchen-cap", "5")
	p.Click("#kitchen-cap-form button")
	p.AwaitText("#kitchen-order-controls", "Order cap: $5")
	status, err = f.c.KitchenOrderControls(ctx, f.order.ID)
	fixturekit.Must(t, err)
	if status.CapUSD == nil || *status.CapUSD != 5 {
		t.Fatalf("cap not persisted: %+v", status)
	}
	kitchenBrowserAction(p, "Turn order cap off")
	p.AwaitText("#kitchen-order-controls", "Order cap off")
	p.Screenshot("kitchen-pending-stop")

}

type kitchenBrowserCleaner struct {
	inspection workspace.Inspection
	removed    bool
}

func (c *kitchenBrowserCleaner) Cleanup(_ context.Context, _ state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	return authorize(c.inspection, func(allow bool) error {
		if c.inspection.Unpublished && !allow {
			return errors.New("unpublished permission missing")
		}
		c.removed = true
		return nil
	})
}

func TestBrowserKitchenCleanupPermissionDeferralAndLinkedLoss(t *testing.T) {
	t.Parallel()
	f := newKitchenOrderBrowser(t)
	ctx := context.Background()
	f.open()
	p := f.p
	p.Click("[data-disclosure='retention'] > summary")
	kitchenBrowserAction(p, "Dismiss order")
	p.Await("dismissal confirmation", "document.querySelector('#confirm-dialog').open")
	p.Click("#confirm-accept")
	p.AwaitText("#kitchen-order-retention", "retaining")
	f.clock.Add(int64(retention.Week / time.Second))
	cleaner := &kitchenBrowserCleaner{inspection: workspace.Inspection{Fingerprint: "dirty-contents", Unpublished: true}}
	status, err := f.s.CleanupKitchenOrder(ctx, f.order.ID, cleaner)
	fixturekit.Must(t, err)
	if status.State != "permission-required" || cleaner.removed {
		t.Fatalf("dirty cleanup bypassed owner: %+v", status)
	}
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-order-retention", "Unpublished work was found")
	kitchenBrowserAction(p, "Allow removal of inspected unpublished work")
	p.Await("discard confirmation", "document.querySelector('#confirm-dialog').open")
	p.Click("#confirm-cancel")
	status, err = f.c.KitchenOrderRetention(ctx, f.order.ID)
	fixturekit.Must(t, err)
	if status.State != "permission-required" || cleaner.removed {
		t.Fatal("cancel granted discard permission")
	}
	kitchenBrowserAction(p, "Allow removal of inspected unpublished work")
	p.Click("#confirm-accept")
	p.AwaitText("#kitchen-detail-result", "Decision recorded")
	cleaner.inspection.Reason = "Process ownership cannot be verified"
	status, err = f.s.CleanupKitchenOrder(ctx, f.order.ID, cleaner)
	fixturekit.Must(t, err)
	if status.State != "deferred" || cleaner.removed {
		t.Fatalf("uncertain cleanup removed work: %+v", status)
	}
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-order-retention", "Process ownership cannot be verified")
	kitchenBrowserAction(p, "Request cleanup repair")
	p.AwaitText("#kitchen-detail-result", "Decision recorded")
	f.append(t, state.Event{ID: "lost-disk", Retention: &state.Retention{Kind: "local-state", LocalState: "unavailable", Reason: "Local disk lost"}})
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-order-retention", "This is not a successful resume")
	p.Await("reply unavailable after loss", "document.querySelector('#kitchen-reply-form').hidden")
	p.TypeInto("#kitchen-follow-text", "Reconstruct published work where possible.")
	p.Await("follow-up draft warns before unload", "!window.dispatchEvent(new Event('beforeunload', { cancelable: true }))")
	p.Click("#kitchen-follow-form button")
	p.Click("#confirm-cancel")
	p.Await("cancelled follow-up retains warning", "!window.dispatchEvent(new Event('beforeunload', { cancelable: true })) && document.querySelector('#kitchen-follow-text').value === 'Reconstruct published work where possible.'")
	p.Click("#kitchen-follow-form button")
	p.Click("#confirm-accept")
	p.AwaitText("#kitchen-detail-status", "Linked lost-machine")
	p.AwaitText("#kitchen-detail-status", "Reconstruct published work")
	p.Await("accepted follow-up releases warning", "window.dispatchEvent(new Event('beforeunload', { cancelable: true }))")
	orders, err := f.s.KitchenStore().Orders(ctx, f.kitchen.Kitchen)
	fixturekit.Must(t, err)
	if len(orders) != 2 {
		t.Fatalf("expected one explicit linked order, got %d", len(orders))
	}
	for _, order := range orders {
		if order.ID != f.order.ID && (order.Request.Parent == nil || order.Request.Parent.Order != f.order.ID || order.Request.Parent.Reason != state.LostMachine || !strings.Contains(order.Request.Text, "published work")) {
			t.Fatalf("follow-up lost provenance: %+v", order)
		}
	}
}

func TestBrowserKitchenPRCorrectionForwardingAndReplacementProvenance(t *testing.T) {
	t.Parallel()
	f := newKitchenOrderBrowser(t)
	ctx := context.Background()
	f.open()
	p := f.p
	p.Click("[data-disclosure='pulls'] > summary")
	repo := strings.TrimSuffix(strings.TrimPrefix(f.order.Request.Projects[0].Repository, "https://github.com/"), ".git")
	p.TypeInto("#kitchen-pr-repository", repo)
	p.TypeInto("#kitchen-pr-number", "17")
	p.TypeInto("#kitchen-pr-reason", "Owner identified the implementation PR")
	p.Click("#kitchen-pr-form button")
	p.AwaitText("#kitchen-order-pulls", "Owner confirmed")
	p.AwaitText("#kitchen-order-pulls", "Remote PR identity and head have not been observed")
	p.Run(chromedp.SetValue("#kitchen-pr-replaces", repo+"#17", chromedp.ByQuery), chromedp.SetValue("#kitchen-pr-number", "18", chromedp.ByQuery))
	p.Click("#kitchen-pr-form button")
	p.AwaitText("#kitchen-order-pulls", "Detached")
	pulls, err := f.c.KitchenPulls(ctx, f.order.ID)
	fixturekit.Must(t, err)
	if len(pulls.Pulls) != 2 || !pulls.Pulls[0].Detached || pulls.Pulls[1].Number != 18 {
		t.Fatalf("association correction failed: %+v", pulls)
	}
	fact := pulls.Pulls[1]
	fact.Branch, fact.Head, fact.State, fact.ObservedAt = "filters", "observed-head", "open", f.now()
	f.append(t, state.Event{ID: "head-observed", Observation: &state.ExecutionObservation{Kind: "kitchen-pr-observed", PullRequest: &fact, Source: state.Provenance{Source: "fake-github", ObservedAt: f.now()}}})
	f.append(t, state.Event{ID: "reader-news", Observation: &state.ExecutionObservation{Kind: "kitchen-pr-news", Text: "Review comment by reader (read): keep the keyboard shortcut", PullRequest: &fact, Source: state.Provenance{Source: "fake-github", Revision: fact.Head, ObservedAt: f.now()}}})
	f.append(t, state.Event{ID: "preview-output", Observation: &state.ExecutionObservation{Kind: "process-output", Text: "Preview http://127.0.0.1:8765/filters", Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}}})
	f.append(t, state.Event{ID: "native-offer", Observation: &state.ExecutionObservation{Kind: "native-resume-unavailable", Invocation: "proven-no-start", Conversation: f.order.Conversation, Text: "Native resume unavailable before work began", Source: state.Provenance{Source: "fake-cli", ObservedAt: f.now()}}})
	p.Click("#kitchen-detail-refresh")
	p.AwaitText("#kitchen-order-pulls", "observed-head")
	p.AwaitText("#kitchen-order-pulls", "reader (read)")
	kitchenBrowserAction(p, "Forward this news to chef")
	p.AwaitText("#kitchen-detail-result", "Decision recorded")
	view, err := f.c.KitchenOrder(ctx, f.order.ID)
	fixturekit.Must(t, err)
	found := false
	for _, e := range view.Activity {
		if e.Event.Wake != nil && strings.Contains(e.Event.Wake.Reason, "keyboard shortcut") {
			found = true
		}
	}
	if !found {
		t.Fatal("explicit reader forwarding did not create durable news")
	}
	p.Click("#kitchen-activity-tab")
	p.Await("Activity route", "location.hash.endsWith('&tab=activity') && document.querySelector('#kitchen-conversation').hidden")
	p.AwaitText("#kitchen-order-activity", "process-output")
	p.Click("#kitchen-order-activity [data-disclosure] > summary")
	p.Await("actual preview link", "document.querySelector('#kitchen-order-activity a[href=\"http://127.0.0.1:8765/filters\"]')")
	p.AwaitText("#kitchen-order-activity", "Reachability from your machine is unknown")
	p.Run(chromedp.Reload())
	p.Await("Activity restored", "!document.querySelector('#kitchen-order-activity').hidden")
	p.Click("[data-disclosure='delivery'] > summary")
	p.AwaitText("#kitchen-order-delivery", "Transcript-based replacement offered")
	kitchenBrowserAction(p, "Choose transcript-based replacement")
	p.Click("#confirm-accept")
	p.AwaitText("#kitchen-order-delivery", "Replacement conversation")
	view, err = f.c.KitchenOrder(ctx, f.order.ID)
	fixturekit.Must(t, err)
	if len(view.Conversations) != 2 || view.Conversations[1].Replaces != f.order.Conversation || view.Conversations[1].Evidence != "native-offer" {
		t.Fatalf("replacement lost provenance: %+v", view.Conversations)
	}
}

func TestBrowserKitchenAssociationDraftSurvivesCancelledReloadAndNavigation(t *testing.T) {
	t.Parallel()
	f := newKitchenOrderBrowser(t)
	f.open()
	p := f.p
	p.Click("[data-disclosure='pulls'] > summary")
	repo := strings.TrimSuffix(strings.TrimPrefix(f.order.Request.Projects[0].Repository, "https://github.com/"), ".git")
	p.TypeInto("#kitchen-pr-repository", repo)
	p.TypeInto("#kitchen-pr-number", "17")
	p.TypeInto("#kitchen-pr-reason", "Owner identified the implementation PR")
	var protected bool
	p.Eval("!window.dispatchEvent(new Event('beforeunload', { cancelable: true }))", &protected)
	if !protected {
		t.Fatal("unsent PR association can be discarded without an unload warning")
	}
	dialogs := make(chan string, 1)
	chromedp.ListenTarget(p.Ctx, func(event any) {
		if e, ok := event.(*cdppage.EventJavascriptDialogOpening); ok {
			dialogs <- string(e.Type)
		}
	})
	p.Run(cdppage.Reload())
	select {
	case kind := <-dialogs:
		if kind != "beforeunload" {
			t.Fatalf("expected an unsaved-edit warning, got %q", kind)
		}
	case <-time.After(browsertest.BrowserTimeout):
		t.Fatal("reload did not warn about the unsent association")
	}
	p.Run(cdppage.HandleJavaScriptDialog(false))
	p.Await("cancelled reload retains association", "document.querySelector('#kitchen-pr-reason').value === 'Owner identified the implementation PR'")
	p.Run(chromedp.Navigate("http://" + f.s.WebAddr() + "/#kitchens"))
	p.Await("kitchens navigation", "location.hash === '#kitchens'")
	p.Run(chromedp.Navigate("http://" + f.s.WebAddr() + "/#kitchen-order=" + string(f.order.ID)))
	p.Await("association draft restored", "document.querySelector('#kitchen-pr-reason')?.value === 'Owner identified the implementation PR'")
	p.Click("[data-disclosure='holds'] > summary")
	p.TypeInto("#kitchen-cap", "25")
	p.Click("#kitchen-pr-form button")
	p.AwaitText("#kitchen-order-pulls", "Owner confirmed")
	p.Await("unsubmitted cap retains warning", "!window.dispatchEvent(new Event('beforeunload', { cancelable: true }))")
	p.Click("#kitchen-cap-form button")
	p.AwaitText("#kitchen-order-controls", "Order cap: $25")
	p.Await("accepted forms release warning", "window.dispatchEvent(new Event('beforeunload', { cancelable: true }))")
	p.Run(chromedp.Reload())
	p.AwaitText("#kitchen-order-pulls", "Owner confirmed")
	p.Await("submitted draft cleared", "document.querySelector('#kitchen-pr-reason')?.value === ''")
}
