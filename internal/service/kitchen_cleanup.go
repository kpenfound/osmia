package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type cleanupExchange struct {
	request    retention.CleanupRequest
	decoder    *json.Decoder
	encoder    *json.Encoder
	controller *http.ResponseController
}

func (e cleanupExchange) Cleanup(ctx context.Context, id state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	return authorize(*e.request.Inspection, func(allow bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.encoder.Encode(retention.CleanupFrame{Remove: true, AllowUnpublished: allow}); err != nil {
			return err
		}
		if err := e.controller.Flush(); err != nil {
			return err
		}
		var completion retention.CleanupRequest
		if err := e.decoder.Decode(&completion); err != nil {
			return err
		}
		if completion.Result == nil || completion.Order != "" || completion.Inspection != nil {
			return errors.New("invalid local cleanup acknowledgement")
		}
		result := completion.Result
		if !result.Removed || result.Error != "" {
			return errors.New("local cleanup was not confirmed: " + result.Error)
		}
		return nil
	})
}

func (s *Service) kitchenCleanupHTTP(w http.ResponseWriter, r *http.Request, ident fleet.Identity, session string) {
	connection, err := s.kitchenTransport.AuthorizeSession(r.Context(), ident.ID, session)
	if err != nil {
		failWith(w, kitchenControlError(err).(*APIError))
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.EnableFullDuplex(); err != nil {
		failWith(w, &APIError{Code: Unavailable, Message: "protected cleanup requires a full-duplex connection"})
		return
	}
	if err := controller.SetReadDeadline(time.Now().Add(resultTimeout)); err != nil {
		failWith(w, &APIError{Code: Unavailable, Message: "cleanup exchange deadlines unavailable"})
		return
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	var request retention.CleanupRequest
	if err := decoder.Decode(&request); err != nil {
		failWith(w, &APIError{Code: Validation, Message: "invalid cleanup inspection"})
		return
	}
	if request.Order == "" || request.Inspection == nil || request.Result != nil || request.Inspection.Fingerprint == "" && request.Inspection.Reason == "" {
		failWith(w, &APIError{Code: Validation, Message: "cleanup requires an order and local inspection"})
		return
	}
	order, err := s.kitchenStore.Order(r.Context(), request.Order)
	if err != nil {
		failWith(w, kitchenControlError(err).(*APIError))
		return
	}
	if order.Kitchen != connection.Kitchen {
		failWith(w, &APIError{Code: Conflict, Message: "cleanup requires this order's kitchen"})
		return
	}
	if !connection.Reconciled {
		reason := "Local reconciliation is incomplete; cleanup is deferred until inspection and recovery succeed."
		if request.Inspection.Reason != "" {
			reason += " " + request.Inspection.Reason
		}
		request.Inspection = &workspace.Inspection{Reason: reason}
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	encoder := json.NewEncoder(w)
	out, err := s.CleanupKitchenOrder(r.Context(), request.Order, cleanupExchange{request: request, decoder: decoder, encoder: encoder, controller: controller})
	frame := retention.CleanupFrame{Status: &out}
	if err != nil {
		frame.Error = err.Error()
	}
	encoder.Encode(frame)
	controller.Flush()
}
