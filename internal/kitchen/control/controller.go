package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	kruntime "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// Controller serializes admission and owner decisions across handles and restarts.
type Controller struct {
	directory string
	store     *state.Store
	now       func() time.Time
}

type orderRecord struct {
	ProviderRetry retry.Record
	Limits        map[string]bool
	Released      map[string]state.EventID
	OrderStatus
	Through int64
	Seen    map[string]bool
}

type record struct {
	SharedPause string
	Kitchens    map[state.KitchenID]Settings
	Orders      map[state.OrderID]*orderRecord
	Operations  map[string]string
}

// Open selects durable control storage alongside the kitchen domain store.
func Open(directory string, store *state.Store, now func() time.Time) (*Controller, error) {
	directory = filepath.Join(directory, "controls")
	if err := localstate.Direct(directory); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("kitchen controls require a domain store")
	}
	if now == nil {
		now = time.Now
	}
	return &Controller{directory: directory, store: store, now: now}, nil
}

func (c *Controller) update(ctx context.Context, change func(*record) error, orders ...state.OrderID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := localstate.Open(c.directory, "admission")
	if err != nil {
		return err
	}
	defer f.Close()
	r := record{Kitchens: map[state.KitchenID]Settings{}, Orders: map[state.OrderID]*orderRecord{}, Operations: map[string]string{}}
	if err := f.Load(&r); err != nil {
		return err
	}
	for _, id := range orders {
		orderState(&r, id)
	}
	if err := c.refresh(ctx, &r); err != nil {
		return err
	}
	if err := change(&r); err != nil {
		return err
	}
	if err := f.Save(r); err != nil {
		return err
	}
	for id, o := range r.Orders {
		for _, stop := range o.Stops {
			e := state.Event{ID: stop.ID, At: stop.At, Control: &state.Control{Kind: stop.Kind, Stage: "requested", Reason: stop.Reason, Invocation: stop.Invocation}}
			if _, err := c.store.Append(ctx, id, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func settings(r *record, kitchen state.KitchenID) Settings {
	if s, ok := r.Kitchens[kitchen]; ok {
		return s
	}
	return Settings{ActiveSlots: 1, Pause: "none"}
}

func orderState(r *record, id state.OrderID) *orderRecord {
	if o := r.Orders[id]; o != nil {
		return o
	}
	o := &orderRecord{OrderStatus: OrderStatus{Order: id, CapNotice: CapNotice, Stops: []Stop{}, Costs: []CostEntry{}, Spend: Spend{USD: "0", KnownUSD: "0", ApproximateUSD: "0"}}, Seen: map[string]bool{}}
	r.Orders[id] = o
	return o
}

func remember(r *record, target string, operation string, value any) (bool, error) {
	if operation == "" {
		return false, fmt.Errorf("%w: operation identity required", ErrValidation)
	}
	b, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	key := target + ":" + operation
	if existing, ok := r.Operations[key]; ok {
		if existing != string(b) {
			return false, state.ErrConflict
		}
		return false, nil
	}
	r.Operations[key] = string(b)
	return true, nil
}

// Configure changes owner capacity or pause without evicting active orders.
func (c *Controller) Configure(ctx context.Context, kitchen state.KitchenID, change SettingsChange) (KitchenStatus, error) {
	if _, err := c.store.Kitchen(ctx, kitchen); err != nil {
		return KitchenStatus{}, err
	}
	if (change.ActiveSlots != nil && *change.ActiveSlots < 1) || (change.Pause != "" && change.Pause != "none" && change.Pause != "soft" && change.Pause != "hard") {
		return KitchenStatus{}, fmt.Errorf("%w: positive capacity and none, soft or hard pause required", ErrValidation)
	}
	err := c.update(ctx, func(r *record) error {
		fresh, err := remember(r, string(kitchen), change.Operation, change)
		if err != nil || !fresh {
			return err
		}
		s := settings(r, kitchen)
		if change.ActiveSlots != nil {
			s.ActiveSlots = *change.ActiveSlots
		}
		if change.Pause != "" {
			s.Pause, s.Reason = change.Pause, change.Reason
		}
		r.Kitchens[kitchen] = s
		return c.applyStops(ctx, r)
	})
	if err != nil {
		return KitchenStatus{}, err
	}
	return c.Kitchen(ctx, kitchen)
}

// Change records an interruption hold, owner resume, or optional order cap.
func (c *Controller) Change(ctx context.Context, id state.OrderID, change OrderChange) (OrderStatus, error) {
	if _, err := c.store.Order(ctx, id); err != nil {
		return OrderStatus{}, err
	}
	if change.Action != "interrupt" && change.Action != "resume" && change.Action != "cap" {
		return OrderStatus{}, fmt.Errorf("%w: choose interrupt, resume or cap", ErrValidation)
	}
	if change.CapUSD != nil && (change.Action != "cap" || *change.CapUSD <= 0 || math.IsNaN(*change.CapUSD) || math.IsInf(*change.CapUSD, 0)) {
		return OrderStatus{}, fmt.Errorf("%w: enabled cap must be finite and positive", ErrValidation)
	}
	err := c.update(ctx, func(r *record) error {
		fresh, err := remember(r, string(id), change.Operation, change)
		if err != nil || !fresh {
			return err
		}
		o := orderState(r, id)
		switch change.Action {
		case "interrupt":
			o.Interrupted = true
		case "resume":
			o.Interrupted = false
		case "cap":
			o.CapUSD = change.CapUSD
		}
		return c.applyStops(ctx, r)
	})
	if err != nil {
		return OrderStatus{}, err
	}
	return c.Order(ctx, id)
}

func (c *Controller) refresh(ctx context.Context, r *record) error {
	for id, o := range r.Orders {
		entries, err := c.store.Entries(ctx, id, 0)
		if err != nil {
			return err
		}
		o.Costs = []CostEntry{}
		c.refreshRetry(o, entries)
		for _, e := range entries {
			if obs := e.Event.Observation; obs != nil {
				if obs.Cost != nil {
					o.Costs = append(o.Costs, CostEntry{Order: id, Event: e.Event.ID, At: obs.Cost.Source.ObservedAt, Cost: *obs.Cost})
				}
				a := o.Reservation
				if e.Sequence > o.Through && a != nil && obs.Invocation == a.Invocation && a.Acceptance == string(kruntime.Accepted) {
					switch obs.Kind {
					case state.TurnStarted, kruntime.ProcessStarted:
						if a.Status != "quiet" {
							a.Status = "active"
						}
					case state.TurnEnded:
						a.Status = "quiet"
					case kruntime.ExecutionUncertain:
						a.Status = "uncertain"
					case kruntime.ProcessExited:
						if a.Status != "quiet" {
							a.Status = "uncertain"
						}
					}
				}
			}
			if ctl := e.Event.Control; ctl != nil && ctl.Command != "" {
				for i := range o.Stops {
					stop := &o.Stops[i]
					if ctl.Command != stop.ID || ctl.Invocation != stop.Invocation || ctl.Kind != stop.Kind || stop.Stage == "confirmed" {
						continue
					}
					if ctl.Stage == "confirmed" || ctl.Stage == "uncertain" || ctl.Stage == "received-locally" || ctl.Stage == "delivered" {
						stop.Stage = ctl.Stage
						stop.Evidence = ctl.Reason
						recorded := e.AcceptedAt
						stop.RecordedAt = &recorded
					}
				}
			}
		}
		if len(entries) > 0 {
			o.Through = entries[len(entries)-1].Sequence
		}
		o.Spend, err = Sum(o.Costs)
		if err != nil {
			return err
		}
	}
	return c.applyStops(ctx, r)
}

func (c *Controller) applyStops(ctx context.Context, r *record) error {
	for id, o := range r.Orders {
		a := o.Reservation
		if a == nil || a.Status == "quiet" {
			continue
		}
		order, err := c.store.Order(ctx, id)
		if err != nil {
			return err
		}
		kind, reason := "", ""
		switch {
		case settings(r, order.Kitchen).Pause == "hard" || r.SharedPause == "hard":
			kind, reason = "hard-pause", "Owner requested a hard pause; stop confirmation is pending."
		case o.Interrupted:
			kind, reason = "interrupt", "Owner requested interruption; directory and conversation are retained."
		case capReached(o):
			kind, reason = "order-cap", CapNotice
		}
		if kind == "" {
			continue
		}
		found := false
		for _, stop := range o.Stops {
			if stop.Invocation == a.Invocation && stop.Kind == kind {
				found = true
			}
		}
		if !found {
			name, err := localstate.Name()
			if err != nil {
				return err
			}
			o.Stops = append(o.Stops, Stop{ID: state.EventID("control:" + name), Invocation: a.Invocation, Kind: kind, Stage: "requested", Reason: reason, At: c.now().UTC()})
		}
	}
	return nil
}

func capReached(o *orderRecord) bool {
	return o.CapUSD != nil && o.Spend.Reached(strconv.FormatFloat(*o.CapUSD, 'f', -1, 64))
}

// Sweep publishes pending stop commands after buffered cost or control observations arrive.
func (c *Controller) Sweep(ctx context.Context) error {
	return c.update(ctx, func(*record) error { return nil })
}

// Order reads independent hold and stop states without inferring cessation from silence.
func (c *Controller) Order(ctx context.Context, id state.OrderID) (OrderStatus, error) {
	if _, err := c.store.Order(ctx, id); err != nil {
		return OrderStatus{}, err
	}
	var out OrderStatus
	err := c.update(ctx, func(r *record) error { out = orderState(r, id).OrderStatus; return nil }, id)
	return out, err
}

// Kitchen reads owner-selected capacity and the admitted orders using it.
func (c *Controller) Kitchen(ctx context.Context, id state.KitchenID) (KitchenStatus, error) {
	if _, err := c.store.Kitchen(ctx, id); err != nil {
		return KitchenStatus{}, err
	}
	orders, err := c.store.Orders(ctx, id)
	if err != nil {
		return KitchenStatus{}, err
	}
	ids := make([]state.OrderID, 0, len(orders))
	for _, order := range orders {
		ids = append(ids, order.ID)
	}
	var out KitchenStatus
	err = c.update(ctx, func(r *record) error {
		out = KitchenStatus{Kitchen: id, Settings: settings(r, id), Orders: []OrderStatus{}}
		for _, order := range orders {
			o := orderState(r, order.ID)
			out.Orders = append(out.Orders, o.OrderStatus)
			if o.Reservation != nil && o.Reservation.Status != "quiet" {
				out.ActiveOrders++
			}
		}
		return nil
	}, ids...)
	return out, err
}

// Admit atomically reserves one active slot after checking every current hold.
// Reusing an invocation never grants permission to launch it twice.
func (c *Controller) Admit(ctx context.Context, req AdmissionRequest, conditions Conditions) (Admission, error) {
	order, err := c.store.Order(ctx, req.Order)
	if err != nil {
		return Admission{}, err
	}
	if req.Invocation == "" {
		return Admission{}, fmt.Errorf("%w: invocation required", ErrValidation)
	}
	out := Admission{Holds: []string{}}
	err = c.update(ctx, func(r *record) error {
		o := orderState(r, order.ID)
		s := settings(r, order.Kitchen)
		hold := func(test bool, reason string) {
			if test {
				out.Holds = append(out.Holds, reason)
			}
		}
		hold(!conditions.Online, "Kitchen offline; no new server-dispatched work")
		hold(!conditions.Reconciled || !req.Readiness.Reconciled, "Reconcile processes, delivery and side effects")
		hold(!req.Readiness.Authenticated, "Login repair required")
		hold(!req.Readiness.Prepared, "Preparation incomplete")
		hold(s.Pause != "none" || conditions.Pause != "" || r.SharedPause != "", "Paused; clear the current pause before starting or resuming")
		hold(conditions.BudgetExhausted, "Daily budget reached; active work may exceed the limit")
		hold(capReached(o), "Order cap reached; "+CapNotice)
		hold(o.Interrupted, "Owner interruption hold")
		if req.RetrySchedule != "" && (o.ProviderRetry.Episode == "" || req.RetrySchedule != o.ProviderRetry.Schedule) {
			out.Obsolete = true
			return nil
		}
		hold(o.RetryHold != "", "Owner or provider retry hold: "+o.RetryHold)
		hold(o.NextEligibleAt != nil && c.now().Before(*o.NextEligibleAt), "Provider retry is not eligible yet")
		hold(o.Seen[req.Invocation], "Invocation already admitted; reconcile before retry")
		hold(o.Reservation != nil && o.Reservation.Status != "quiet", "Existing lead is active or uncertain")
		for _, stop := range o.Stops {
			hold(stop.Stage != "confirmed", "Stop pending confirmation")
		}
		entries, err := c.store.Entries(ctx, order.ID, 0)
		if err != nil {
			return err
		}
		unavailable := false
		lost := false
		for _, entry := range entries {
			if retention := entry.Event.Retention; retention != nil {
				if retention.Kind == "removal-intent" || retention.Kind == "removed" || retention.Kind == "cleanup-interrupted" {
					unavailable = true
				}
				if retention.Kind == "local-state" {
					lost = retention.LocalState == "unavailable"
				}
			}
		}
		hold(unavailable || lost, "Local workspace unavailable or cleanup started; inspect cleanup or create a linked order")
		receipts := map[state.EventID]state.DeliveryStage{}
		for _, e := range entries {
			receipt := e.Event.Receipt
			if receipt == nil {
				continue
			}
			previous := receipts[receipt.Event]
			switch receipt.Stage {
			case state.ReceivedLocally:
				if previous == "" {
					receipts[receipt.Event] = receipt.Stage
				}
			case state.SubmissionUncertain:
				if previous != state.Submitted && previous != state.ResendAuthorized {
					receipts[receipt.Event] = receipt.Stage
				}
			default:
				receipts[receipt.Event] = receipt.Stage
			}
		}
		for _, stage := range receipts {
			hold(stage == state.SubmissionUncertain, "Delivery uncertain; owner or recovery evidence required")
		}
		orders, err := c.store.Orders(ctx, order.Kitchen)
		if err != nil {
			return err
		}
		active := 0
		for _, other := range orders {
			if a := orderState(r, other.ID).Reservation; a != nil && a.Status != "quiet" {
				active++
			}
		}
		hold(active >= s.ActiveSlots, "Waiting for capacity")
		if len(out.Holds) != 0 {
			return nil
		}
		o.ProviderRetry.Reserve(req.Invocation)
		syncRetry(o)
		o.Seen[req.Invocation] = true
		o.Reservation = &Reservation{Invocation: req.Invocation, Status: "uncertain", Acceptance: string(kruntime.Unknown), Evidence: "Admission reserved; backend acceptance requires evidence"}
		out.Allowed = true
		return nil
	}, order.ID)
	return out, err
}

// Complete retains uncertainty unless the backend proves no start or accepted submission.
func (c *Controller) Complete(ctx context.Context, outcome Outcome) error {
	_, err := c.CompleteResult(ctx, outcome)
	return err
}

// CompleteResult returns the applied reservation, or nil when the outcome is ignored.
func (c *Controller) CompleteResult(ctx context.Context, outcome Outcome) (*Reservation, error) {
	if outcome.Evidence == "" || (outcome.Acceptance != string(kruntime.Accepted) && outcome.Acceptance != string(kruntime.NotStarted) && outcome.Acceptance != string(kruntime.Unknown)) {
		return nil, fmt.Errorf("%w: submission evidence required", ErrValidation)
	}
	var out *Reservation
	err := c.update(ctx, func(r *record) error {
		o := orderState(r, outcome.Order)
		if o.Released[outcome.Invocation] != "" {
			return nil
		}
		a := o.Reservation
		if a == nil || a.Invocation != outcome.Invocation {
			return state.ErrConflict
		}
		if a.Acceptance != string(kruntime.Unknown) {
			if a.Acceptance == outcome.Acceptance {
				return nil
			}
			return state.ErrConflict
		}
		a.Acceptance, a.Evidence = outcome.Acceptance, outcome.Evidence
		switch outcome.Acceptance {
		case string(kruntime.NotStarted):
			o.ProviderRetry.NotStarted(outcome.Invocation)
			syncRetry(o)
			a.Status = "quiet"
		case string(kruntime.Accepted):
			a.Status = "active"
			entries, err := c.store.Entries(ctx, outcome.Order, 0)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if obs := e.Event.Observation; obs != nil && obs.Invocation == a.Invocation {
					switch obs.Kind {
					case state.TurnEnded:
						a.Status = "quiet"
					case kruntime.ExecutionUncertain:
						a.Status = "uncertain"
					case kruntime.ProcessExited:
						if a.Status != "quiet" {
							a.Status = "uncertain"
						}
					}
				}
			}
		}
		result := *a
		out = &result
		return nil
	})
	return out, err
}

// Reconcile applies externally proven state to the specified invocation only.
// Stop confirmation alone never resolves uncertain submission or side effects.
func (c *Controller) Reconcile(ctx context.Context, proof Reconciliation) error {
	_, err := c.ReconcileResult(ctx, proof)
	return err
}

// ReconcileResult returns the applied reservation, or nil when the proof is ignored.
func (c *Controller) ReconcileResult(ctx context.Context, proof Reconciliation) (*Reservation, error) {
	if proof.Invocation == "" || proof.Evidence == "" || (proof.Status != "active" && proof.Status != "quiet" && proof.Status != "uncertain") ||
		(proof.Acceptance != string(kruntime.Accepted) && proof.Acceptance != string(kruntime.NotStarted) && proof.Acceptance != string(kruntime.Unknown)) {
		return nil, fmt.Errorf("%w: reconciliation requires invocation, status and submission evidence", ErrValidation)
	}
	if _, err := c.store.Order(ctx, proof.Order); err != nil {
		return nil, err
	}
	var out *Reservation
	err := c.update(ctx, func(r *record) error {
		o := orderState(r, proof.Order)
		if o.Released[proof.Invocation] != "" {
			return nil
		}
		if o.Reservation != nil && o.Reservation.Invocation != proof.Invocation {
			if proof.Acceptance == string(kruntime.NotStarted) && proof.Status == "quiet" {
				o.Seen[proof.Invocation] = true
				return nil
			}
			return state.ErrConflict
		}
		ownerResend := false
		if proof.OwnerChoice != "" && proof.Status == "quiet" {
			entries, err := c.store.Entries(ctx, proof.Order, 0)
			if err != nil {
				return err
			}
			for _, e := range entries {
				ctl := e.Event.Control
				if e.Event.ID == proof.OwnerChoice && ctl != nil && ctl.Kind == "delivery-resend" && ctl.Stage == "requested" && ctl.Invocation == proof.Invocation {
					ownerResend = true
				}
			}
			if !ownerResend {
				return state.ErrConflict
			}
		}
		if ownerResend {
			if o.Released == nil {
				o.Released = map[string]state.EventID{}
			}
			o.Released[proof.Invocation] = proof.OwnerChoice
		}
		if proof.Acceptance == string(kruntime.NotStarted) && proof.Status == "quiet" {
			o.ProviderRetry.NotStarted(proof.Invocation)
			syncRetry(o)
		}
		o.Seen[proof.Invocation] = true
		o.Reservation = &Reservation{Invocation: proof.Invocation, Status: proof.Status, Acceptance: proof.Acceptance, Evidence: proof.Evidence}
		if proof.Acceptance == string(kruntime.Unknown) && !ownerResend {
			o.Reservation.Status = "uncertain"
		}
		result := *o.Reservation
		out = &result
		return nil
	})
	return out, err
}

// SetRetryEligibility persists the provider-rest controller's hold and due time.
// Clearing it grants no exception to admission, capacity or reconciliation.
func (c *Controller) SetRetryEligibility(ctx context.Context, id state.OrderID, hold string, next *time.Time) error {
	if _, err := c.store.Order(ctx, id); err != nil {
		return err
	}
	return c.update(ctx, func(r *record) error {
		o := orderState(r, id)
		o.RetryHold, o.NextEligibleAt = hold, next
		return nil
	})
}

// SetSharedPause applies the current shared owner or daily-budget pause to kitchens.
func (c *Controller) SetSharedPause(ctx context.Context, mode string) error {
	if mode != "" && mode != "soft" && mode != "hard" {
		return ErrValidation
	}
	return c.update(ctx, func(r *record) error { r.SharedPause = mode; return c.applyStops(ctx, r) })
}

// InitializeCapacity retains the first owner-selected client capacity; reconnect cannot overwrite controls.
func (c *Controller) InitializeCapacity(ctx context.Context, id state.KitchenID, capacity int) error {
	if capacity < 1 {
		return ErrValidation
	}
	return c.update(ctx, func(r *record) error {
		if _, ok := r.Kitchens[id]; !ok {
			r.Kitchens[id] = Settings{ActiveSlots: capacity, Pause: "none"}
		}
		return nil
	})
}
