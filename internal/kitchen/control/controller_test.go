package control_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

type rig struct {
	c       *control.Controller
	store   *state.Store
	dir     string
	kitchen state.KitchenID
	now     time.Time
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *rig {
	t.Helper()
	r := &rig{dir: t.TempDir(), kitchen: "ki_controls", now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	root, err := config.ResolveRoot(filepath.Join(r.dir, "root"), "")
	must(t, err)
	store, err := state.Open(context.Background(), root)
	must(t, err)
	r.store = store
	t.Cleanup(func() { store.Close() })
	_, err = store.Register(context.Background(), r.kitchen, "controls")
	must(t, err)
	r.c, err = control.Open(r.dir, store, func() time.Time { return r.now })
	must(t, err)
	return r
}

func (r *rig) order(t *testing.T, id string) state.Order {
	t.Helper()
	o, err := r.store.CreateOrder(context.Background(), state.OperationID(id), r.kitchen, state.Request{Text: "Implement the requested feature", Projects: []state.ProjectSelection{{Project: "p_test", Repository: "local-project", SettingsRevision: 1}}})
	must(t, err)
	return o
}

var ready = control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}
var online = control.Conditions{Online: true, Reconciled: true}

func admit(t *testing.T, c *control.Controller, o state.Order, invocation string) control.Admission {
	t.Helper()
	a, err := c.Admit(context.Background(), control.AdmissionRequest{Order: o.ID, Invocation: invocation, Readiness: ready}, online)
	must(t, err)
	return a
}

func complete(t *testing.T, r *rig, o state.Order, invocation, acceptance string) {
	t.Helper()
	must(t, r.c.Complete(context.Background(), control.Outcome{Order: o.ID, Invocation: invocation, Acceptance: acceptance, Evidence: "External CLI acknowledgement evidence"}))
}

func TestKitchenCapacityQuietWakesAndConcurrentAdmission(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	first, second, third := r.order(t, "first"), r.order(t, "second"), r.order(t, "third")
	s, err := r.c.Kitchen(ctx, r.kitchen)
	must(t, err)
	if s.Settings.ActiveSlots != 1 || s.ActiveOrders != 0 || s.Orders[0].CapUSD != nil {
		t.Fatalf("defaults: %+v", s)
	}
	if !admit(t, r.c, first, "one").Allowed || admit(t, r.c, second, "two").Allowed {
		t.Fatal("default capacity did not hold second order")
	}
	complete(t, r, first, "one", "accepted")
	_, err = r.store.Append(ctx, first.ID, state.Event{ID: "wake-during-turn", At: r.now, Wake: &state.Wake{Conversation: first.Conversation, Reason: "Owner supplied news"}})
	must(t, err)
	if admit(t, r.c, first, "duplicate-lead").Allowed {
		t.Fatal("wake launched a duplicate lead")
	}
	slots := 2
	_, err = r.c.Configure(ctx, r.kitchen, control.SettingsChange{Operation: "increase", ActiveSlots: &slots})
	must(t, err)
	if !admit(t, r.c, second, "two").Allowed {
		t.Fatal("increased capacity did not admit second")
	}
	complete(t, r, second, "two", "accepted")
	slots = 1
	_, err = r.c.Configure(ctx, r.kitchen, control.SettingsChange{Operation: "decrease", ActiveSlots: &slots})
	must(t, err)
	s, err = r.c.Kitchen(ctx, r.kitchen)
	must(t, err)
	if s.ActiveOrders != 2 || len(s.Orders[0].Stops) != 0 || admit(t, r.c, third, "three").Allowed {
		t.Fatalf("lowering capacity evicted work or admitted new work: %+v", s)
	}
	for i, o := range []state.Order{first, second} {
		inv := []string{"one", "two"}[i]
		_, err = r.store.Append(ctx, o.ID, state.Event{ID: state.EventID("end-" + inv), At: r.now, Observation: &state.ExecutionObservation{Invocation: inv, Kind: state.TurnEnded, Conversation: o.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now}}})
		must(t, err)
	}
	reopened, err := control.Open(r.dir, r.store, func() time.Time { return r.now })
	must(t, err)
	var wg sync.WaitGroup
	answers := make(chan bool, 2)
	for i, o := range []state.Order{first, third} {
		wg.Add(1)
		go func(o state.Order, inv string) {
			defer wg.Done()
			a, e := reopened.Admit(ctx, control.AdmissionRequest{Order: o.ID, Invocation: inv, Readiness: ready}, online)
			if e != nil {
				t.Error(e)
			}
			answers <- a.Allowed
		}(o, []string{"wake", "three"}[i])
	}
	wg.Wait()
	close(answers)
	allowed := 0
	for answer := range answers {
		if answer {
			allowed++
		}
	}
	if allowed != 1 {
		t.Fatalf("concurrent grants = %d, want one", allowed)
	}
	entries, err := r.store.Entries(ctx, first.ID, 0)
	must(t, err)
	if entries[0].Event.Wake == nil {
		t.Fatal("queued wake was lost")
	}
}

