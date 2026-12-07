package intakejourney

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/browsertest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
)

func TestBrowserKitchenDirectRetryAndOptionalSetupUseRealIntake(t *testing.T) {
	t.Parallel()
	p := browsertest.OpenBrowser(t)
	s, c, home, _ := newDesignEnforcementFixture(t, true)
	ctx := context.Background()
	other := addDesignProject(t, c, "client")
	kitchen, _, err := s.KitchenTransport().Connect(ctx, "browser-kitchen", "Workshop", transport.Hello{
		ClientID: "disk", Capacity: 1,
		Capabilities: []transport.Capability{{Name: "codex login", Repair: "Run codex login inside the designated kitchen shell"}},
	})
	fixturekit.Must(t, err)
	kitchenID := kitchen.Kitchen
	p.Run(chromedp.EmulateViewport(1280, 900), chromedp.Navigate("http://"+s.WebAddr()+"/#kitchens"))
	p.AwaitText("#kitchen-list", "Workshop")
	p.AwaitText("#kitchen-list", "codex login")
	p.Await("registered projects", "document.querySelector('#order-projects option[value="+string(other)+"]')")
	p.Run(chromedp.SetValue("#order-kitchen", string(kitchenID), chromedp.ByQuery))
	p.Eval(fmt.Sprintf(`(() => { const s = document.getElementById('order-projects'); for (const o of s.options) o.selected = [%q, %q].includes(o.value); s.dispatchEvent(new Event('change', {bubbles:true})); })()`, home, other), nil)
	p.Click("#order-setup")
	p.Await("editable setup", `document.querySelector('#order-text').value.includes('Explore the selected applications') && !document.querySelector('#order-text').disabled`)
	p.Click("#order-skip-setup")
	p.Await("setup skipped", `document.querySelector('#order-text').value === ''`)
	p.Click("#order-setup")
	p.TypeInto("#order-text", "Record the database seed command.")
	p.Click("#order-submit")
	p.AwaitText("#kitchen-order-result", "Order accepted")
	orders, err := s.KitchenStore().Orders(ctx, kitchenID)
	fixturekit.Must(t, err)
	if len(orders) != 1 || !strings.Contains(orders[0].Request.Text, "database seed command") || len(orders[0].Request.Projects) != 2 {
		t.Fatalf("ordinary editable setup: %+v", orders)
	}
	setup := orders[0]
	status, err := c.KitchenOrderControls(ctx, setup.ID)
	fixturekit.Must(t, err)
	if status.CapUSD != nil {
		t.Fatal("setup has an enabled order cap")
	}
	fixturekit.Must(t, s.KitchenControls().InitializeCapacity(ctx, kitchenID, 1))
	admitted, err := s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: setup.ID, Invocation: "setup-turn", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if !admitted.Allowed {
		t.Fatalf("ordinary setup admission: %+v", admitted)
	}
	cost := 0.75
	_, err = s.KitchenStore().Append(ctx, setup.ID, state.Event{ID: "setup-cost", At: time.Now(), Observation: &state.ExecutionObservation{Kind: "cost", Source: state.Provenance{Source: "fake-cli", ObservedAt: time.Now()}, Cost: &state.Cost{USD: &cost, Coverage: state.Approximate, Helpers: "unavailable", Source: state.Provenance{Source: "fake-cli", ObservedAt: time.Now()}}}})
	fixturekit.Must(t, err)
	daily, err := c.KitchenDailyBudget(ctx)
	fixturekit.Must(t, err)
	if daily.Kitchen.ApproximateUSD != "0.75" {
		t.Fatalf("setup cost missing from ordinary budget: %+v", daily)
	}
	var lost atomic.Bool
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(finish)
	s.Boundary = func(name string) error {
		if name == "kitchen-order-accepted" && lost.CompareAndSwap(false, true) {
			<-release
			return errors.New("Lost hand-in response")
		}
		return nil
	}
	p.Click("#order-next")
	p.TypeInto("#order-text", "Implement filters across both apps. https://github.com/owner/app/issues/7")
	p.Click("#order-submit")
	p.AwaitText("#kitchen-order-result", "Acceptance is not confirmed")
	p.Await("pending submission locked", `document.querySelector('#kitchen-order-fields').disabled && document.querySelector('#order-submit').disabled`)
	finish()
	p.AwaitText("#kitchen-order-result", "Acceptance unconfirmed")
	p.Run(chromedp.Reload())
	p.AwaitText("#kitchen-order-result", "Acceptance unconfirmed")
	p.Click("#order-submit")
	p.AwaitText("#kitchen-order-result", "Order accepted")
	orders, err = s.KitchenStore().Orders(ctx, kitchenID)
	fixturekit.Must(t, err)
	if len(orders) != 2 {
		t.Fatalf("retry created duplicate orders or setup gated real work: %+v", orders)
	}
	var work state.Order
	for _, order := range orders {
		if order.ID != setup.ID {
			work = order
		}
	}
	if len(work.Request.Projects) != 2 || !strings.Contains(work.Request.Text, "/issues/7") {
		t.Fatalf("multi-project request: %+v", work.Request)
	}
	p.AwaitText("#kitchen-list", "Waiting for capacity")
	for _, size := range []struct {
		name          string
		width, height int64
	}{{"desktop", 1280, 900}, {"phone", 390, 844}} {
		p.Run(chromedp.EmulateViewport(size.width, size.height))
		p.Await("no horizontal page overflow", `document.documentElement.scrollWidth <= innerWidth && document.querySelector('#main').scrollWidth <= document.querySelector('#main').clientWidth`)
		p.Screenshot("kitchens-entry-"+size.name, "document.getElementById('main').scrollTop = 0")
	}
}

