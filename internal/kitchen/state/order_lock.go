package state

import (
	"context"
	"errors"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
)

// ErrLocalUnavailable requires cleanup repair or an explicit linked order.
var ErrLocalUnavailable = errors.New("local workspace is unavailable or removal has begun; inspect cleanup or create a linked order")

// LockedOrder serializes event acceptance with irreversible workspace removal.
type LockedOrder struct {
	store *Store
	ctx   context.Context
	order OrderID
}

// WithOrder excludes every event writer, including other server processes.
// Callbacks use LockedOrder.Append rather than Store.Append.
func (s *Store) WithOrder(ctx context.Context, order OrderID, action func(*LockedOrder) error) error {
	f, err := localstate.Open(s.directory, string(order))
	if err != nil {
		return err
	}
	defer f.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := s.Order(ctx, order); err != nil {
		return err
	}
	return action(&LockedOrder{store: s, ctx: ctx, order: order})
}

// Entries returns current acceptance order while the interlock is held.
func (l *LockedOrder) Entries() ([]Entry, error) {
	return l.store.Entries(l.ctx, l.order, 0)
}

// Append accepts an event while retaining the removal interlock.
func (l *LockedOrder) Append(event Event) (Entry, error) {
	entries, err := l.Entries()
	if err != nil {
		return Entry{}, err
	}
	for _, e := range entries {
		if e.Event.ID == event.ID {
			return l.store.append(l.ctx, l.order, event)
		}
	}
	if event.Wake != nil || (event.Message != nil && event.Message.Author == Owner) {
		unavailable := false
		lost := false
		for _, e := range entries {
			if r := e.Event.Retention; r != nil {
				if r.Kind == "removal-intent" || r.Kind == "removed" || r.Kind == "cleanup-interrupted" {
					unavailable = true
				}
				if r.Kind == "local-state" {
					lost = r.LocalState == "unavailable"
				}
			}
		}
		if unavailable || lost {
			return Entry{}, ErrLocalUnavailable
		}
	}
	return l.store.append(l.ctx, l.order, event)
}
