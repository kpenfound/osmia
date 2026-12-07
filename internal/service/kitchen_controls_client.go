package service

import (
	"context"
	"net/http"
	"net/url"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// KitchenControlStatus reads capacity, pauses, reservations and pending stops.
func (c *Client) KitchenControlStatus(ctx context.Context, id state.KitchenID) (control.KitchenStatus, error) {
	var out control.KitchenStatus
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/"+url.PathEscape(string(id))+"/controls", nil, &out)
	return out, err
}

// ConfigureKitchen applies a retryable owner capacity or pause decision.
func (c *Client) ConfigureKitchen(ctx context.Context, id state.KitchenID, change control.SettingsChange) (control.KitchenStatus, error) {
	var out control.KitchenStatus
	err := c.Do(ctx, http.MethodPut, api.Prefix+"/kitchens/"+url.PathEscape(string(id))+"/controls", change, &out)
	return out, err
}

// KitchenOrderControls reads order holds, stop evidence and cost provenance.
func (c *Client) KitchenOrderControls(ctx context.Context, id state.OrderID) (control.OrderStatus, error) {
	var out control.OrderStatus
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+url.PathEscape(string(id))+"/controls", nil, &out)
	return out, err
}

// ControlKitchenOrder interrupts, clears an owner interruption, or edits an optional cap.
func (c *Client) ControlKitchenOrder(ctx context.Context, id state.OrderID, change control.OrderChange) (control.OrderStatus, error) {
	var out control.OrderStatus
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+url.PathEscape(string(id))+"/controls", change, &out)
	return out, err
}

// KitchenDailyBudget reads shared daily spend and kitchen observation coverage.
func (c *Client) KitchenDailyBudget(ctx context.Context) (api.KitchenBudgetStatus, error) {
	var out api.KitchenBudgetStatus
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/budget", nil, &out)
	return out, err
}

type kitchenGateway struct {
	client  *Client
	session string
}

// KitchenGateway supplies authenticated admission and outcome calls to the local dispatcher.
// The client must use the kitchen's current tailnet connection session.
func (c *Client) KitchenGateway(session string) control.Gateway {
	return kitchenGateway{client: c, session: session}
}

func (g kitchenGateway) Admit(ctx context.Context, request control.AdmissionRequest) (control.Admission, error) {
	var out control.Admission
	err := g.client.Do(ctx, http.MethodPost, api.ClientRoute(g.session, "kitchen/admit"), request, &out)
	return out, err
}

func (g kitchenGateway) Complete(ctx context.Context, outcome control.Outcome) error {
	return g.client.Do(ctx, http.MethodPost, api.ClientRoute(g.session, "kitchen/outcome"), outcome, nil)
}

func (g kitchenGateway) Reconcile(ctx context.Context, proof control.Reconciliation) error {
	return g.client.Do(ctx, http.MethodPost, api.ClientRoute(g.session, "kitchen/reconcile"), proof, &api.MutationResponse{})
}

func (g kitchenGateway) Cleanup(ctx context.Context, id state.OrderID, cleaner retention.Cleaner) (retention.Status, error) {
	return retention.RemoteCleanup(ctx, g.client.http, "http://osmia"+api.ClientRoute(g.session, "kitchen/cleanup"), id, cleaner)
}
