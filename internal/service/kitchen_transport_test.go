package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/fleet"
	fleetclient "github.com/kpenfound/osmia/internal/fleet/client"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

type kitchenNetwork struct {
	mu      sync.Mutex
	target  string
	offline bool
}

func (n *kitchenNetwork) route(target string, offline bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.target, n.offline = target, offline
}

func (n *kitchenNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	n.mu.Lock()
	target, offline := n.target, n.offline
	n.mu.Unlock()
	if offline {
		return nil, errors.New("fixture network unavailable")
	}
	base, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host = base.Scheme, base.Host
	clone.Host = base.Host
	clone.Header.Set(testNodeHeader, "kitchen-node")
	return http.DefaultTransport.RoundTrip(clone)
}

func waitKitchen(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if check() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("kitchen condition did not become true")
		case <-ticker.C:
		}
	}
}

func TestKitchenClientProductionConnectionSurvivesOfflineAndRestarts(t *testing.T) {
	ctx := context.Background()
	opts := fixture(t)
	fixturekit.WithListen(t, opts.Config.Root, "tailnet = \"osmia\"\n")
	withTailnet(t, &opts, "osmia-1")
	clock := &fleetClock{t: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	opts.Fleet.Now = clock.now
	opts.ClientIdentity = func(r *http.Request) (fleet.Identity, error) {
		id := r.Header.Get(testNodeHeader)
		return fleet.Identity{ID: id, Name: id}, nil
	}
	s, owner := start(t, opts)
	network := &kitchenNetwork{}
	network.route("http://"+s.TailnetAddr(), false)
	var journalMu sync.Mutex
	var local *transport.Journal
	options := fleetclient.Options{Mode: "kitchen", KitchenCapacity: 2, Server: "http://kitchen-connection.invalid", Dir: t.TempDir(),
		HTTP: &http.Client{Transport: network}, RetryEvery: 10 * time.Millisecond, Now: clock.now,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		KitchenCapabilities: func(context.Context) ([]transport.Capability, error) {
			return []transport.Capability{{Name: "codex", Version: "fixture", Available: true}}, nil
		},
		KitchenReconcile: func(_ context.Context, j *transport.Journal) error {
			journalMu.Lock()
			local = j
			journalMu.Unlock()
			return nil
		},
	}
	run := func() (context.CancelFunc, <-chan error) {
		runctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		stopped := make(chan struct{})
		go func() { defer close(stopped); done <- fleetclient.Run(runctx, options) }()
		t.Cleanup(func() { cancel(); <-stopped })
		return cancel, done
	}
	stop, finished := run()
	defer func() { stop() }()
	waitKitchen(t, func() bool {
		got, err := s.KitchenTransport().Connections(ctx)
		return err == nil && len(got) == 1 && got[0].Reconciled
	})
	journalMu.Lock()
	journal := local
	journalMu.Unlock()
	connections, err := s.KitchenTransport().Connections(ctx)
	fixturekit.Must(t, err)
	kitchen := connections[0].Kitchen
	if connections[0].Capacity != 2 || len(connections[0].Capabilities) != 1 || len(s.Fleet().Clients()) != 0 {
		t.Fatalf("kitchen consumes worker slots: %+v", connections)
	}
	order, err := s.KitchenStore().CreateOrder(ctx, "connection-order", kitchen, state.Request{Text: "Keep the filters inline", Projects: []state.ProjectSelection{{Project: "p_11111111111111111111111111111111", Repository: "https://github.com/example/app", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	message, err := s.KitchenStore().Append(ctx, order.ID, state.Event{ID: "owner-reply", At: clock.now(), Message: &state.Message{Conversation: order.Conversation, Author: state.Owner, Text: "Use the inline variant"}})
	fixturekit.Must(t, err)
	_, err = s.KitchenTransport().Enqueue(ctx, kitchen, transport.Envelope{ID: "event:owner-reply", Order: order.ID, Entry: &message})
	fixturekit.Must(t, err)
	waitKitchen(t, func() bool {
		view, err := s.KitchenStore().View(ctx, order.ID)
		return err == nil && len(view.Delivery) == 1
	})
	fixturekit.Must(t, journal.PutExecution(ctx, transport.LocalExecution{Execution: transport.Execution{Order: order.ID, Conversation: order.Conversation, Status: "active", ObservedAt: clock.now()}, Session: "native-local", Directories: []string{"/work/app"}}))
	waitKitchen(t, func() bool {
		got, err := s.KitchenTransport().Connections(ctx)
		return err == nil && len(got[0].Inventory.Executions) == 1
	})
	network.route("", true)
	clock.advance(5 * time.Minute)
	upload := transport.Upload{Order: order.ID, Event: state.Event{ID: "offline-end", At: clock.now(), Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: order.Conversation, Source: state.Provenance{Source: "fake-cli", ObservedAt: clock.now()}}}}
	fixturekit.Must(t, journal.Buffer(ctx, upload))
	stopEntry, err := s.KitchenStore().Append(ctx, order.ID, state.Event{ID: "hard-pause", At: clock.now(), Control: &state.Control{Kind: "hard-pause", Stage: "requested"}})
	fixturekit.Must(t, err)
	_, err = s.KitchenTransport().Enqueue(ctx, kitchen, transport.Envelope{ID: "event:hard-pause", Order: order.ID, Entry: &stopEntry})
	fixturekit.Must(t, err)
	var read transport.ConnectionsResponse
	fixturekit.Must(t, owner.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/connections", nil, &read))
	body, err := json.Marshal(read)
	fixturekit.Must(t, err)
	if strings.Contains(string(body), "native-local") || strings.Contains(string(body), "/work/app") {
		t.Fatal("local native session or clone references leaked into server inventory")
	}
	if !read.Kitchens[0].Stale || read.Kitchens[0].Inventory.Executions[0].Status != "active" || !slices.ContainsFunc(read.Kitchens[0].Deliveries, func(d transport.Delivery) bool { return d.Envelope.ID == "event:hard-pause" && d.ReceivedAt == nil }) {
		t.Fatalf("offline state: %+v", read)
	}
	select {
	case err := <-finished:
		t.Fatalf("outage ended kitchen transport: %v", err)
	default:
	}
	stop()
	fixturekit.Must(t, <-finished)
	fixturekit.Must(t, s.Close())
	s, owner = start(t, opts)
	network.route("http://"+s.TailnetAddr(), false)
	stop, finished = run()
	defer func() { stop(); <-finished }()
	waitKitchen(t, func() bool {
		view, err := s.KitchenStore().View(ctx, order.ID)
		if err != nil {
			return false
		}
		for _, entry := range view.Conversation {
			if entry.Event.ID == "offline-end" {
				return true
			}
		}
		return false
	})
	waitKitchen(t, func() bool {
		got, err := s.KitchenTransport().Connections(ctx)
		return err == nil && len(got) == 1 && len(got[0].Deliveries) == 3 && slices.ContainsFunc(got[0].Deliveries, func(d transport.Delivery) bool { return d.Envelope.ID == "event:hard-pause" && d.ReceivedAt != nil })
	})
	view, err := s.KitchenStore().View(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.Conversation) != 2 || len(view.Delivery) != 1 || view.Delivery[0].Event.Receipt.Stage != state.ReceivedLocally || len(view.Controls) != 1 || view.Controls[0].Event.Control.Stage != "requested" {
		t.Fatalf("restart invented submission or stop: %+v", view)
	}
	journalMu.Lock()
	journal = local
	journalMu.Unlock()
	executions, err := journal.Executions(ctx)
	fixturekit.Must(t, err)
	if len(executions) != 1 || executions[0].Session != "native-local" || executions[0].Execution.Status != "active" {
		t.Fatalf("outage/restart lost local execution: %+v", executions)
	}
	var again transport.ConnectionsResponse
	fixturekit.Must(t, owner.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/connections", nil, &again))
	if len(again.Kitchens) != 1 || again.Kitchens[0].Stale {
		t.Fatalf("reconnect contact: %+v", again)
	}
}

func TestKitchenTransportUsesTailnetIdentityAndHoldsDispatchWithoutRecovery(t *testing.T) {
	rig := newFleetRig(t, "")
	req := api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}}
	resp, out := rig.connect(t, "kitchen", req)
	if out.status != 200 || resp.Mode != "kitchen" || resp.Kitchen == nil {
		t.Fatalf("connect: %d %s", out.status, out.body)
	}
	if _, out := rig.connect(t, "worker", hello(3)); out.status != 200 {
		t.Fatalf("worker connect: %s", out.body)
	}
	if got := rig.s.Fleet().Clients(); len(got) != 1 || got[0].Slots != 3 {
		t.Fatalf("capacity mixed: %+v", got)
	}
	wrong := rig.post(t, "another-node", api.ClientRoute(resp.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true})
	if wrong.status == 200 {
		t.Fatal("another node used kitchen session")
	}
	first := decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(resp.Lease, "kitchen/sync"), transport.SyncRequest{Reconciled: true}))
	if first.Reconciled {
		t.Fatal("first exchange did not hold dispatch")
	}
	held := decodeReply[transport.SyncResponse](t, rig.post(t, "kitchen", api.ClientRoute(resp.Lease, "kitchen/sync"), transport.SyncRequest{}))
	if held.Reconciled || len(held.Envelopes) != 0 {
		t.Fatal("dispatch without recovery")
	}
	workerRoute := rig.post(t, "kitchen", api.ClientRoute(resp.Lease, "heartbeat"), api.HeartbeatRequest{})
	if workerRoute.status == 200 {
		t.Fatal("kitchen used worker lease path")
	}
	if err := rig.c.Do(context.Background(), http.MethodPost, api.ClientConnectPath, req, &api.ClientConnectResponse{}); err == nil {
		t.Fatal("local listener accepted kitchen protocol")
	}
}
