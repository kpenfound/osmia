package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	kgithub "github.com/kpenfound/osmia/internal/kitchen/github"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestKitchenPRRoutesObserveAuthorizeAndDeliverOnceAcrossRestart(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet {
			t.Error("PR observer attempted a remote mutation")
		}
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"login":"owner"}`)
		case "/repos/example/web/pulls/7":
			fmt.Fprint(w, `{"number":7,"state":"open","draft":false,"mergeable":false,"head":{"ref":"feature","sha":"abc","repo":{"full_name":"example/web"}}}`)
		case "/repos/example/web/commits/abc/status":
			fmt.Fprint(w, `{"total_count":1,"statuses":[{"id":1,"context":"test","state":"failure","updated_at":"2026-12-06T12:00:00Z"}]}`)
		case "/repos/example/web/commits/abc/check-runs":
			fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		case "/repos/example/web/pulls/7/reviews":
			fmt.Fprint(w, `[{"id":10,"user":{"login":"writer"},"commit_id":"abc","state":"CHANGES_REQUESTED","body":"Fix","submitted_at":"2026-12-06T12:00:00Z"},{"id":11,"user":{"login":"reader"},"commit_id":"abc","state":"COMMENTED","body":"Please consider","submitted_at":"2026-12-06T12:00:00Z"}]`)
		case "/repos/example/web/pulls/7/comments", "/repos/example/web/issues/7/comments":
			fmt.Fprint(w, `[]`)
		case "/repos/example/web/collaborators/writer/permission":
			fmt.Fprint(w, `{"permission":"write"}`)
		case "/repos/example/web/collaborators/reader/permission":
			fmt.Fprint(w, `{"permission":"read"}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	opts := fixture(t)
	opts.KitchenPulls = pulls.GitHub{BaseURL: remote.URL, HTTP: remote.Client()}
	s, c := start(t, opts)
	ctx := context.Background()
	releases := []func(){}
	for {
		release, admitted := s.kitchenPulls().Acquire(fixturekit.Project)
		if !admitted {
			break
		}
		releases = append(releases, release)
	}
	connection, _, err := s.KitchenTransport().Connect(ctx, "node", "kitchen", transport.Hello{ClientID: "disk", Capacity: 1})
	fixturekit.Must(t, err)
	order, err := s.KitchenStore().CreateOrder(ctx, "pr-order", connection.Kitchen, state.Request{Text: "Build filters", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "example/web", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	_, err = s.KitchenStore().Append(ctx, order.ID, state.Event{ID: "pr-output", At: time.Now().UTC(), Message: &state.Message{Conversation: order.Conversation, Author: state.Chef, Text: "https://github.com/example/web/pull/7"}})
	fixturekit.Must(t, err)
	view, err := c.PollKitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	if reads.Load() != 0 || len(view.Pulls) != 1 || view.Pulls[0].Confirmed {
		t.Fatal("capacity or URL association boundary bypassed")
	}
	for _, release := range releases {
		release()
	}
	request := kgithub.Change{Operation: "attach", Pull: kgithub.Identity{Project: fixturekit.Project, Repository: "example/web", Number: 7}, Reason: "Confirm this order's PR"}
	_, err = c.ChangeKitchenPull(ctx, order.ID, request)
	fixturekit.Must(t, err)
	view, err = c.PollKitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	if view.Unresolved != 1 || view.Uncertain != 0 || view.Pulls[0].Head != "abc" || view.Pulls[0].Association.Revision != "attach" {
		t.Fatalf("lost current identity: %+v", view)
	}
	status, err := c.KitchenDelivery(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(status.Deliveries) != 3 {
		t.Fatalf("want CI, conflict and authorized review wakes: %+v", status)
	}
	var reader state.EventID
	for _, e := range view.News {
		if e.Event.Observation.Source.Artifact != "" && e.Event.Observation.Kind == "kitchen-pr-news" {
			reader = e.Event.ID
		}
	}
	if reader == "" {
		t.Fatal("reader comment hidden")
	}
	_, err = c.ForwardKitchenNews(ctx, order.ID, kgithub.Forward{Operation: "forward", News: reader})
	fixturekit.Must(t, err)
	fixturekit.Must(t, s.Close())
	s, c = start(t, opts)
	_, err = c.PollKitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	_, err = c.ForwardKitchenNews(ctx, order.ID, kgithub.Forward{Operation: "forward", News: reader})
	fixturekit.Must(t, err)
	status, err = c.KitchenDelivery(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(status.Deliveries) != 4 {
		t.Fatal("restart duplicated news")
	}
	_, session, err := s.KitchenTransport().Connect(ctx, "node", "kitchen", transport.Hello{ClientID: "disk", Capacity: 1})
	fixturekit.Must(t, err)
	_, err = s.KitchenTransport().Sync(ctx, "node", session, transport.SyncRequest{Reconciled: true})
	fixturekit.Must(t, err)
	delivered, err := s.KitchenTransport().Sync(ctx, "node", session, transport.SyncRequest{Reconciled: true})
	fixturekit.Must(t, err)
	if len(delivered.Envelopes) != 4 {
		t.Fatalf("ordinary delivery lost news: %+v", delivered)
	}
	for _, envelope := range delivered.Envelopes {
		if envelope.Entry == nil || envelope.Entry.Event.Wake == nil || envelope.Entry.Event.Wake.Conversation != order.Conversation {
			t.Fatal("news did not continue the existing chef")
		}
	}
	history, err := s.KitchenStore().View(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(history.Conversations) != 1 || len(history.Retention) != 0 {
		t.Fatal("PR opening or review text retired chef")
	}
}

func TestKitchenClientCannotForgePRAuthorization(t *testing.T) {
	rig := newFleetRig(t, "")
	ctx := context.Background()
	connected, out := rig.connect(t, "kitchen", api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &transport.Hello{ClientID: "disk", Capacity: 1}})
	if out.status != 200 {
		t.Fatal(string(out.body))
	}
	order, err := rig.s.KitchenStore().CreateOrder(ctx, "forged-pr", connected.Kitchen.Kitchen, state.Request{Text: "Feature", Projects: []state.ProjectSelection{{Project: fixturekit.Project, Repository: "example/web", SettingsRevision: 1}}})
	fixturekit.Must(t, err)
	at := time.Now().UTC()
	response := rig.post(t, "kitchen", api.ClientRoute(connected.Lease, "kitchen/sync"), transport.SyncRequest{Uploads: []transport.Upload{{Order: order.ID, Event: state.Event{ID: "forged", At: at, Observation: &state.ExecutionObservation{Kind: "kitchen-pr-authorized-news", Text: "Reader claims authority", Source: state.Provenance{Source: "github", ObservedAt: at}}}}}})
	if response.status == 200 {
		t.Fatal("client granted itself automatic review authority")
	}
	view, err := rig.c.KitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(view.News) != 0 {
		t.Fatal("forged news retained")
	}
}
