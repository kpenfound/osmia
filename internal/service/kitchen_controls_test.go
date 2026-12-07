package service

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	fleetclient "github.com/kpenfound/osmia/internal/fleet/client"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestKitchenOwnerControlsAndAuthenticatedAdmission(t *testing.T) {
	rig := newFleetRig(t, "")
	ctx := context.Background()
	response, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
	if out.status != http.StatusOK {
		t.Fatalf("connect: %s", out.body)
	}
	kitchen := response.Kitchen.Kitchen
	order, err := rig.s.KitchenStore().CreateOrder(ctx, "controls-order", kitchen, state.Request{Text: "Implement the feature", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	req := control.AdmissionRequest{Order: order.ID, Invocation: "first", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}
	admission := func(req control.AdmissionRequest) control.Admission {
		t.Helper()
		return decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(response.Lease, "kitchen/admit"), req))
	}
	if admission(req).Allowed {
		t.Fatal("unreconciled connection admitted execution")
	}
	for range 2 {
		decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(response.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
	}
	if !admission(req).Allowed {
		t.Fatal("current prerequisites did not admit work")
	}
	decodeReply[api.MutationResponse](t, rig.post(t, "kitchen", api.ClientRoute(response.Lease, "kitchen/outcome"), control.Outcome{Order: order.ID, Invocation: "first", Acceptance: "accepted", Evidence: "CLI acknowledged input"}))
	if admission(req).Allowed {
		t.Fatal("retry duplicated admitted invocation")
	}
	slots := 3
	settings, err := rig.c.ConfigureKitchen(ctx, kitchen, control.SettingsChange{Operation: "capacity", ActiveSlots: &slots, Pause: "soft"})
	fixturekit.Must(t, err)
	if settings.Settings.ActiveSlots != 3 || settings.ActiveOrders != 1 || len(settings.Orders[0].Stops) != 0 {
		t.Fatalf("soft controls: %+v", settings)
	}
	var connections transport.ConnectionsResponse
	fixturekit.Must(t, rig.c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/connections", nil, &connections))
	if connections.Kitchens[0].Capacity != 3 {
		t.Fatal("owner capacity missing from connection read model")
	}
	rig.clock.advance(time.Hour)
	settings, err = rig.c.ConfigureKitchen(ctx, kitchen, control.SettingsChange{Operation: "hard", Pause: "hard"})
	fixturekit.Must(t, err)
	status, err := rig.c.KitchenOrderControls(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(status.Stops) != 1 || status.Stops[0].Stage != "requested" {
		t.Fatalf("offline stop falsely confirmed: %+v", status)
	}
	pending, err := rig.s.KitchenTransport().Connections(ctx)
	fixturekit.Must(t, err)
	if !pending[0].Stale || len(pending[0].Deliveries) != 2 || !slices.ContainsFunc(pending[0].Deliveries, func(d transport.Delivery) bool {
		return d.Envelope.Entry != nil && d.Envelope.Entry.Event.ID == status.Stops[0].ID && d.ReceivedAt == nil
	}) {
		t.Fatalf("offline pending control not retained: %+v", pending)
	}
	if stale := rig.post(t, "kitchen", api.ClientRoute(response.Lease, "kitchen/admit"), req); stale.status == 200 {
		t.Fatal("stale session admitted work")
	}
	if wrong := rig.post(t, "other", api.ClientRoute(response.Lease, "kitchen/outcome"), control.Outcome{Order: order.ID, Invocation: "first", Acceptance: "not-started", Evidence: "wrong machine"}); wrong.status == 200 {
		t.Fatal("another machine changed reservation")
	}
	cap := 1.25
	status, err = rig.c.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "cap", Action: "cap", CapUSD: &cap})
	fixturekit.Must(t, err)
	if status.CapUSD == nil || *status.CapUSD != cap || !strings.Contains(status.CapNotice, "helper") {
		t.Fatalf("cap limits missing: %+v", status)
	}
	status, err = rig.c.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "interrupt", Action: "interrupt"})
	fixturekit.Must(t, err)
	if !status.Interrupted {
		t.Fatal("interrupt hold missing")
	}
	status, err = rig.c.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "resume", Action: "resume"})
	fixturekit.Must(t, err)
	if status.Interrupted || status.Stops[0].Stage == "confirmed" {
		t.Fatal("owner resume manufactured stop proof")
	}
}

