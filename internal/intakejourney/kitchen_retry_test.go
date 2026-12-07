package intakejourney

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
)

func TestKitchenConcurrentSubmissionAndInactiveProjectRetryKeepOneOrder(t *testing.T) {
	t.Parallel()
	d := newDesignProjects(t)
	store := registerIntakeKitchen(t, d.s)
	ctx := context.Background()
	req := api.KitchenOrderRequest{Operation: "concurrent", Kitchen: "ki_intake", Text: "Implement filters.", Projects: []config.ProjectID{d.other, d.home}}
	const count = 8
	results := make(chan api.KitchenOrderResponse, count)
	failures := make(chan error, count)
	var workers sync.WaitGroup
	for range count {
		workers.Go(func() {
			out, err := d.c.SubmitKitchenOrder(ctx, req)
			if err != nil {
				failures <- err
				return
			}
			results <- out
		})
	}
	workers.Wait()
	close(results)
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	var accepted state.Order
	for out := range results {
		if accepted.ID == "" {
			accepted = out.Order
		}
		if !reflect.DeepEqual(accepted, out.Order) {
			t.Fatal("concurrent retry created another order")
		}
	}
	if accepted.ID == "" {
		t.Fatal("no accepted order")
	}
	_, err := d.c.RemoveProject(ctx, d.other)
	fixturekit.Must(t, err)
	out, err := d.c.SubmitKitchenOrder(ctx, req)
	fixturekit.Must(t, err)
	if !reflect.DeepEqual(out.Order, accepted) {
		t.Fatal("registry removal changed accepted selection")
	}
	req.Operation = "inactive"
	if _, err := d.c.SubmitKitchenOrder(ctx, req); !intakefixture.Failed(err, api.Validation) {
		t.Fatalf("inactive selection accepted: %v", err)
	}
	orders, err := store.Orders(ctx, "ki_intake")
	fixturekit.Must(t, err)
	if len(orders) != 1 {
		t.Fatalf("retry created %d orders", len(orders))
	}
}

func TestKitchenPinnedSubmissionRecoversAfterDesignDeletion(t *testing.T) {
	t.Parallel()
	d := newDesignProjects(t)
	store := registerIntakeKitchen(t, d.s)
	ctx := context.Background()
	revision := recordDesignProjects(t, d.repo, d.stream, "Implement filters.", []config.ProjectID{d.other, d.home})
	request := api.DesignKitchenRequest{Operation: "pinned-before-order", Kitchen: "ki_intake", BriefRevision: revision}
	var interrupted atomic.Bool
	kitchenIntakeBoundary(t, d, func(name string) error {
		if name == "kitchen-submission-pinned" && interrupted.CompareAndSwap(false, true) {
			return errors.New("interrupted after pin")
		}
		return nil
	})
	if _, err := d.c.GiveDesignToKitchen(ctx, d.stream, request); err == nil {
		t.Fatal("expected interrupted pin response")
	}
	orders, err := store.Orders(ctx, "ki_intake")
	fixturekit.Must(t, err)
	if len(orders) != 0 {
		t.Fatal("fault did not interrupt before order creation")
	}
	fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/destroy", nil, &api.SessionDestroyResponse{}))
	out, err := d.c.GiveDesignToKitchen(ctx, d.stream, request)
	fixturekit.Must(t, err)
	if out.Order.Request.Text != "Implement filters." || out.Order.Request.Projects[0].Project != d.other || out.Order.Request.Design.BriefRevision != revision {
		t.Fatalf("pinned submission changed: %+v", out)
	}
}