func TestBrowserKitchenNewRepositoryRecoversOneCreation(t *testing.T) {
	p := browsertest.OpenBrowser(t)
	f := newNewProjectStartFixture(t, true)
	intakefixture.WithWeb(t, f.opts.Config.Root, "127.0.0.1:0")
	f.restart(t)
	ctx := context.Background()
	kitchen, _, err := f.s.KitchenTransport().Connect(ctx, "new-repo-kitchen", "Repository kitchen", transport.Hello{ClientID: "disk", Capacity: 1})
	fixturekit.Must(t, err)
	f.crash.Store("kitchen-order-accepted")
	p.Run(chromedp.Navigate("http://" + f.s.WebAddr() + "/#kitchens"))
	p.AwaitText("#kitchen-list", "Repository kitchen")
	p.Run(chromedp.SetValue("#order-kitchen", string(kitchen.Kitchen), chromedp.ByQuery))
	p.Click("#order-new")
	for selector, text := range map[string]string{"#order-name": "Gadget", "#order-repo": "invalid.git", "#order-charter": gadgetCharter, "#order-text": "Build a gadget."} {
		p.TypeInto(selector, text)
	}
	p.Click("#order-submit")
	p.AwaitText("#kitchen-order-result", "Correct the request")
	p.Await("repository validation identifies and focuses the field", `(() => {
        const field = document.querySelector('#order-repo');
        const error = document.getElementById(field.getAttribute('aria-describedby'));
        return !document.querySelector('#kitchen-order-fields').disabled &&
            field === document.activeElement && field.getAttribute('aria-invalid') === 'true' &&
            error?.closest('.field') === field.closest('.field') && error.textContent.includes('repository name');
    })()`)
	p.Screenshot("kitchens-repository-validation-desktop")
	p.Run(chromedp.EmulateViewport(390, 844))
	p.Screenshot("kitchens-repository-validation-phone")
	p.Run(chromedp.SetValue("#order-repo", "gadget", chromedp.ByQuery))
	p.Click("#order-submit")
	p.AwaitText("#kitchen-order-result", "Acceptance unconfirmed")
	f.crash.Store("")
	f.crashed.Store(false)
	p.Run(chromedp.Reload())
	p.AwaitText("#kitchen-order-result", "Acceptance unconfirmed")
	p.Click("#order-submit")
	p.AwaitText("#kitchen-order-result", "Order accepted")
	var out api.KitchenOrdersResponse
	fixturekit.Must(t, f.c.Do(ctx, "GET", api.Prefix+"/kitchens/"+string(kitchen.Kitchen)+"/orders", nil, &out))
	if len(out.Orders) != 1 || f.github.CreateCalls() != 1 {
		t.Fatalf("new repository retry: %+v, creations %d", out, f.github.CreateCalls())
	}
	for _, call := range f.github.Calls() {
		if call.Method == "POST" && call.Path == "/user/repos" && call.Body["private"] != true {
			t.Fatalf("repository did not default to private: %+v", call.Body)
		}
	}
	order := out.Orders[0].Order
	if !strings.Contains(order.Request.Text, "runnable code and checks") || len(order.Request.Projects) != 1 || order.Request.Projects[0].Repository != "owner/gadget" {
		t.Fatalf("new repository semantics: %+v", order)
	}
}

