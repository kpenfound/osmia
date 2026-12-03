package service

import (
	"time"

	"github.com/kpenfound/osmia/internal/passgate"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) changes() uint64 {
	return trace.Changes() + s.store.Generation() + s.controlChanges.Load()
}

func (s *Service) noteChange() { s.controlChanges.Add(1) }

func (s *Service) scanGate(settle func() time.Duration) *passgate.Gate {
	return &passgate.Gate{Changes: s.changes, Idle: s.options.Reconciliation.Idle, Settle: settle, Now: s.now}
}

func (s *Service) capacityChanged() {
	s.noteChange()
	s.hub.Publish(Event{Kind: EventCapacity})
}
