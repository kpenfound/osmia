package service

import (
	"context"
	"errors"
	"net/http"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

func (s *Service) openKitchenTransport(ctx context.Context, root config.Root) error {
	store, err := state.Open(ctx, root)
	if err != nil {
		return err
	}
	s.kitchenStore = store
	dir, err := root.Kitchens()
	if err != nil {
		return err
	}
	s.kitchenControls, err = control.Open(dir, store, s.now)
	if err != nil {
		return err
	}
	s.kitchenTransport, err = transport.NewServer(dir, store, s.options.Fleet.Now, 0)
	return err
}

func (s *Service) closeKitchenTransport() {
	if s.kitchenTransport != nil {
		s.kitchenTransport.Close()
	}
	if s.kitchenStore != nil {
		s.kitchenStore.Close()
	}
}

// KitchenTransport supplies the durable transport seam to kitchen control controllers.
func (s *Service) KitchenTransport() *transport.Server { return s.kitchenTransport }

// KitchenStore supplies the independent kitchen domain repository.
func (s *Service) KitchenStore() *state.Store { return s.kitchenStore }

func (s *Service) connectKitchen(w http.ResponseWriter, r *http.Request, ident fleet.Identity, req api.ClientConnectRequest) {
	if req.Version != api.ClientProtocolVersion {
		failWith(w, &APIError{Code: api.VersionMismatch, Message: "kitchen client and server must use the same client protocol version"})
		return
	}
	if req.Kitchen == nil || req.Slots != 0 || len(req.Running) != 0 || req.Draining || req.Kitchen.ClientID == "" || req.Kitchen.Capacity < 1 {
		failWith(w, &APIError{Code: api.Validation, Message: "kitchen mode requires kitchen settings without worker slots or running turns"})
		return
	}
	connection, session, err := s.kitchenTransport.Connect(r.Context(), ident.ID, ident.Name, *req.Kitchen)
	if err == nil {
		err = s.kitchenControls.InitializeCapacity(r.Context(), connection.Kitchen, connection.Capacity)
		if err == nil {
			var status control.KitchenStatus
			status, err = s.kitchenControls.Kitchen(r.Context(), connection.Kitchen)
			connection.Capacity = status.Settings.ActiveSlots
		}
	}
	if errors.Is(err, transport.ErrLocalState) {
		err = &APIError{Code: api.Conflict, Message: err.Error()}
	}
	answerWith(w, 200)(api.ClientConnectResponse{Version: api.ClientProtocolVersion, Mode: "kitchen", Lease: session,
		Client: ident, Kitchen: &connection, HeartbeatSeconds: 10}, err)
}

func (s *Service) syncKitchen(w http.ResponseWriter, r *http.Request, ident fleet.Identity, session string) {
	defer s.hub.Publish(Event{Kind: EventRuntime})
	var req transport.SyncRequest
	if !decodeLimit(w, r, &req, resultLimit) {
		return
	}
	err := s.enqueueKitchenOrders(r.Context(), transport.KitchenID(ident.ID))
	if err == nil {
		err = s.kitchenControls.PumpRetries(r.Context(), transport.KitchenID(ident.ID))
	}
	if err == nil {
		err = s.kitchenRecovery().Pump(r.Context(), transport.KitchenID(ident.ID))
	}
	var out transport.SyncResponse
	if err == nil {
		out, err = s.kitchenTransport.Sync(r.Context(), ident.ID, session, req)
	}
	if errors.Is(err, transport.ErrSession) {
		err = &APIError{Code: api.LeaseEnded, Message: err.Error()}
	} else if errors.Is(err, state.ErrConflict) {
		err = &APIError{Code: api.Conflict, Message: err.Error()}
	} else if errors.Is(err, state.ErrNotFound) {
		err = &APIError{Code: api.Conflict, Message: "reconciliation requires a missing server kitchen record"}
	}
	if err == nil {
		err = s.deliverKitchenStops(r.Context())
	}
	answerWith(w, 200)(out, err)
}

func (s *Service) kitchenConnections(ctx context.Context) ([]transport.Connection, error) {
	connections, err := s.kitchenTransport.Connections(ctx)
	if err != nil {
		return nil, err
	}
	for i := range connections {
		status, err := s.kitchenControls.Kitchen(ctx, connections[i].Kitchen)
		if err != nil {
			return nil, err
		}
		connections[i].Capacity = status.Settings.ActiveSlots
	}
	return connections, nil
}

func (s *Service) enqueueKitchenOrders(ctx context.Context, kitchen state.KitchenID) error {
	orders, err := s.kitchenStore.Orders(ctx, kitchen)
	if err != nil {
		return err
	}
	for _, order := range orders {
		if _, err := s.kitchenTransport.Enqueue(ctx, kitchen, transport.Envelope{ID: "order:" + string(order.ID), Order: order.ID, Request: &order}); err != nil {
			return err
		}
	}
	return nil
}
