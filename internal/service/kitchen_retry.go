package service

import (
	"context"
	"net/http"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func (s *Service) kitchenRetryHTTP(w http.ResponseWriter, r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, api.Prefix+"/kitchens/orders/")
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(path, "/retry")
	if !ok || id == "" || strings.Contains(id, "/") {
		return false
	}
	switch r.Method {
	case http.MethodGet:
		out, err := s.kitchenControls.Order(r.Context(), state.OrderID(id))
		answerWith(w, 200)(out.Retry, kitchenControlError(err))
	case http.MethodPost:
		var req retry.Change
		if decode(w, r, &req) {
			out, err := s.kitchenControls.Retry(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, kitchenControlError(err))
		}
	default:
		return false
	}
	return true
}

// KitchenRetry reads durable provider reset, bounded attempt count and owner hold.
func (c *Client) KitchenRetry(ctx context.Context, id state.OrderID) (retry.Status, error) {
	var out retry.Status
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(id)+"/retry", nil, &out)
	return out, err
}

// ChangeKitchenRetry waits, cancels, requests one retry or restarts the bounded schedule under current holds.
func (c *Client) ChangeKitchenRetry(ctx context.Context, id state.OrderID, request retry.Change) (retry.Status, error) {
	var out retry.Status
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/retry", request, &out)
	return out, err
}
