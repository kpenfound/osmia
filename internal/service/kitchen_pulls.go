package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	kgithub "github.com/kpenfound/osmia/internal/kitchen/github"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
)

func (s *Service) kitchenPulls() kgithub.Observer {
	dir, _ := s.current().Root.Kitchens()
	reader := s.options.KitchenPulls
	if reader == nil {
		reader, _ = s.options.PullRequests.(pulls.Observer)
	}
	return kgithub.Observer{Directory: dir, Store: s.kitchenStore, GitHub: reader, Now: s.now,
		Acquire: func(project config.ProjectID) (func(), bool) {
			_, projects := s.runtimes()
			for _, p := range projects {
				if p.id == project {
					return s.tryGitOperation(p.repository)
				}
			}
			return s.gitOperations.try(project, config.DefaultGitOperations, nil)
		},
		Deliver: func(ctx context.Context, id state.OrderID) error {
			order, err := s.kitchenStore.Order(ctx, id)
			if err != nil {
				return err
			}
			return s.kitchenRecovery().Pump(ctx, order.Kitchen)
		}}
}

func kitchenPullError(err error) error {
	if errors.Is(err, kgithub.ErrValidation) {
		return &APIError{Code: api.Validation, Message: err.Error()}
	}
	if errors.Is(err, kgithub.ErrUnavailable) {
		return &APIError{Code: api.Unavailable, Message: err.Error()}
	}
	return kitchenControlError(err)
}

func (s *Service) kitchenPullHTTP(w http.ResponseWriter, r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, api.Prefix+"/kitchens/orders/")
	if !ok {
		return false
	}
	id, action, ok := strings.Cut(path, "/")
	if !ok || id == "" {
		return false
	}
	observer := s.kitchenPulls()
	switch {
	case action == "pulls" && r.Method == http.MethodGet:
		out, err := observer.View(r.Context(), state.OrderID(id))
		answerWith(w, 200)(out, kitchenPullError(err))
	case action == "pulls" && r.Method == http.MethodPost:
		var request kgithub.Change
		if decode(w, r, &request) {
			out, err := observer.Change(r.Context(), state.OrderID(id), request)
			answerWith(w, 200)(out, kitchenPullError(err))
		}
	case action == "pulls/poll" && r.Method == http.MethodPost:
		out, err := observer.Poll(r.Context(), state.OrderID(id))
		answerWith(w, 200)(out, kitchenPullError(err))
	case action == "pulls/forward" && r.Method == http.MethodPost:
		var request kgithub.Forward
		if decode(w, r, &request) {
			out, err := observer.Forward(r.Context(), state.OrderID(id), request)
			answerWith(w, 200)(out, kitchenPullError(err))
		}
	default:
		return false
	}
	return true
}

func (s *Service) runKitchenPulls(ctx context.Context) {
	defer close(s.kitchenPullsDone)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		connections, err := s.kitchenTransport.Connections(ctx)
		if err == nil {
			for _, connection := range connections {
				orders, err := s.kitchenStore.Orders(ctx, connection.Kitchen)
				if err != nil {
					break
				}
				for _, order := range orders {
					if ctx.Err() != nil {
						return
					}
					if _, err := s.kitchenPulls().Poll(ctx, order.ID); err != nil && ctx.Err() == nil {
						s.log().Error("kitchen PR observation failed; will retry", "order", string(order.ID), "error", err.Error())
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// KitchenPulls reads association provenance, remote evidence and resolution facts.
func (c *Client) KitchenPulls(ctx context.Context, id state.OrderID) (kgithub.View, error) {
	var out kgithub.View
	err := c.Do(ctx, http.MethodGet, api.Prefix+"/kitchens/orders/"+string(id)+"/pulls", nil, &out)
	return out, err
}

// ChangeKitchenPull explicitly attaches, corrects or detaches a PR without changing it on GitHub.
func (c *Client) ChangeKitchenPull(ctx context.Context, id state.OrderID, request kgithub.Change) (kgithub.View, error) {
	var out kgithub.View
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/pulls", request, &out)
	return out, err
}

// PollKitchenPulls refreshes external facts under ordinary network capacity.
func (c *Client) PollKitchenPulls(ctx context.Context, id state.OrderID) (kgithub.View, error) {
	var out kgithub.View
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/pulls/poll", nil, &out)
	return out, err
}

// ForwardKitchenNews sends an owner-selected observation through ordinary delivery.
func (c *Client) ForwardKitchenNews(ctx context.Context, id state.OrderID, request kgithub.Forward) (kgithub.View, error) {
	var out kgithub.View
	err := c.Do(ctx, http.MethodPost, api.Prefix+"/kitchens/orders/"+string(id)+"/pulls/forward", request, &out)
	return out, err
}
