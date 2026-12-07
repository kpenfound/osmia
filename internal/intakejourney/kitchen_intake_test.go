package intakejourney

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerIntakeKitchen(t *testing.T, s *journey.Service) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), s.Cfg.Root)
	fixturekit.Must(t, err)
	_, err = store.Register(context.Background(), "ki_intake", "Intake kitchen")
	fixturekit.Must(t, err)
	t.Cleanup(func() { store.Close() })
	return store
}

func kitchenIntakeBoundary(t *testing.T, d *designProjects, hook func(string) error) {
	t.Helper()
	options := d.s.Options
	options.Boundary = func(_ context.Context, name string) error { return hook(name) }
	d.c.Close()
	fixturekit.Must(t, d.s.Close())
	d.s, d.c = journey.StartT(t, options)
	var err error
	d.repo, err = d.s.Repository(d.home)
	fixturekit.Must(t, err)
}

func TestKitchenDesignPinSurvivesLostResponseEditsDeletionAndRestart(t *testing.T) {
	t.Parallel()
	d := newDesignProjects(t)
	store := registerIntakeKitchen(t, d.s)
	ctx := context.Background()
	revision := recordDesignProjects(t, d.repo, d.stream, "Implement inline filters.", []config.ProjectID{d.other, d.home})
	request := api.DesignKitchenRequest{Operation: "design-intake", Kitchen: "ki_intake", BriefRevision: revision}
	path := api.Prefix + "/design/" + string(d.stream) + "/kitchen"
	var crashed atomic.Bool
	kitchenIntakeBoundary(t, d, func(name string) error {
		if name == "kitchen-order-accepted" && crashed.CompareAndSwap(false, true) {
			return errors.New("lost response")
		}
		return nil
	})
	var result api.KitchenOrderResponse
	if err := d.c.Do(ctx, "POST", path, request, &result); err == nil {
		t.Fatal("expected a lost acceptance response")
	}
	fixturekit.Must(t, d.c.Do(ctx, "POST", path, request, &result))
	accepted := result.Order
	if accepted.Request.Text != "Implement inline filters." || accepted.Request.Design.BriefRevision != revision ||
		accepted.Request.Projects[0].Project != d.other || accepted.Request.Projects[1].Project != d.home {
		t.Fatalf("wrong pinned request: %+v", accepted.Request)
	}
	_, err := store.Append(ctx, accepted.ID, state.Event{ID: "chef-response", At: time.Now(), Message: &state.Message{Conversation: accepted.Conversation, Author: state.Chef, Text: "Keep the filters inline?"}})
	fixturekit.Must(t, err)
	recordDesignProjects(t, d.repo, d.stream, "A different request.", []config.ProjectID{d.home})
	fixturekit.Must(t, d.c.Do(ctx, "POST", path, request, &result))
	if !reflect.DeepEqual(result.Order, accepted) {
		t.Fatal("retry rewrote acceptance")
	}
	var stale api.KitchenOrderResponse
	request.Operation = "stale-preview"
	if err := d.c.Do(ctx, "POST", path, request, &stale); !intakefixture.Failed(err, api.Conflict) {
		t.Fatalf("stale preview: %v", err)
	}
	orders, err := store.Orders(ctx, "ki_intake")
	fixturekit.Must(t, err)
	if len(orders) != 1 {
		t.Fatalf("stale preview created an order: %d", len(orders))
	}
	fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/destroy", nil, &api.SessionDestroyResponse{}))
	options := d.s.Options
	fixturekit.Must(t, d.s.Close())
	restarted, client := journey.StartT(t, options)
	_ = restarted
	request.Operation = "design-intake"
	fixturekit.Must(t, client.Do(ctx, "POST", path, request, &result))
	if !reflect.DeepEqual(result.Order, accepted) {
		t.Fatal("deletion or restart changed the order")
	}
	var view state.OrderView
	fixturekit.Must(t, client.Do(ctx, "GET", api.Prefix+"/kitchens/orders/"+string(accepted.ID), nil, &view))
	if len(view.Conversation) != 1 {
		t.Fatalf("conversation lost: %+v", view)
	}
}