func TestKitchenEveryAdmissionHoldAndUncertainOutcome(t *testing.T) {
	cases := []struct {
		name       string
		readiness  control.Readiness
		conditions control.Conditions
		change     func(*testing.T, *rig, state.Order)
	}{
		{name: "offline", readiness: ready, conditions: control.Conditions{Reconciled: true}},
		{name: "server recovery", readiness: ready, conditions: control.Conditions{Online: true}},
		{name: "auth", readiness: control.Readiness{Prepared: true, Reconciled: true}, conditions: online},
		{name: "preparation", readiness: control.Readiness{Authenticated: true, Reconciled: true}, conditions: online},
		{name: "local recovery", readiness: control.Readiness{Authenticated: true, Prepared: true}, conditions: online},
		{name: "shared pause", readiness: ready, conditions: control.Conditions{Online: true, Reconciled: true, Pause: "soft"}},
		{name: "daily budget", readiness: ready, conditions: control.Conditions{Online: true, Reconciled: true, BudgetExhausted: true}},
		{name: "owner retry", readiness: ready, conditions: online, change: func(t *testing.T, r *rig, o state.Order) {
			must(t, r.c.SetRetryEligibility(context.Background(), o.ID, "Owner chose wait", nil))
		}},
		{name: "provider due", readiness: ready, conditions: online, change: func(t *testing.T, r *rig, o state.Order) {
			future := r.now.Add(time.Hour)
			must(t, r.c.SetRetryEligibility(context.Background(), o.ID, "", &future))
		}},
		{name: "delivery", readiness: ready, conditions: online, change: func(t *testing.T, r *rig, o state.Order) {
			_, err := r.store.Append(context.Background(), o.ID, state.Event{ID: "reply", At: r.now, Message: &state.Message{Author: state.Owner, Conversation: o.Conversation, Text: "Continue"}})
			must(t, err)
			_, err = r.store.Append(context.Background(), o.ID, state.Event{ID: "uncertain-reply", At: r.now, Receipt: &state.ClientReceipt{Event: "reply", Conversation: o.Conversation, Stage: state.SubmissionUncertain, Evidence: "Acknowledgement lost"}})
			must(t, err)
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			r := setup(t)
			o := r.order(t, "order")
			if test.change != nil {
				test.change(t, r, o)
			}
			a, err := r.c.Admit(context.Background(), control.AdmissionRequest{Order: o.ID, Invocation: "attempt", Readiness: test.readiness}, test.conditions)
			must(t, err)
			if a.Allowed || len(a.Holds) == 0 {
				t.Fatalf("hold bypassed: %+v", a)
			}
		})
	}
	r := setup(t)
	o := r.order(t, "uncertain")
	if !admit(t, r.c, o, "attempt").Allowed {
		t.Fatal("not admitted")
	}
	complete(t, r, o, "attempt", "unknown")
	if admit(t, r.c, o, "retry").Allowed {
		t.Fatal("uncertainty permitted retry")
	}
	must(t, r.c.Reconcile(context.Background(), control.Reconciliation{Order: o.ID, Invocation: "attempt", Status: "quiet", Acceptance: "not-started", Evidence: "Recovery proves no CLI acceptance and no side effects"}))
	if admit(t, r.c, o, "attempt").Allowed {
		t.Fatal("same invocation replayed")
	}
	if !admit(t, r.c, o, "retry").Allowed {
		t.Fatal("proven no-start did not release slot")
	}
}

