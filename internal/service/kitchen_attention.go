package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/attention"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func (s *Service) kitchenAttention() attention.Controller {
	cfg := s.current()
	dir, _ := cfg.Root.Kitchens()
	return attention.Controller{Directory: dir, Store: s.kitchenStore, Now: s.now, WebhookConfigured: cfg.Notify.Webhook != "", Signals: s.kitchenAttentionSignals}
}

func (s *Service) kitchenAttentionSignals(ctx context.Context, order state.Order) ([]attention.Signal, error) {
	out := []attention.Signal{}
	status, err := s.kitchenControls.Order(ctx, order.ID)
	if err != nil {
		return nil, err
	}
	if status.Retry.OwnerHold == "exhausted" {
		out = append(out, attention.Signal{Key: "retry:" + status.Retry.Episode, Reason: "Automatic provider retries exhausted; choose wait, retry or restart the schedule."})
	}
	connections, err := s.kitchenTransport.Connections(ctx)
	if err != nil {
		return nil, err
	}
	for _, connection := range connections {
		if connection.Kitchen != order.Kitchen {
			continue
		}
		for _, capability := range connection.Capabilities {
			if !capability.Available && capability.Repair != "" {
				out = append(out, attention.Signal{Key: "capability:" + capability.Name, Reason: capability.Repair})
			}
		}
	}
	return out, nil
}

func (s *Service) reportKitchenBlock(ctx context.Context, id state.OrderID, key, reason string) {
	if err := s.kitchenAttention().Report(ctx, id, key, reason); err != nil {
		s.log().Error("Kitchen operational attention could not be recorded", "order", id, "error", err)
	}
}

func (s *Service) reportKitchenExecution(ctx context.Context, id state.OrderID, reservation *control.Reservation) {
	if reservation == nil {
		return
	}
	reason := ""
	if reservation.Status == "uncertain" || reservation.Acceptance == "unknown" && reservation.Status != "quiet" {
		reason = attention.ExecutionRepair
	}
	body, err := json.Marshal(reservation)
	if err == nil {
		identity := state.EventID(fmt.Sprintf("attention:%s:execution:%x", id, sha256.Sum256(body)))
		err = s.kitchenAttention().ReportEvidence(ctx, id, "execution", reason, identity)
	}
	if err != nil {
		s.log().Error("Kitchen execution attention could not be recorded", "order", id, "error", err)
	}
}

func kitchenAttentionError(err error) error {
	if errors.Is(err, attention.ErrValidation) {
		return &APIError{Code: api.Validation, Message: err.Error()}
	}
	return kitchenControlError(err)
}

func (s *Service) kitchenAttentionHTTP(w http.ResponseWriter, r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, api.Prefix+"/kitchens/")
	if !ok {
		return false
	}
	c := s.kitchenAttention()
	if id, ok := strings.CutSuffix(path, "/subscriptions"); ok && id != "" && !strings.Contains(id, "/") {
		switch r.Method {
		case http.MethodGet:
			out, err := c.Subscription(r.Context(), state.KitchenID(id))
			answerWith(w, 200)(out, kitchenAttentionError(err))
		case http.MethodPut:
			var req attention.Subscription
			if decode(w, r, &req) {
				out, err := c.Subscribe(r.Context(), state.KitchenID(id), req)
				answerWith(w, 200)(out, kitchenAttentionError(err))
			}
		default:
			return false
		}
		return true
	}
	path, ok = strings.CutPrefix(path, "orders/")
	if !ok {
		return false
	}
	id, action, ok := strings.Cut(path, "/")
	if !ok || id == "" {
		return false
	}
	switch {
	case action == "attention" && r.Method == http.MethodGet:
		out, err := c.View(r.Context(), state.OrderID(id))
		answerWith(w, 200)(out, kitchenAttentionError(err))
	case action == "read" && r.Method == http.MethodPost:
		var req attention.Read
		if decode(w, r, &req) {
			out, err := c.MarkRead(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, kitchenAttentionError(err))
		}
	case action == "mute" && r.Method == http.MethodPut:
		var req attention.Mute
		if decode(w, r, &req) {
			out, err := c.SetMute(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, kitchenAttentionError(err))
		}
	default:
		return false
	}
	return true
}

func (n *notifier) kitchenPass(ctx context.Context) {
	if n.s.kitchenStore == nil {
		return
	}
	kitchens, err := n.s.kitchenStore.Kitchens(ctx)
	if err != nil {
		n.s.log().Error("Kitchen attention unavailable", "error", err)
		return
	}
	cfg := n.s.current()
	c := n.s.kitchenAttention()
	for _, kitchen := range kitchens {
		err := c.Deliver(ctx, kitchen.ID, func(ctx context.Context, order state.OrderID, event attention.Event) error {
			body := fmt.Sprintf("Osmia kitchen attention.\nKitchen: %s\nOrder: %s\nEvent: %s\nKind: %s\n", kitchen.Name, order, event.ID, event.Kind)
			if event.Reason != "" {
				body += "Reason: " + oneLine(event.Reason) + "\n"
			}
			return n.post(ctx, cfg.Notify.Webhook, body)
		})
		if err != nil && ctx.Err() == nil {
			n.s.log().Error("Kitchen attention unavailable", "kitchen", kitchen.ID, "error", err)
		}
	}
}

// KitchenAttention reads unread response access and independent alert history.
func (c *Client) KitchenAttention(ctx context.Context, id state.OrderID) (attention.View, error) {
	var out attention.View
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(id)+"/attention", nil, &out)
	return out, err
}

// ReadKitchenResponses acknowledges exactly the responses displayed.
func (c *Client) ReadKitchenResponses(ctx context.Context, id state.OrderID, read attention.Read) (attention.View, error) {
	var out attention.View
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/read", read, &out)
	return out, err
}

// MuteKitchenOrder suppresses future alerts while retaining conversation and history.
func (c *Client) MuteKitchenOrder(ctx context.Context, id state.OrderID, mute attention.Mute) (attention.View, error) {
	var out attention.View
	err := c.Do(ctx, http.MethodPut, api.Prefix+"/kitchens/orders/"+string(id)+"/mute", mute, &out)
	return out, err
}

// KitchenSubscriptions reads the kitchen's optional webhook and PR event preferences.
func (c *Client) KitchenSubscriptions(ctx context.Context, id state.KitchenID) (attention.Subscription, error) {
	var out attention.Subscription
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/"+string(id)+"/subscriptions", nil, &out)
	return out, err
}

// SubscribeKitchen selects future alerts without replaying earlier events.
func (c *Client) SubscribeKitchen(ctx context.Context, id state.KitchenID, subscription attention.Subscription) (attention.Subscription, error) {
	var out attention.Subscription
	err := c.Do(ctx, http.MethodPut, api.Prefix+"/kitchens/"+string(id)+"/subscriptions", subscription, &out)
	return out, err
}