func TestBrowserKitchenObservationsStaySeparateFromDisconnectedHolds(t *testing.T) {
	t.Parallel()
	p := browsertest.OpenBrowser(t)
	s, c, home, _ := newDesignEnforcementFixture(t, true)
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	options := s.Options
	options.Fleet.Now = func() time.Time { return time.Unix(clock.Load(), 0) }
	c.Close()
	fixturekit.Must(t, s.Close())
	s, c = journey.StartT(t, options)
	ctx := context.Background()
	kitchen, session, err := s.KitchenTransport().Connect(ctx, "observed-kitchen", "Observed kitchen", transport.Hello{
		ClientID: "disk", Capacity: 1,
		Capabilities: []transport.Capability{{Name: "codex", Version: "1.0", Available: true}, {Name: "skills synchronization", Repair: "Approved supplier unavailable; preparation pending"}},
	})
	fixturekit.Must(t, err)
	var orders []state.Order
	for i, text := range []string{"Add the search field.", "Keep the app running.", "Review the API.", "Continue in the replacement conversation."} {
		out, err := c.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: state.OperationID(fmt.Sprintf("observation-%d", i)), Kitchen: kitchen.Kitchen, Projects: []config.ProjectID{home}, Text: text})
		fixturekit.Must(t, err)
		orders = append(orders, out.Order)
	}
	at := time.Unix(clock.Load(), 0)
	for i, kind := range []state.ObservationKind{state.TurnStarted, state.TurnEnded} {
		_, err = s.KitchenStore().Append(ctx, orders[i].ID, state.Event{ID: state.EventID(fmt.Sprintf("turn-%d", i)), At: at, Observation: &state.ExecutionObservation{Kind: kind, Text: "Preview: http://127.0.0.1:8765/search", Conversation: orders[i].Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: at}}})
		fixturekit.Must(t, err)
	}
	_, err = s.KitchenStore().Append(ctx, orders[3].ID, state.Event{ID: "original-ended", At: at.Add(-30 * time.Second), Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: orders[3].Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: at.Add(-30 * time.Second)}}})
	fixturekit.Must(t, err)
	replacement, err := s.KitchenStore().ReplaceConversation(ctx, "replacement", orders[3].ID, orders[3].Conversation, "Native resume unavailable before work begins", "original-ended")
	fixturekit.Must(t, err)
	_, err = s.KitchenStore().Append(ctx, orders[3].ID, state.Event{ID: "replacement-started", At: at.Add(-10 * time.Second), Observation: &state.ExecutionObservation{Kind: state.TurnStarted, Invocation: "replacement-turn", Conversation: replacement.ID, Source: state.Provenance{Source: "fake-cli", ObservedAt: at.Add(-10 * time.Second)}}})
	fixturekit.Must(t, err)
	inventory := transport.Inventory{Executions: []transport.Execution{
		{Order: orders[0].ID, Conversation: orders[0].Conversation, Status: "active", ObservedAt: at},
		{Order: orders[1].ID, Conversation: orders[1].Conversation, Status: "active", ObservedAt: at.Add(-time.Second)},
		{Order: orders[3].ID, Conversation: orders[3].Conversation, Status: "quiet", ObservedAt: at},
		{Order: orders[3].ID, Conversation: replacement.ID, Invocation: "replacement-turn", Status: "active", ObservedAt: at.Add(-5 * time.Second)},
	}}
	for range 2 {
		_, err = s.KitchenTransport().Sync(ctx, "observed-kitchen", session, transport.SyncRequest{Inventory: inventory, Reconciled: true})
		fixturekit.Must(t, err)
	}
	admitted, err := s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: orders[0].ID, Invocation: "observed-turn", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if !admitted.Allowed {
		t.Fatalf("active fixture: %+v", admitted)
	}
	_, err = c.ConfigureKitchen(ctx, kitchen.Kitchen, control.SettingsChange{Operation: "pause", Pause: "hard"})
	fixturekit.Must(t, err)
	p.Run(chromedp.EmulateViewport(1280, 900), chromedp.Navigate("http://"+s.WebAddr()+"/"))
	p.Click("a[href='#kitchens']")
	p.AwaitText("#kitchen-list", "Observed: running")
	p.AwaitText("#kitchen-list", "Observed: queued")
	replacementRow := "[data-order='" + string(orders[3].ID) + "'] [data-field='execution']"
	p.AwaitText(replacementRow, "Observed: running")
	p.AwaitText("#kitchen-list", "Observed: quiet")
	var replacementObservation string
	p.Run(chromedp.Text(replacementRow, &replacementObservation, chromedp.ByQuery))
	p.AwaitText("#kitchen-list", "Stop requested")
	p.AwaitText("#kitchen-list", "Approved supplier unavailable")
	p.Click("[data-order='" + string(orders[1].ID) + "'] details summary")
	p.AwaitText("#kitchen-list", "Reachability from your machine is unknown")
	p.Await("only actual preview URL", `document.querySelector('.kitchen-orders a[href="http://127.0.0.1:8765/search"]')`)
	p.Click("#kitchen-preparation summary")
	p.Run(chromedp.SetValue("#kitchen-home", "/srv/owner's kitchen", chromedp.ByQuery))
	p.Eval("document.querySelector('#kitchen-home').dispatchEvent(new Event('input'))", nil)
	p.AwaitText("#kitchen-commands", "osmia client kitchen prepare --home")
	p.AwaitText("#kitchen-commands", "--mode kitchen --capacity 1")
	clock.Add(90)
	p.Click("#kitchens-refresh")
	p.AwaitText("#kitchen-list", "Disconnected; current activity unknown")
	p.AwaitText("#kitchen-list", "Last observed: running")
	p.AwaitText("#kitchen-list", "Last observed: quiet")
	p.AwaitText(replacementRow, "Last observed: running")
	var disconnectedObservation string
	p.Run(chromedp.Text(replacementRow, &disconnectedObservation, chromedp.ByQuery))
	if disconnectedObservation != "Last observed: "+strings.TrimPrefix(replacementObservation, "Observed: ") {
		t.Fatalf("disconnect changed replacement evidence: %q -> %q", replacementObservation, disconnectedObservation)
	}
	p.Await("preview disclosure survives contact refresh", fmt.Sprintf(`document.querySelector('[data-disclosure="previews:%s"]').open`, orders[1].ID))
	p.AwaitText("#kitchen-list", "Stop requested")
	p.Screenshot("kitchens-disconnected")
}

