package service

import (
	"context"
	"net/url"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// SubmitKitchenOrder submits direct text with a caller-owned retry identity.
func (c *Client) SubmitKitchenOrder(ctx context.Context, request api.KitchenOrderRequest) (api.KitchenOrderResponse, error) {
	var out api.KitchenOrderResponse
	err := c.Do(ctx, "POST", api.Prefix+"/kitchens/orders", request, &out)
	return out, err
}

// GiveDesignToKitchen submits exactly the reviewed brief revision.
func (c *Client) GiveDesignToKitchen(ctx context.Context, design config.WorkstreamID, request api.DesignKitchenRequest) (api.KitchenOrderResponse, error) {
	var out api.KitchenOrderResponse
	err := c.Do(ctx, "POST", api.Prefix+"/design/"+url.PathEscape(string(design))+"/kitchen", request, &out)
	return out, err
}

// KitchenOrder reads the retained request and server conversation.
func (c *Client) KitchenOrder(ctx context.Context, order state.OrderID) (state.OrderView, error) {
	var out state.OrderView
	err := c.Do(ctx, "GET", api.Prefix+"/kitchens/orders/"+url.PathEscape(string(order)), nil, &out)
	return out, err
}
