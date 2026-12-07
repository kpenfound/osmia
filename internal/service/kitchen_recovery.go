package service

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func (s *Service) kitchenRecovery() recovery.Server {
	dir, _ := s.current().Root.Kitchens()
	return recovery.Server{Directory: dir, Store: s.kitchenStore, Transport: s.kitchenTransport, Now: s.now}
}

func recoveryError(err error) error {
	if errors.Is(err, recovery.ErrHeld) {
		return &APIError{Code: api.Conflict, Message: err.Error()}
	}
	if errors.Is(err, recovery.ErrValidation) {
		return &APIError{Code: api.Validation, Message: err.Error()}
	}
	return kitchenControlError(err)
}

func (s *Service) kitchenRecoveryHTTP(w http.ResponseWriter, r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, api.Prefix+"/kitchens/orders/")
	if !ok {
		return false
	}
	id, action, ok := strings.Cut(path, "/")
	if !ok || id == "" || strings.Contains(action, "/") {
		return false
	}
	server := s.kitchenRecovery()
	switch {
	case action == "delivery" && r.Method == http.MethodGet:
		out, err := server.View(r.Context(), state.OrderID(id))
		answerWith(w, 200)(out, recoveryError(err))
	case action == "messages" && r.Method == http.MethodPost:
		var req recovery.Input
		if decode(w, r, &req) {
			out, err := server.Accept(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, recoveryError(err))
		}
	case action == "recovery" && r.Method == http.MethodPost:
		var req recovery.Choice
		if decode(w, r, &req) {
			out, err := server.Choose(r.Context(), state.OrderID(id), req)
			answerWith(w, 200)(out, recoveryError(err))
		}
	default:
		return false
	}
	return true
}

// KitchenDelivery reads distinct acceptance, local receipt, CLI submission and uncertainty evidence.
func (c *Client) KitchenDelivery(ctx context.Context, id state.OrderID) (recovery.Status, error) {
	var out recovery.Status
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(id)+"/delivery", nil, &out)
	return out, err
}

// ReplyToKitchen accepts one durable ordinary owner message or wake.
func (c *Client) ReplyToKitchen(ctx context.Context, id state.OrderID, request recovery.Input) (recovery.Result, error) {
	var out recovery.Result
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/messages", request, &out)
	return out, err
}

// RecoverKitchen explicitly resends uncertain input or chooses a safely offered labelled replacement.
func (c *Client) RecoverKitchen(ctx context.Context, id state.OrderID, request recovery.Choice) (recovery.Result, error) {
	var out recovery.Result
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/recovery", request, &out)
	return out, err
}