func TestKitchenPinnedCreationValidationRetainsRecoveryIdentity(t *testing.T) {
	f := newNewProjectStartFixture(t, true)
	registerIntakeKitchen(t, f.s)
	ctx := context.Background()
	req := api.KitchenOrderRequest{Operation: "pinned-repair", Kitchen: "ki_intake", Text: "Build a gadget.", NewProject: &api.NewProject{Name: "Gadget", Repo: "gadget", Charter: gadgetCharter}}
	f.crash.Store("kitchen-submission-pinned")
	if _, err := f.c.SubmitKitchenOrder(ctx, req); err == nil {
		t.Fatal("expected interrupted pinned submission")
	}
	path := filepath.Join(f.opts.Config.Root, "config.toml")
	original, err := os.ReadFile(path)
	fixturekit.Must(t, err)
	disabled := strings.Replace(string(original), fmt.Sprintf("clone_dir = %q", f.cloneDir), "clone_dir = \"\"", 1)
	fixturekit.Must(t, os.WriteFile(path, []byte(disabled), 0600))
	f.restart(t)
	if _, err := f.c.SubmitKitchenOrder(ctx, req); !intakefixture.Failed(err, api.Conflict) {
		t.Fatalf("pinned creation must remain recoverable instead of authorizing an edited request: %v", err)
	}
	if f.github.CreateCalls() != 0 {
		t.Fatal("creation started while disabled")
	}
	fixturekit.Must(t, os.WriteFile(path, original, 0600))
	f.restart(t)
	out, err := f.c.SubmitKitchenOrder(ctx, req)
	fixturekit.Must(t, err)
	again, err := f.c.SubmitKitchenOrder(ctx, req)
	fixturekit.Must(t, err)
	if out.Order.ID != again.Order.ID || f.github.CreateCalls() != 1 {
		t.Fatalf("repair duplicated the pinned creation: %+v %+v", out, again)
	}
}