func TestKitchenDirectTextAndLinksUseOrderedRegistrySelection(t *testing.T) {
	t.Parallel()
	d := newDesignProjects(t)
	store := registerIntakeKitchen(t, d.s)
	ctx := context.Background()
	for i, text := range []string{"Implement filters.", "Fix https://github.com/owner/api/issues/12 and https://github.com/owner/client/pull/9"} {
		req := api.KitchenOrderRequest{Operation: state.OperationID([]string{"plain", "links"}[i]), Kitchen: "ki_intake", Text: text, Projects: []config.ProjectID{d.other, d.home}}
		var out api.KitchenOrderResponse
		fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", req, &out))
		if out.Order.Request.Text != text || out.Order.Request.Projects[0].Project != d.other || out.Order.Request.Projects[1].Project != d.home {
			t.Fatalf("selection/text: %+v", out)
		}
		req.Text = "Changed"
		if err := d.c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", req, &out); !intakefixture.Failed(err, api.Conflict) {
			t.Fatalf("identity overwrite: %v", err)
		}
	}
	for _, selection := range [][]config.ProjectID{nil, {d.home, d.home}, {d.inactive}, {"invalid"}, {"p_0123456789abcdef0123456789abcdef"}} {
		req := api.KitchenOrderRequest{Operation: "invalid", Kitchen: "ki_intake", Text: "Do work.", Projects: selection}
		if err := d.c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", req, &api.KitchenOrderResponse{}); !intakefixture.Failed(err, api.Validation) {
			t.Fatalf("selection %v: %v", selection, err)
		}
	}
	orders, err := store.Orders(ctx, "ki_intake")
	fixturekit.Must(t, err)
	if len(orders) != 2 {
		t.Fatalf("invalid requests created orders: %d", len(orders))
	}
}

func TestKitchenRepositoryCreationRecoversPinnedSubmission(t *testing.T) {
	for _, boundary := range []string{"kitchen-submission-pinned", "repository-created", "active-project-listed", "kitchen-order-accepted"} {
		t.Run(boundary, func(t *testing.T) {
			f := newNewProjectStartFixture(t, true)
			registerIntakeKitchen(t, f.s)
			ctx := context.Background()
			req := api.KitchenOrderRequest{Operation: "new-repository", Kitchen: "ki_intake", Text: "Build a gadget.", NewProject: &api.NewProject{Name: "Gadget", Repo: "gadget", Charter: gadgetCharter}}
			f.crash.Store(boundary)
			var out api.KitchenOrderResponse
			if err := f.c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", req, &out); err == nil {
				t.Fatal("expected pinned submission interruption")
			}
			f.restart(t)
			fixturekit.Must(t, f.c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", req, &out))
			accepted := out.Order
			fixturekit.Must(t, f.c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", req, &out))
			if !reflect.DeepEqual(out.Order, accepted) || len(accepted.Request.Projects) != 1 || accepted.Request.Projects[0].Repository != "owner/gadget" {
				t.Fatalf("creation retry: %+v", out)
			}
			if strings.Contains(accepted.Request.Text, "first unit") || strings.Contains(accepted.Request.Text, "dagger check") || !strings.Contains(accepted.Request.Text, "runnable code and checks") {
				t.Fatalf("non-neutral goal: %s", accepted.Request.Text)
			}
			if f.github.CreateCalls() != 1 {
				t.Fatalf("repository creation calls: %d", f.github.CreateCalls())
			}
		})
	}
}

func TestDesignWorkgroupStartPreservesOriginalConversationForKitchen(t *testing.T) {
	t.Parallel()
	d := newDesignProjects(t)
	registerIntakeKitchen(t, d.s)
	d.script(func(_ context.Context, _ agent.Request, _ *agent.Turn, _ *mcp.ClientSession) (*agent.Result, error) {
		return &agent.Result{ClaudeID: "design-continuity", ResultText: "Design discussion remains open."}, nil
	})
	d.say(t, "Private design discussion.", 2)
	rev := recordDesignProjects(t, d.repo, d.stream, "Implement inline filters.", []config.ProjectID{d.home})
	started, err := d.c.DesignStart(context.Background(), d.stream)
	fixturekit.Must(t, err)
	if started.Workstream == d.stream {
		t.Fatal("workgroup reused the design conversation")
	}
	d.say(t, "Continue the design.", 4)
	var out api.KitchenOrderResponse
	fixturekit.Must(t, d.c.Do(context.Background(), "POST", api.Prefix+"/design/"+string(d.stream)+"/kitchen", api.DesignKitchenRequest{Operation: "after-workgroup", Kitchen: "ki_intake", BriefRevision: rev}, &out))
	if out.Order.Request.Text != "Implement inline filters." {
		t.Fatalf("kitchen received transcript or mechanics: %+v", out.Order.Request)
	}
	view, err := d.c.Design(context.Background(), d.stream)
	fixturekit.Must(t, err)
	if !slices.Equal(view.Design.Projects, []config.ProjectID{d.home}) {
		t.Fatalf("design selection changed: %+v", view)
	}
}
