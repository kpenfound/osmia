package service

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestKitchenOwnerReplyTraversesProductionDeliveryAndRecoveryRoutes(t *testing.T) {
	rig := newFleetRig(t, "")
	ctx := context.Background()
	connected, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
	if out.status != 200 {
		t.Fatalf("connect: %s", out.body)
	}
	order, err := rig.s.KitchenStore().CreateOrder(ctx, "recovery-order", connected.Kitchen.Kitchen, state.Request{Text: "Implement the feature", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	input := recovery.Input{Operation: "reply", Conversation: order.Conversation, Kind: "message", Text: "Keep filters inline"}
	accepted, err := rig.c.ReplyToKitchen(ctx, order.ID, input)
	fixturekit.Must(t, err)
	repeated, err := rig.c.ReplyToKitchen(ctx, order.ID, input)
	fixturekit.Must(t, err)
	if accepted.Entry.Event.ID != repeated.Entry.Event.ID || !accepted.Entry.AcceptedAt.Equal(repeated.Entry.AcceptedAt) {
		t.Fatal("lost response duplicated reply")
	}
	sync := func(req transport.SyncRequest) transport.SyncResponse {
		t.Helper()
		return decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), req))
	}
	first := sync(transport.SyncRequest{Reconciled: true})
	if len(first.Envelopes) != 0 {
		t.Fatal("dispatch preceded reconnect inventory")
	}
	delivered := sync(transport.SyncRequest{Reconciled: true})
	if len(delivered.Envelopes) != 2 || !slices.ContainsFunc(delivered.Envelopes, func(e transport.Envelope) bool { return e.Entry != nil && e.Entry.Event.ID == accepted.Entry.Event.ID }) || !slices.ContainsFunc(delivered.Envelopes, func(e transport.Envelope) bool { return e.Request != nil && e.Request.ID == order.ID }) {
		t.Fatalf("accepted input not pumped to transport: %+v", delivered)
	}
	journal, err := transport.OpenJournal(filepath.Join(t.TempDir(), "journal"))
	fixturekit.Must(t, err)
	defer journal.Close()
	receivedAt := time.Now().UTC()
	fixturekit.Must(t, journal.Receive(ctx, delivered.Envelopes, receivedAt))
	req, err := journal.Request(ctx, true)
	fixturekit.Must(t, err)
	sync(req)
	status, err := rig.c.KitchenDelivery(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(status.Deliveries) != 1 || status.Deliveries[0].Stage != "received-locally" || !status.Deliveries[0].ReceivedAt.Equal(receivedAt) {
		t.Fatal("local receipt was not distinct from submission")
	}
	admitted := decodeReply[control.Admission](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/admit"), control.AdmissionRequest{Order: order.ID, Invocation: "attempt", Readiness: control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}}))
	if !admitted.Allowed {
		t.Fatal(admitted.Holds)
	}
	uncertainAt := receivedAt.Add(time.Minute)
	sync(transport.SyncRequest{Reconciled: false, Inventory: req.Inventory, Uploads: []transport.Upload{{Order: order.ID, Event: state.Event{ID: "uncertain", At: uncertainAt, Receipt: &state.ClientReceipt{Event: accepted.Entry.Event.ID, Conversation: order.Conversation, Stage: state.SubmissionUncertain, Evidence: "CLI acknowledgement lost"}}}}})
	resent, err := rig.c.RecoverKitchen(ctx, order.ID, recovery.Choice{Operation: "owner-resend", Action: "resend", Target: accepted.Entry.Event.ID})
	fixturekit.Must(t, err)
	if resent.Entry.Event.ID == accepted.Entry.Event.ID {
		t.Fatal("resend overwrote original")
	}
	held := sync(transport.SyncRequest{Reconciled: false, Inventory: req.Inventory})
	if held.Reconciled || len(held.Envelopes) != 1 || held.Envelopes[0].Entry.Event.Control == nil {
		t.Fatalf("recovery choice blocked behind execution hold or resent work dispatched early: %+v", held)
	}
	proof := control.Reconciliation{Order: order.ID, Invocation: "attempt", Status: "quiet", Acceptance: "accepted", Evidence: "Inspected native session, processes, clone and PR side effects"}
	decodeReply[api.MutationResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/reconcile"), proof))
	if other := rig.post(t, "other", api.ClientRoute(connected.Lease, "kitchen/reconcile"), proof); other.status == http.StatusOK {
		t.Fatal("another machine reconciled this kitchen")
	}
	status, err = rig.c.KitchenDelivery(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(status.Deliveries) != 2 || status.Deliveries[0].Stage != "resend-authorized" || status.Deliveries[0].UncertainAt == nil || status.Deliveries[0].SubmittedAt != nil {
		t.Fatalf("owner choice invented proof: %+v", status)
	}
}

func TestKitchenLocalAvailabilitySyncDrainsJournalAndPreservesCleanupAuthority(t *testing.T) {
	rig := newFleetRig(t, "")
	ctx := context.Background()
	journal, err := transport.OpenJournal(filepath.Join(t.TempDir(), "journal"))
	fixturekit.Must(t, err)
	defer journal.Close()
	hello, err := journal.Hello(ctx, 1, nil)
	fixturekit.Must(t, err)
	connected, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &hello})
	if out.status != http.StatusOK {
		t.Fatalf("connect: %s", out.body)
	}
	order, err := rig.s.KitchenStore().CreateOrder(ctx, "availability-order", connected.Kitchen.Kitchen, state.Request{Text: "Inspect retained work", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	sync := func(reconciled bool) transport.SyncResponse {
		t.Helper()
		req, err := journal.Request(ctx, reconciled)
		fixturekit.Must(t, err)
		response := decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), req))
		fixturekit.Must(t, journal.Acknowledge(ctx, response.Uploaded))
		return response
	}
	sync(false)
	for _, status := range []string{"unavailable", "retained"} {
		event := state.Event{ID: state.EventID("local-state-" + status), At: time.Now().UTC(), Retention: &state.Retention{Kind: "local-state", LocalState: status, Reason: "Local directory inspection"}}
		fixturekit.Must(t, journal.Buffer(ctx, transport.Upload{Order: order.ID, Event: event}))
		sync(status == "retained")
		view, err := rig.c.KitchenDelivery(ctx, order.ID)
		fixturekit.Must(t, err)
		if view.LocalState != status {
			t.Fatalf("owner cannot see uploaded availability: %+v", view)
		}
		req, err := journal.Request(ctx, true)
		fixturekit.Must(t, err)
		if len(req.Uploads) != 0 {
			t.Fatal("availability evidence remains pending after acknowledgement")
		}
	}
	if !sync(true).Reconciled {
		t.Fatal("restored availability stranded reconnect")
	}
	eligible := time.Now().UTC()
	for _, retention := range []state.Retention{
		{Kind: "removed", LocalState: "unavailable"},
		{Kind: "local-state", LocalState: "removed"},
		{Kind: "local-state", LocalState: "retained", EligibleAt: &eligible},
		{Kind: "local-state", LocalState: "retained", FinalTurn: "invented"},
		{Kind: "local-state", LocalState: "retained", UnpublishedPermission: "invented"},
	} {
		upload := transport.Upload{Order: order.ID, Event: state.Event{ID: "unauthorized", At: eligible, Retention: &retention}}
		response := rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{upload}})
		if response.status == http.StatusOK {
			t.Fatalf("client availability bypassed cleanup authority: %+v", retention)
		}
	}
}
