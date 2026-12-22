package scheduler

import (
	"context"
	"errors"

	"github.com/kpenfound/osmia/internal/store"
)

func (s *Scheduler) recordWaits(ctx context.Context, observed []store.Timing, outcome string) {
	next := make(map[string]store.Timing)
	var ended []store.Timing
	for _, observation := range observed {
		id, cause := observation.Turn, observation.Fields["cause"]
		wait, waiting := s.waits[id]
		delete(s.waits, id)
		switch {
		case cause == "":
			if waiting {
				wait.End = observation.End
				wait.Fields["outcome"] = "dispatched"
				ended = append(ended, wait)
			}
			continue
		case waiting && cause == wait.Fields["cause"]:
			wait.End = observation.End
		default:
			if waiting {
				wait.Coverage = store.TimingPartial
				wait.Fields["outcome"] = "cause-changed"
				ended = append(ended, wait)
			}
			wait = observation
		}
		next[id] = wait
	}
	for _, wait := range s.waits {
		wait.Coverage = store.TimingPartial
		wait.Fields["outcome"] = outcome
		ended = append(ended, wait)
	}
	s.waits = next
	if len(ended) == 0 {
		return
	}
	if err := s.Store.Update(ctx, func(tx *store.Tx) error {
		for _, wait := range ended {
			turn, err := tx.Reader().Turn(wait.Turn)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if turn.State == store.TurnCancelled && wait.Fields["outcome"] == "ineligible" {
				wait.Fields["outcome"] = "cancelled"
			}
			if err := tx.AppendTiming(wait); err != nil {
				return err
			}
		}
		return nil
	}); err != nil && ctx.Err() == nil {
		s.Log.Error("scheduler wait timing could not be stored", "error", err.Error())
	}
}
