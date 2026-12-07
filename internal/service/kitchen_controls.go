package service

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"strings"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

// KitchenControls supplies admission, retry eligibility and reconciliation transitions.
func (s *Service) KitchenControls() *control.Controller { return s.kitchenControls }

func kitchenControlError(err error) error {
	if err == nil {
		return nil
	}
	code := api.Internal
	switch {
	case errors.Is(err, state.ErrNotFound):
		code = api.NotFound
	case errors.Is(err, state.ErrConflict), errors.Is(err, control.ErrHeld), errors.Is(err, state.ErrLocalUnavailable), errors.Is(err, retention.ErrHeld):
		code = api.Conflict
	case errors.Is(err, control.ErrValidation), errors.Is(err, retention.ErrValidation):
		code = api.Validation
	case errors.Is(err, transport.ErrSession):
		code = api.LeaseEnded
	}
	return &APIError{Code: code, Message: err.Error()}
}

func (s *Service) kitchenControlHTTP(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == api.Prefix+"/kitchens/budget" && r.Method == http.MethodGet {
		out, err := s.kitchenBudget(r.Context())
		answerWith(w, 200)(out, kitchenControlError(err))
		return true
	}
	path, ok := strings.CutPrefix(r.URL.Path, api.Prefix+"/kitchens/")
	if !ok {
		return false
	}
	target, ok := strings.CutSuffix(path, "/controls")
	if !ok || (r.Method != http.MethodGet && r.Method != http.MethodPut && r.Method != http.MethodPost) {
		return false
	}
	if id, ok := strings.CutPrefix(target, "orders/"); ok && !strings.Contains(id, "/") {
		if r.Method == http.MethodGet {
			out, err := s.kitchenControls.Order(r.Context(), state.OrderID(id))
			answerWith(w, 200)(out, kitchenControlError(err))
		} else if r.Method == http.MethodPost {
			var req control.OrderChange
			if decode(w, r, &req) {
				out, err := s.kitchenControls.Change(r.Context(), state.OrderID(id), req)
				if err == nil {
					err = s.deliverKitchenStops(r.Context())
				}
				answerWith(w, 200)(out, kitchenControlError(err))
			}
		} else {
			fail(w, NotFound)
		}
		return true
	}
	if strings.Contains(target, "/") || target == "" {
		return false
	}
	if r.Method == http.MethodGet {
		out, err := s.kitchenControls.Kitchen(r.Context(), state.KitchenID(target))
		answerWith(w, 200)(out, kitchenControlError(err))
	} else if r.Method == http.MethodPut {
		var req control.SettingsChange
		if decode(w, r, &req) {
			out, err := s.kitchenControls.Configure(r.Context(), state.KitchenID(target), req)
			if err == nil {
				err = s.deliverKitchenStops(r.Context())
			}
			answerWith(w, 200)(out, kitchenControlError(err))
		}
	} else {
		fail(w, NotFound)
	}
	return true
}

func (s *Service) sharedKitchenPause() string {
	if s.store == nil {
		return ""
	}
	snapshot, _ := s.store.Snapshot()
	for _, p := range snapshot.Pauses {
		if p.Target == factoryTarget {
			return p.Mode
		}
	}
	return ""
}

