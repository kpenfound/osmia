package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) sendComparisonSynthesis(ctx context.Context, pin state.Comparison, req api.ComparisonSynthesisRequest) *APIError {
	s.handInMu.Lock()
	defer s.handInMu.Unlock()
	decision, err := s.kitchenStore.ComparisonDecision(ctx, pin.ID)
	if err != nil {
		return kitchenIntakeError(err)
	}
	if decision.Revision != req.Revision || decision.Revision == 0 {
		return &APIError{Code: Conflict, Message: "The owner decision changed; read its recorded synthesis request before sending."}
	}
	if decision.Synthesis == "" || (decision.Target != "kitchen" && decision.Target != "workgroup") {
		return &APIError{Code: Validation, Message: "Record synthesis instructions and a target attempt before sending."}
	}
	operation := state.OperationID(fmt.Sprintf("comparison-synthesis:%s:%d", pin.ID, decision.Revision))
	input, err := json.Marshal(decision)
	if err != nil {
		return kitchenIntakeError(err)
	}
	if decision.Target == "kitchen" {
		view, err := s.kitchenStore.View(ctx, pin.Order)
		if err != nil {
			return kitchenIntakeError(err)
		}
		message := recovery.Input{Operation: string(operation), Conversation: view.Conversations[len(view.Conversations)-1].ID, Kind: "message", Text: decision.Synthesis}
		message, err = pinSynthesisInput(ctx, s.kitchenStore, operation, input, message)
		if err != nil {
			return kitchenIntakeError(err)
		}
		_, err = s.kitchenRecovery().Accept(ctx, pin.Order, message)
		if err != nil {
			return &APIError{Code: Conflict, Message: err.Error()}
		}
	} else {
		_, refusal := s.send(ctx, string(pin.Workstream), api.SendRequest{Text: decision.Synthesis}, func(request trace.TurnRequest) (trace.TurnRequest, error) {
			return pinSynthesisInput(ctx, s.kitchenStore, operation, input, request)
		})
		if refusal != nil {
			return refusal
		}
	}
	if err := s.step("comparison-synthesis-accepted"); err != nil {
		return kitchenIntakeError(err)
	}
	return nil
}

func pinSynthesisInput[T any](ctx context.Context, store *state.Store, operation state.OperationID, input json.RawMessage, message T) (T, error) {
	old, err := store.Submission(ctx, operation, input)
	if err == nil {
		var pinned T
		err = json.Unmarshal(old, &pinned)
		return pinned, err
	}
	if !errors.Is(err, state.ErrNotFound) {
		return message, err
	}
	body, err := json.Marshal(message)
	if err != nil {
		return message, err
	}
	return message, store.PinSubmission(ctx, operation, input, body)
}