func TestKitchenSoftAndHardPausePendingStopsAndCaps(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	o := r.order(t, "order")
	if !admit(t, r.c, o, "one").Allowed {
		t.Fatal("start not admitted")
	}
	complete(t, r, o, "one", "accepted")
	_, err := r.c.Configure(ctx, r.kitchen, control.SettingsChange{Operation: "soft", Pause: "soft"})
	must(t, err)
	status, err := r.c.Order(ctx, o.ID)
	must(t, err)
	if len(status.Stops) != 0 || status.Reservation.Status != "active" {
		t.Fatal("soft pause stopped active work")
	}
	_, err = r.c.Configure(ctx, r.kitchen, control.SettingsChange{Operation: "hard", Pause: "hard"})
	must(t, err)
	status, err = r.c.Order(ctx, o.ID)
	must(t, err)
	if len(status.Stops) != 1 || status.Stops[0].Stage != "requested" {
		t.Fatalf("hard pause: %+v", status)
	}
	stop := status.Stops[0]
	_, err = r.store.Append(ctx, o.ID, state.Event{ID: "local-receipt", At: r.now, Control: &state.Control{Kind: stop.Kind, Command: stop.ID, Invocation: "one", Stage: "received-locally", Reason: "Local persistence only"}})
	must(t, err)
	status, err = r.c.Order(ctx, o.ID)
	must(t, err)
	if status.Stops[0].Stage == "confirmed" {
		t.Fatal("receipt falsely confirmed stop")
	}
	_, err = r.store.Append(ctx, o.ID, state.Event{ID: "stop-confirmed", At: r.now, Control: &state.Control{Kind: stop.Kind, Command: stop.ID, Invocation: "one", Stage: "confirmed", Reason: "Verified owned processes absent"}})
	must(t, err)
	_, err = r.c.Configure(ctx, r.kitchen, control.SettingsChange{Operation: "unpause", Pause: "none"})
	must(t, err)
	if admit(t, r.c, o, "two").Allowed {
		t.Fatal("stop confirmation bypassed recovery")
	}
	must(t, r.c.Reconcile(ctx, control.Reconciliation{Order: o.ID, Invocation: "one", Status: "quiet", Acceptance: "accepted", Evidence: "Processes absent; session, receipts and side effects reconciled"}))
	if !admit(t, r.c, o, "two").Allowed {
		t.Fatal("resume refused after reconciliation")
	}
	complete(t, r, o, "two", "accepted")
	cap := 0.5
	_, err = r.c.Change(ctx, o.ID, control.OrderChange{Operation: "cap", Action: "cap", CapUSD: &cap})
	must(t, err)
	cost := 0.6
	e := state.Event{ID: "cost", At: r.now, Observation: &state.ExecutionObservation{Invocation: "two", Kind: "cost", Cost: &state.Cost{USD: &cost, Coverage: state.Approximate, Helpers: "Partial external helper coverage", Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now}}, Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now}}}
	_, err = r.store.Append(ctx, o.ID, e)
	must(t, err)
	_, err = r.store.Append(ctx, o.ID, e)
	must(t, err)
	status, err = r.c.Order(ctx, o.ID)
	must(t, err)
	if status.Spend.USD != "0.6" || status.Spend.ApproximateUSD != "0.6" || len(status.Stops) != 2 || status.Stops[1].Kind != "order-cap" || !strings.Contains(status.CapNotice, "not an exact dollar ceiling") {
		t.Fatalf("cap coverage: %+v", status)
	}
	_, err = r.c.Change(ctx, o.ID, control.OrderChange{Operation: "interrupt", Action: "interrupt"})
	must(t, err)
	_, err = r.c.Change(ctx, o.ID, control.OrderChange{Operation: "interrupt", Action: "cap"})
	if !errors.Is(err, state.ErrConflict) {
		t.Fatalf("conflicting operation: %v", err)
	}
	reopened, err := control.Open(r.dir, r.store, func() time.Time { return r.now })
	must(t, err)
	status, err = reopened.Order(ctx, o.ID)
	must(t, err)
	if !status.Interrupted || status.Stops[1].Stage != "requested" {
		t.Fatal("restart lost pending hold")
	}
}

func TestKitchenLocalReceiptDoesNotClearSubmissionUncertainty(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	o := r.order(t, "delivery-recovery")
	_, err := r.store.Append(ctx, o.ID, state.Event{ID: "message", At: r.now, Message: &state.Message{Author: state.Owner, Conversation: o.Conversation, Text: "Continue"}})
	must(t, err)
	appendReceipt := func(id state.EventID, stage state.DeliveryStage) {
		t.Helper()
		_, err := r.store.Append(ctx, o.ID, state.Event{ID: id, At: r.now, Receipt: &state.ClientReceipt{Event: "message", Conversation: o.Conversation, Stage: stage, Evidence: "External delivery evidence"}})
		must(t, err)
	}
	appendReceipt("uncertain", state.SubmissionUncertain)
	appendReceipt("reconnected-receipt", state.ReceivedLocally)
	if admit(t, r.c, o, "resume").Allowed {
		t.Fatal("reconnect receipt cleared unresolved submission")
	}
	appendReceipt("proven-submission", state.Submitted)
	appendReceipt("repeated-receipt", state.ReceivedLocally)
	if !admit(t, r.c, o, "resume").Allowed {
		t.Fatal("proven submission did not clear uncertainty")
	}
}

func TestKitchenFirstControlReadIncludesBufferedCosts(t *testing.T) {
	for _, view := range []string{"order", "kitchen"} {
		t.Run(view, func(t *testing.T) {
			r := setup(t)
			ctx := context.Background()
			o := r.order(t, "buffered-cost")
			amount := 0.25
			_, err := r.store.Append(ctx, o.ID, state.Event{ID: "buffered-cost", At: r.now, Observation: &state.ExecutionObservation{Kind: "cost", Cost: &state.Cost{USD: &amount, Coverage: state.Approximate, Helpers: "Partial helper accounting", Source: state.Provenance{Source: "fake-accounting", ObservedAt: r.now}}, Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now}}})
			must(t, err)
			var status control.OrderStatus
			if view == "order" {
				status, err = r.c.Order(ctx, o.ID)
			} else {
				var kitchen control.KitchenStatus
				kitchen, err = r.c.Kitchen(ctx, o.Kitchen)
				if len(kitchen.Orders) > 0 {
					status = kitchen.Orders[0]
				}
			}
			must(t, err)
			if status.Spend.USD != "0.25" || status.Spend.ApproximateUSD != "0.25" || len(status.Costs) != 1 {
				t.Fatalf("first read omitted buffered cost: %+v", status)
			}
		})
	}
}
