package service

import (
	"context"
	"net/http"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// KitchenRetention supplies the durable policy controller used by client cleanup.
func (s *Service) KitchenRetention() retention.Server {
	return retention.Server{Store: s.kitchenStore, Now: s.now}
}

// CleanupKitchenOrder rechecks accepted wakes and PR facts before local removal.
// The cleaner must hold its local invocation lock through inspection and removal.
func (s *Service) CleanupKitchenOrder(ctx context.Context, id state.OrderID, cleaner retention.Cleaner) (retention.Status, error) {
	return s.KitchenRetention().Cleanup(ctx, id, cleaner)
}

func (s *Service) kitchenRetentionHTTP(w http.ResponseWriter, r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, api.Prefix+"/kitchens/orders/")
	if !ok {
		return false
	}
	id, action, ok := strings.Cut(path, "/")
	if !ok || id == "" || strings.Contains(action, "/") {
		return false
	}
	server := s.KitchenRetention()
	switch {
	case action == "retention" && r.Method == http.MethodGet:
		out, err := server.View(r.Context(), state.OrderID(id))
		answerWith(w, 200)(out, kitchenControlError(err))
	case action == "retention" && r.Method == http.MethodPost:
		var req retention.Change
		if decode(w, r, &req) {
			out, err := server.Change(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, kitchenControlError(err))
		}
	case action == "follow-up" && r.Method == http.MethodPost:
		var req retention.FollowUp
		if decode(w, r, &req) {
			out, err := server.FollowUp(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, kitchenControlError(err))
		}
	default:
		return false
	}
	return true
}

// KitchenOrderRetention reads final-turn timing, cleanup permission and local-loss limits.
func (c *Client) KitchenOrderRetention(ctx context.Context, id state.OrderID) (retention.Status, error) {
	var out retention.Status
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(id)+"/retention", nil, &out)
	return out, err
}

// RetainKitchenOrder dismisses, requests repair or grants inspection-specific discard permission.
func (c *Client) RetainKitchenOrder(ctx context.Context, id state.OrderID, change retention.Change) (retention.Status, error) {
	var out retention.Status
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/retention", change, &out)
	return out, err
}

// FollowUpKitchenOrder creates an explicit linked order after removal or disk loss.
func (c *Client) FollowUpKitchenOrder(ctx context.Context, id state.OrderID, input retention.FollowUp) (state.Order, error) {
	var out state.Order
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/follow-up", input, &out)
	return out, err
}