func (s *Service) deliverKitchenStops(ctx context.Context) error {
	if s.kitchenControls == nil {
		return nil
	}
	if err := s.kitchenControls.SetSharedPause(ctx, s.sharedKitchenPause()); err != nil {
		return err
	}
	connections, err := s.kitchenTransport.Connections(ctx)
	if err != nil {
		return err
	}
	for _, connection := range connections {
		status, err := s.kitchenControls.Kitchen(ctx, connection.Kitchen)
		if err != nil {
			return err
		}
		for _, order := range status.Orders {
			entries, err := s.kitchenStore.Entries(ctx, order.Order, 0)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				ctl := entry.Event.Control
				if ctl == nil || ctl.Stage != "requested" || ctl.Invocation == "" || ctl.Command != "" {
					continue
				}
				if ctl.Kind != "interrupt" && ctl.Kind != "hard-pause" && ctl.Kind != "order-cap" {
					continue
				}
				_, err = s.kitchenTransport.Enqueue(ctx, connection.Kitchen, transport.Envelope{ID: "event:" + string(entry.Event.ID), Order: order.Order, Entry: &entry})
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) kitchenBudget(ctx context.Context) (api.KitchenBudgetStatus, error) {
	day := s.localDay()
	costs, err := control.DailyCosts(ctx, s.kitchenStore, day.start, day.end)
	if err != nil {
		return api.KitchenBudgetStatus{}, err
	}
	kitchen, err := control.Sum(costs)
	if err != nil {
		return api.KitchenBudgetStatus{}, err
	}
	cfg, projects := s.runtimes()
	limit := ""
	factory := spendTotal{known: new(big.Rat)}
	if cfg != nil {
		limit = cfg.Budget.PerDay
		for _, p := range projects {
			if !cfg.Active(p.id) {
				continue
			}
			own, err := daySpend(day, p.repository)
			if err != nil {
				return api.KitchenBudgetStatus{}, err
			}
			factory = factory.plus(own)
		}
	}
	k, err := kitchenSpend(kitchen)
	if err != nil {
		return api.KitchenBudgetStatus{}, err
	}
	total := factory.plus(k)
	return api.KitchenBudgetStatus{Day: day.date, StartsAt: day.start, EndsAt: day.end, Timezone: day.location.String(), LimitUSD: limit, SpendUSD: total.String(),
		UnknownCosts: total.unknown, Kitchen: kitchen, Costs: costs, Notice: "The daily boundary uses the service host's local calendar day. Daily exhaustion and soft pause hold new starts and wakes; active work continues, so totals may exceed the limit."}, nil
}

func kitchenSpend(spend control.Spend) (spendTotal, error) {
	amount, ok := new(big.Rat).SetString(spend.USD)
	if !ok {
		return spendTotal{}, errors.New("invalid kitchen spend")
	}
	precision := 0
	if _, fraction, ok := strings.Cut(spend.USD, "."); ok {
		precision = len(fraction)
	}
	return spendTotal{approximate: spend.ApproximateUSD != "0", known: amount, precision: precision, unknown: spend.Unknown}, nil
}

func (s *Service) kitchenAdmissionHTTP(w http.ResponseWriter, r *http.Request, ident fleet.Identity, session, route string) {
	defer s.hub.Publish(Event{Kind: EventRuntime})
	connection, err := s.kitchenTransport.AuthorizeSession(r.Context(), ident.ID, session)
	if err != nil {
		answerWith(w, 200)(control.Admission{}, kitchenControlError(err))
		return
	}
	if route == "kitchen/reconcile" {
		var req control.Reconciliation
		if !decode(w, r, &req) {
			return
		}
		order, err := s.kitchenStore.Order(r.Context(), req.Order)
		if err == nil && order.Kitchen != connection.Kitchen {
			err = state.ErrConflict
		}
		if err == nil {
			var result *control.Reservation
			result, err = s.kitchenControls.ReconcileResult(r.Context(), req)
			if err == nil {
				s.reportKitchenExecution(r.Context(), req.Order, result)
			}
		}
		answerWith(w, 200)(api.MutationResponse{}, kitchenControlError(err))
		return
	}
	if route == "kitchen/outcome" {
		var req control.Outcome
		if !decode(w, r, &req) {
			return
		}
		order, err := s.kitchenStore.Order(r.Context(), req.Order)
		if err == nil && order.Kitchen != connection.Kitchen {
			err = state.ErrConflict
		}
		if err == nil {
			var result *control.Reservation
			result, err = s.kitchenControls.CompleteResult(r.Context(), req)
			if err == nil {
				s.reportKitchenExecution(r.Context(), req.Order, result)
			}
		}
		answerWith(w, 200)(api.MutationResponse{}, kitchenControlError(err))
		return
	}
	var req control.AdmissionRequest
	if !decode(w, r, &req) {
		return
	}
	order, err := s.kitchenStore.Order(r.Context(), req.Order)
	if err == nil && order.Kitchen != connection.Kitchen {
		err = state.ErrConflict
	}
	if err != nil {
		answerWith(w, 200)(control.Admission{}, kitchenControlError(err))
		return
	}
	budget, err := s.kitchenBudget(r.Context())
	if err != nil {
		answerWith(w, 200)(control.Admission{}, err)
		return
	}
	total := control.Spend{USD: budget.SpendUSD}
	reconciled := connection.Reconciled
	for _, execution := range connection.Inventory.Executions {
		if execution.Status == "prepared" || execution.Status == "quiet" {
			continue
		}
		status, readErr := s.kitchenControls.Order(r.Context(), execution.Order)
		if readErr != nil || status.Reservation == nil || execution.Invocation == "" || status.Reservation.Invocation != execution.Invocation || status.Reservation.Status == "quiet" {
			reconciled = false
		}
	}
	out, err := s.kitchenControls.Admit(r.Context(), req, control.Conditions{Online: true, Reconciled: reconciled, Pause: s.sharedKitchenPause(), BudgetExhausted: total.Reached(budget.LimitUSD)})
	if err == nil {
		reason := ""
		if !req.Readiness.Authenticated {
			reason = "Login repair required"
		}
		s.reportKitchenBlock(r.Context(), req.Order, "login", reason)
		reason = ""
		if !req.Readiness.Prepared {
			reason = "Preparation incomplete; repair authentication or skills synchronization before launch."
		}
		s.reportKitchenBlock(r.Context(), req.Order, "preparation", reason)
	}
	answerWith(w, 200)(out, kitchenControlError(err))
}
