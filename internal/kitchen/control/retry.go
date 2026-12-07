package control

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func syncRetry(o *orderRecord) {
	if o.ProviderRetry.Episode == "" && o.Retry.Episode == "" {
		return
	}
	o.RetryHold = o.ProviderRetry.Hold()
	o.NextEligibleAt = o.ProviderRetry.NextEligibleAt
	o.Retry = o.ProviderRetry.Status
}

func (c *Controller) refreshRetry(o *orderRecord, entries []state.Entry) {
	if o.Limits == nil {
		o.Limits = map[string]bool{}
	}
	limited := map[string]bool{}
	resets := map[string]*time.Time{}
	for _, e := range entries {
		if obs := e.Event.Observation; obs != nil && obs.Kind == state.ProviderLimited {
			limited[obs.Invocation] = true
			if obs.ProviderReset != nil && obs.ProviderReset.After(c.now()) {
				resets[obs.Invocation] = obs.ProviderReset
			}
		}
	}
	for _, e := range entries {
		obs := e.Event.Observation
		if e.Sequence <= o.Through || obs == nil {
			continue
		}
		switch obs.Kind {
		case state.ProviderLimited:
			key := obs.Invocation
			if key == "" {
				key = string(e.Event.ID)
			}
			if !o.Limits[key] {
				o.Limits[key] = true
				at := e.Event.At
				if at.After(c.now()) {
					at = c.now()
				}
				conversation := obs.Conversation
				o.ProviderRetry.Limit(e.Event.ID, obs.Invocation, conversation, at, c.now(), resets[obs.Invocation])
			} else if obs.Invocation == o.ProviderRetry.LimitedInvocation && o.ProviderRetry.InFlight == "" && o.ProviderRetry.Manual == "" && obs.ProviderReset != nil && obs.ProviderReset.After(c.now()) {
				t := obs.ProviderReset.UTC()
				o.ProviderRetry.ProviderReset, o.ProviderRetry.NextEligibleAt = &t, &t
				o.ProviderRetry.Schedule = string(e.Event.ID)
			}
		case state.TurnEnded:
			if !limited[obs.Invocation] && o.ProviderRetry.Episode != "" {
				o.ProviderRetry.End(obs.Invocation)
			}
		}
	}
	syncRetry(o)
}

// Retry changes a durable provider-rest episode without clearing unrelated holds.
func (c *Controller) Retry(ctx context.Context, id state.OrderID, change retry.Change) (retry.Status, error) {
	if _, err := c.store.Order(ctx, id); err != nil {
		return retry.Status{}, err
	}
	switch change.Action {
	case "wait", "cancel", "retry-now", "restart-schedule":
	default:
		return retry.Status{}, fmt.Errorf("%w: choose wait, cancel, retry-now or restart-schedule", ErrValidation)
	}
	var out retry.Status
	err := c.update(ctx, func(r *record) error {
		fresh, err := remember(r, "retry:"+string(id), change.Operation, change)
		if err != nil {
			return err
		}
		o := orderState(r, id)
		if fresh {
			if o.ProviderRetry.Episode == "" || (o.ProviderRetry.InFlight != "" && (change.Action == "retry-now" || change.Action == "restart-schedule")) {
				return ErrHeld
			}
			o.ProviderRetry.Choose(change, c.now())
			syncRetry(o)
		}
		out = o.ProviderRetry.Status
		return nil
	}, id)
	return out, err
}

// PumpRetries publishes one deduplicated ordinary wake for each currently due schedule.
// Dispatch still reconciles local state and requests current admission.
func (c *Controller) PumpRetries(ctx context.Context, kitchen state.KitchenID) error {
	orders, err := c.store.Orders(ctx, kitchen)
	if err != nil {
		return err
	}
	ids := make([]state.OrderID, 0, len(orders))
	for _, order := range orders {
		ids = append(ids, order.ID)
	}
	return c.update(ctx, func(r *record) error {
		for _, order := range orders {
			p := orderState(r, order.ID).ProviderRetry
			if !p.Due(c.now()) {
				continue
			}
			if p.Conversation == "" {
				p.Conversation = order.Conversation
			}
			id := state.EventID(fmt.Sprintf("provider-retry:%x", sha256.Sum256([]byte(string(order.ID)+":"+p.Episode+":"+p.Schedule))))
			event := state.Event{ID: id, At: *p.NextEligibleAt, Wake: &state.Wake{
				Conversation: p.Conversation, Reason: "Continue the work in this conversation.", RetrySchedule: p.Schedule,
			}}
			if _, err := c.store.Append(ctx, order.ID, event); err != nil {
				return err
			}
		}
		return nil
	}, ids...)
}