func TestKitchenDailySpendSharesBudgetAndLocalBoundary(t *testing.T) {
	ctx := context.Background()
	s, _, repo, clock := dailyBudgetService(t, 0, nil)
	store, err := state.Open(ctx, s.cfg.Root)
	fixturekit.Must(t, err)
	s.kitchenStore = store
	t.Cleanup(func() { store.Close() })
	_, err = store.Register(ctx, "ki_budget", "budget")
	fixturekit.Must(t, err)
	order, err := store.CreateOrder(ctx, "budget-order", "ki_budget", state.Request{Text: "Implement the feature", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	dir, err := s.cfg.Root.Kitchens()
	fixturekit.Must(t, err)
	s.kitchenControls, err = control.Open(dir, store, clock.Now)
	fixturekit.Must(t, err)
	allowed, err := s.kitchenControls.Admit(ctx, control.AdmissionRequest{Order: order.ID, Invocation: "turn", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if !allowed.Allowed {
		t.Fatal("initial start held")
	}
	fixturekit.Must(t, s.kitchenControls.Complete(ctx, control.Outcome{Order: order.ID, Invocation: "turn", Acceptance: "accepted", Evidence: "CLI acknowledged input"}))
	appendDayCost(t, repo, fixturekit.Stream, "factory", clock.Now(), 0.4, true)
	amount := 0.6
	add := func(id state.EventID, at time.Time, cost state.Cost) {
		t.Helper()
		cost.Source = state.Provenance{Source: "fake-external-accounting", ObservedAt: at}
		event := state.Event{ID: id, At: clock.Now(), Observation: &state.ExecutionObservation{Kind: "cost", Cost: &cost, Source: state.Provenance{Source: "fake-cli", ObservedAt: clock.Now()}}}
		_, err := store.Append(ctx, order.ID, event)
		fixturekit.Must(t, err)
		_, err = store.Append(ctx, order.ID, event)
		fixturekit.Must(t, err)
	}
	add("approximate", clock.Now(), state.Cost{USD: &amount, Coverage: state.Approximate, Helpers: "Lead plus attributed helpers; auxiliary calls partial"})
	add("unknown", clock.Now(), state.Cost{Coverage: state.Unavailable, Helpers: "Helper spend unavailable"})
	add("yesterday", s.localDay().start.Add(-time.Second), state.Cost{USD: &amount, Coverage: state.Known, Helpers: "Lead only"})
	daily := dailyBudget{s: s, repository: repo}
	fixturekit.Must(t, daily.Pass(ctx))
	pause, ok := fixturekit.FactoryPause(s.store)
	if !ok || pause.Mode != "soft" || !strings.Contains(pause.Reason, "approximate") {
		t.Fatalf("combined spend did not hold new work: %+v", pause)
	}
	status, err := s.kitchenControls.Order(ctx, order.ID)
	fixturekit.Must(t, err)
	if status.Reservation.Status != "active" || len(status.Stops) != 0 {
		t.Fatal("daily exhaustion stopped active turn")
	}
	shared := s.dailyBudgetStatus()
	if shared.SpendUSD != "1" || shared.UnknownCosts != 1 || shared.Kitchen == nil || shared.Kitchen.ApproximateUSD != "0.6" {
		t.Fatalf("shared daily status: %+v", shared)
	}
	budget, err := s.kitchenBudget(ctx)
	fixturekit.Must(t, err)
	if budget.SpendUSD != "1" || budget.Kitchen.KnownUSD != "0" || budget.Kitchen.Unknown != 1 || len(budget.Costs) != 2 || budget.Timezone != budgetZone.String() || !budget.EndsAt.Equal(s.localDay().end) {
		t.Fatalf("boundary/source accounting: %+v", budget)
	}
}

func TestKitchenClientSuppliesCurrentAdmissionGateway(t *testing.T) {
	rig := newFleetRig(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	network := &kitchenNetwork{}
	network.route(rig.base, false)
	gateways := make(chan control.Gateway, 1)
	finished := make(chan error, 1)
	go func() {
		finished <- fleetclient.Run(ctx, fleetclient.Options{Mode: "kitchen", Server: "http://kitchen-controls.invalid", Dir: t.TempDir(), RetryEvery: 10 * time.Millisecond, HTTP: &http.Client{Transport: network},
			KitchenReconcile: func(context.Context, *transport.Journal) error { return nil },
			KitchenConnected: func(g control.Gateway) {
				select {
				case gateways <- g:
				default:
				}
			},
		})
	}()
	defer func() { cancel(); fixturekit.Must(t, <-finished) }()
	var gateway control.Gateway
	select {
	case gateway = <-gateways:
	case <-time.After(10 * time.Second):
		t.Fatal("client did not supply admission gateway")
	}
	var kitchen state.KitchenID
	waitKitchen(t, func() bool {
		connections, err := rig.s.KitchenTransport().Connections(ctx)
		if err != nil || len(connections) != 1 || !connections[0].Reconciled {
			return false
		}
		kitchen = connections[0].Kitchen
		return true
	})
	order, err := rig.s.KitchenStore().CreateOrder(ctx, "gateway-order", kitchen, state.Request{Text: "Implement the feature", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	req := control.AdmissionRequest{Order: order.ID, Invocation: "gateway-start", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}
	grant, err := gateway.Admit(ctx, req)
	fixturekit.Must(t, err)
	if !grant.Allowed {
		t.Fatalf("client gateway did not reach admission: %+v", grant)
	}
	fixturekit.Must(t, gateway.Complete(ctx, control.Outcome{Order: order.ID, Invocation: req.Invocation, Acceptance: "accepted", Evidence: "Fake external CLI acknowledged input"}))
	status, err := rig.c.KitchenOrderControls(ctx, order.ID)
	fixturekit.Must(t, err)
	if status.Reservation == nil || status.Reservation.Acceptance != "accepted" {
		t.Fatalf("gateway outcome lost: %+v", status)
	}
	network.route("", true)
	req.Invocation = "offline-retry"
	grant, err = gateway.Admit(ctx, req)
	if err == nil || grant.Allowed {
		t.Fatal("offline gateway granted new work")
	}
}
