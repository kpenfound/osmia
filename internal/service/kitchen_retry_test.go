package service

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestKitchenProviderRetryOwnerRoutesAndDurableWakeTransport(t *testing.T) {
	rig := newFleetRig(t, "")
	ctx := context.Background()
	connection, response := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
	if response.status != http.StatusOK {
		t.Fatalf("connect: %s", response.body)
	}
	order, err := rig.s.KitchenStore().CreateOrder(ctx, "provider-rest", connection.Kitchen.Kitchen, state.Request{Text: "Continue this feature", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	var received []string
	sync := func(req transport.SyncRequest) transport.SyncResponse {
		t.Helper()
		req.Inventory.Receipts = append(req.Inventory.Receipts, received...)
		return decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connection.Lease, "kitchen/sync"), req))
	}
	at := rig.s.now().Add(-10 * time.Minute)
	event := state.Event{ID: "provider-limit", At: at, Observation: &state.ExecutionObservation{Invocation: "limited", Conversation: order.Conversation, Kind: state.ProviderLimited, Source: state.Provenance{Source: "fake-provider", ObservedAt: at}}}
	sync(transport.SyncRequest{Reconciled: true, Uploads: []transport.Upload{{Order: order.ID, Event: event}}})
	status, err := rig.c.KitchenRetry(ctx, order.ID)
	fixturekit.Must(t, err)
	if status.Attempts != 0 || status.NextEligibleAt == nil || !status.NextEligibleAt.Equal(at.Add(5*time.Minute)) {
		t.Fatalf("owner retry evidence: %+v", status)
	}
	change := retry.Change{Operation: "wait", Action: "wait"}
	status, err = rig.c.ChangeKitchenRetry(ctx, order.ID, change)
	fixturekit.Must(t, err)
	if status.OwnerHold != "wait" {
		t.Fatal("wait not visible")
	}
	for range 2 {
		out := sync(transport.SyncRequest{Reconciled: true})
		for _, envelope := range out.Envelopes {
			if envelope.Request == nil || envelope.Request.ID != order.ID {
				t.Fatal("wait emitted work other than the pinned initial order")
			}
			received = append(received, envelope.ID)
		}
	}
	_, err = rig.c.ChangeKitchenRetry(ctx, order.ID, retry.Change{Operation: "cancel", Action: "cancel"})
	fixturekit.Must(t, err)
	_, err = rig.c.ChangeKitchenRetry(ctx, order.ID, retry.Change{Operation: "restart", Action: "restart-schedule"})
	fixturekit.Must(t, err)
	_, err = rig.c.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "pause", Pause: "soft"})
	fixturekit.Must(t, err)
	once := retry.Change{Operation: "once", Action: "retry-now"}
	_, err = rig.c.ChangeKitchenRetry(ctx, order.ID, once)
	fixturekit.Must(t, err)
	first := sync(transport.SyncRequest{Reconciled: true})
	second := sync(transport.SyncRequest{Reconciled: true})
	if len(first.Envelopes) != 1 || len(second.Envelopes) != 1 || first.Envelopes[0].ID != second.Envelopes[0].ID {
		t.Fatal("due schedule failed to retain one stable wake")
	}
	wake := first.Envelopes[0]
	req := control.AdmissionRequest{Order: order.ID, Invocation: "retry", RetrySchedule: wake.Entry.Event.Wake.RetrySchedule, Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}
	grant := decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connection.Lease, "kitchen/admit"), req))
	if grant.Allowed {
		t.Fatal("retry-now bypassed current pause")
	}
	_, err = rig.c.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "unpause", Pause: "none"})
	fixturekit.Must(t, err)
	grant = decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connection.Lease, "kitchen/admit"), req))
	if !grant.Allowed {
		t.Fatalf("current admission did not permit due retry: %+v", grant)
	}
	_, err = rig.c.ChangeKitchenRetry(ctx, order.ID, once)
	fixturekit.Must(t, err)
	req.Invocation = "duplicate"
	grant = decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connection.Lease, "kitchen/admit"), req))
	if grant.Allowed {
		t.Fatal("repeated owner operation admitted another retry")
	}
	if _, err := rig.c.ChangeKitchenRetry(ctx, order.ID, retry.Change{Operation: "invalid", Action: "switch-provider"}); err == nil {
		t.Fatal("invalid owner action accepted")
	}
}

func TestKitchenProviderScheduleCounterAndOwnerHoldSurviveServiceRestart(t *testing.T) {
	ctx := context.Background()
	opts := fixture(t)
	clock := &fleetClock{t: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	opts.Reconciliation.Now = clock.now
	s, owner := start(t, opts)
	_, err := s.KitchenStore().Register(ctx, "ki_provider", "provider retries")
	fixturekit.Must(t, err)
	order, err := s.KitchenStore().CreateOrder(ctx, "durable-retry", "ki_provider", state.Request{Text: "Retain the work", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	observe := func(invocation string) {
		t.Helper()
		for _, kind := range []state.ObservationKind{state.ProviderLimited, state.TurnEnded} {
			_, err := s.KitchenStore().Append(ctx, order.ID, state.Event{ID: state.EventID(invocation + ":" + string(kind)), At: clock.now(), Observation: &state.ExecutionObservation{
				Invocation: invocation, Conversation: order.Conversation, Kind: kind, Source: state.Provenance{Source: "fake-provider", ObservedAt: clock.now()},
			}})
			fixturekit.Must(t, err)
		}
	}
	observe("initial")
	_, err = owner.KitchenRetry(ctx, order.ID)
	fixturekit.Must(t, err)
	clock.advance(5 * time.Minute)
	allowed, err := s.KitchenControls().Admit(ctx, control.AdmissionRequest{Order: order.ID, Invocation: "automatic", Readiness: control.Readiness{Prepared: true, Authenticated: true, Reconciled: true}}, control.Conditions{Online: true, Reconciled: true})
	fixturekit.Must(t, err)
	if !allowed.Allowed {
		t.Fatal(allowed.Holds)
	}
	fixturekit.Must(t, s.KitchenControls().Complete(ctx, control.Outcome{Order: order.ID, Invocation: "automatic", Acceptance: "accepted", Evidence: "Fake CLI accepted retry"}))
	observe("automatic")
	before, err := owner.ChangeKitchenRetry(ctx, order.ID, retry.Change{Operation: "cancel", Action: "cancel"})
	fixturekit.Must(t, err)
	if before.Attempts != 1 || before.OwnerHold != "cancel" || before.NextEligibleAt == nil || !before.NextEligibleAt.Equal(clock.now().Add(10*time.Minute)) {
		t.Fatalf("retry state before restart: %+v", before)
	}
	fixturekit.Must(t, s.Close())
	s, owner = start(t, opts)
	after, err := owner.KitchenRetry(ctx, order.ID)
	fixturekit.Must(t, err)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("service restart changed retry state: before=%+v after=%+v", before, after)
	}
	clock.advance(24 * time.Hour)
	fixturekit.Must(t, s.KitchenControls().PumpRetries(ctx, order.Kitchen))
	entries, err := s.KitchenStore().Entries(ctx, order.ID, 0)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if entry.Event.Wake != nil {
			t.Fatal("restart resurrected cancelled automatic retries")
		}
	}
}
