package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

type retentionCleaner struct {
	before     func()
	inspection workspace.Inspection
	removed    bool
	failure    error
}

func (c *retentionCleaner) Cleanup(_ context.Context, _ state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	if c.before != nil {
		c.before()
	}
	if c.failure != nil {
		return c.failure
	}
	return authorize(c.inspection, func(allow bool) error {
		if c.inspection.Unpublished && !allow {
			return errors.New("missing unpublished permission")
		}
		c.removed = true
		return nil
	})
}

type cleanupNodeTransport struct {
	node      string
	transport http.RoundTripper
}

func (n cleanupNodeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	request := req.Clone(req.Context())
	request.Header.Set(testNodeHeader, n.node)
	return n.transport.RoundTrip(request)
}

func TestKitchenRetentionOwnerRoutesAndProtectedClientExchange(t *testing.T) {
	opts := fixture(t)
	fixturekit.WithListen(t, opts.Config.Root, "tailnet = \"osmia\"\n")
	withTailnet(t, &opts, "osmia-1")
	clock := &fleetClock{t: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	opts.Reconciliation.Now = clock.now
	opts.Fleet = fleet.Options{Now: clock.now}
	opts.ClientIdentity = func(r *http.Request) (fleet.Identity, error) {
		node := r.Header.Get(testNodeHeader)
		return fleet.Identity{ID: node, Name: node}, nil
	}
	s, c := start(t, opts)
	rig := &fleetRig{s: s, c: c, base: "http://" + s.TailnetAddr(), clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	connect := func() api.ClientConnectResponse {
		t.Helper()
		response, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
		if out.status != http.StatusOK {
			t.Fatalf("connect: %s", out.body)
		}
		for range 2 {
			decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(response.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
		}
		return response
	}
	connected := connect()
	order, err := s.KitchenStore().CreateOrder(ctx, "retention-route", connected.Kitchen.Kitchen, state.Request{Text: "Explore the apps", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "local", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	status, err := c.KitchenOrderRetention(ctx, order.ID)
	fixturekit.Must(t, err)
	if status.EligibleAt != nil {
		t.Fatal("no-PR order expired without dismissal")
	}
	change := retention.Change{Operation: "dismiss", Action: "dismiss"}
	status, err = c.RetainKitchenOrder(ctx, order.ID, change)
	fixturekit.Must(t, err)
	repeated, err := c.RetainKitchenOrder(ctx, order.ID, change)
	fixturekit.Must(t, err)
	if status.EligibleAt == nil || !status.EligibleAt.Equal(*repeated.EligibleAt) {
		t.Fatal("dismissal retry changed deadline")
	}
	clock.advance(retention.Week)
	connected = connect()
	tr := &http.Transport{Proxy: nil}
	t.Cleanup(tr.CloseIdleConnections)
	httpClient := &http.Client{Transport: cleanupNodeTransport{node: "kitchen", transport: tr}}
	cleaner := &retentionCleaner{inspection: workspace.Inspection{Unpublished: true, Fingerprint: "local-contents"}}
	run := func() (retention.Status, error) {
		return retention.RemoteCleanup(ctx, httpClient, rig.base+api.ClientRoute(connected.Lease, "kitchen/cleanup"), order.ID, cleaner)
	}
	status, err = run()
	fixturekit.Must(t, err)
	if cleaner.removed || status.State != "permission-required" || status.Inspection == "" {
		t.Fatalf("dirty dismissal bypassed owner: %+v", status)
	}
	_, err = c.RetainKitchenOrder(ctx, order.ID, retention.Change{Operation: "permission", Action: "allow-unpublished", Inspection: status.Inspection})
	fixturekit.Must(t, err)
	decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: false}))
	status, err = run()
	fixturekit.Must(t, err)
	if cleaner.removed || status.State != "deferred" || !strings.Contains(status.Reason, "reconciliation is incomplete") {
		t.Fatalf("unreconciled cleanup received a removal grant: %+v", status)
	}
	cleaner.failure = errors.New("clone inspection unavailable")
	status, err = run()
	fixturekit.Must(t, err)
	if cleaner.removed || status.State != "deferred" || !strings.Contains(status.Reason, cleaner.failure.Error()) {
		t.Fatalf("unreconciled inspection failure was hidden: %+v", status)
	}
	cleaner.failure = nil
	connected = connect()
	var input recovery.Result
	cleaner.before = func() {
		var err error
		input, err = c.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "wake-before-removal", Conversation: order.Conversation, Kind: "wake", Text: "One more change"})
		fixturekit.Must(t, err)
	}
	status, err = run()
	if err == nil || cleaner.removed || status.State != "waiting-final-turn" {
		t.Fatalf("wake did not cancel cleanup: %+v %v", status, err)
	}
	cleaner.before = nil
	at := clock.now()
	_, err = s.KitchenStore().Append(ctx, order.ID, state.Event{ID: "submitted", At: at, Receipt: &state.ClientReceipt{Event: input.Entry.Event.ID, Conversation: order.Conversation, Stage: state.Submitted, Invocation: "final", Evidence: "fake CLI observed input"}})
	fixturekit.Must(t, err)
	clock.advance(time.Hour)
	_, err = s.KitchenStore().Append(ctx, order.ID, state.Event{ID: "final-turn", At: clock.now(), Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: order.Conversation, Invocation: "final", Source: state.Provenance{Source: "fake-cli", ObservedAt: clock.now()}}})
	fixturekit.Must(t, err)
	status, err = c.KitchenOrderRetention(ctx, order.ID)
	fixturekit.Must(t, err)
	if status.EligibleAt == nil || !status.EligibleAt.Equal(clock.now().Add(retention.Week)) {
		t.Fatalf("full retention week not restarted: %+v", status)
	}
	clock.advance(retention.Week)
	connected = connect()
	cleaner.failure = errors.New("process ownership cannot be verified")
	status, err = run()
	fixturekit.Must(t, err)
	if status.State != "deferred" || cleaner.removed {
		t.Fatalf("uncertain process cleanup not visible: %+v", status)
	}
	cleaner.failure = nil
	_, err = c.RetainKitchenOrder(ctx, order.ID, retention.Change{Operation: "repair", Action: "repair"})
	fixturekit.Must(t, err)
	status, err = run()
	fixturekit.Must(t, err)
	if status.State != "removed" || !cleaner.removed {
		t.Fatalf("authorized local cleanup not confirmed: %+v", status)
	}
	_, err = c.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "after-removal", Conversation: order.Conversation, Kind: "message", Text: "Continue"})
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != api.Conflict {
		t.Fatalf("removed workspace accepted a resume: %v", err)
	}
	next, err := c.FollowUpKitchenOrder(ctx, order.ID, retention.FollowUp{Operation: "explicit-follow-up", Kitchen: order.Kitchen, Text: "Continue published work"})
	fixturekit.Must(t, err)
	if next.Request.Parent == nil || next.Request.Parent.Order != order.ID || next.Request.Parent.Reason != state.FollowUp {
		t.Fatal("explicit follow-up link absent")
	}
	view, err := s.KitchenStore().View(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Conversation) == 0 || len(view.Conversations) != 1 {
		t.Fatal("cleanup removed server conversation")
	}
	wrongClient := &http.Client{Transport: cleanupNodeTransport{node: "other", transport: tr}}
	if _, err := retention.RemoteCleanup(ctx, wrongClient, rig.base+api.ClientRoute(connected.Lease, "kitchen/cleanup"), order.ID, cleaner); err == nil {
		t.Fatal("another machine authorized cleanup")
	}
}
