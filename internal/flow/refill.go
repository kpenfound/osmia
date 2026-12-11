package flow

import (
	"context"
	"errors"
	"fmt"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// ActiveWorkgroups counts the workgroups with at least one member workstream
// that is unfinished now: in any state but delivered or gone. A member that
// leaves delivered for an earlier state counts again. A workgroup counts
// once, however many members it has.
func ActiveWorkgroups(r *store.Reader) (int, error) {
	members, err := r.ByKind(string(machine.Workstream))
	if err != nil {
		return 0, err
	}
	active := map[string]bool{}
	for _, m := range members {
		if m.State != string(machine.Delivered) && m.State != string(machine.Gone) {
			active[m.Workgroup] = true
		}
	}
	return len(active), nil
}

// NextRefill returns the queued design the service starts next by itself:
// the first ready item in queue order, when the factory is not paused and
// fewer than minimum workgroups are active. It returns "" when none is due.
// Proposals are skipped, and a ready item whose start is refused stays first:
// nothing behind it is due until it starts or leaves the queue.
func NextRefill(r *store.Reader, minimum int) (string, error) {
	if minimum <= 0 {
		return "", nil
	}
	paused, err := r.Setting(PausedSetting)
	if err != nil || paused == "true" {
		return "", err
	}
	active, err := ActiveWorkgroups(r)
	if err != nil || active >= minimum {
		return "", err
	}
	items, err := ReadQueue(r)
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.Status == string(machine.Ready) {
			return item.ID, nil
		}
	}
	return "", nil
}

// Refill starts the design NextRefill names, as the service and from its
// current brief revision, in the same transaction that reads the pause and
// counts the active workgroups. It returns the item it started or tried to
// start, and "" when none was due.
func (f *Factory) Refill(tx *store.Tx, minimum int) (string, error) {
	r := tx.Reader()
	item, err := NextRefill(r, minimum)
	if err != nil || item == "" {
		return item, err
	}
	brief, err := r.Document(item, briefPath, 0)
	if err != nil {
		return item, err
	}
	_, err = f.StartQueued(tx, item, brief.Revision, core.ServiceActor("queue"))
	return item, err
}

const queueBlockedDetail = "Refill starts nothing behind this design until it can start. Redesign, reordering and starting it by hand are in the queue view. This decision is withdrawn once the design starts, leaves the queue or can start."

// HoldQueue records that refill's start of item was refused. It reads
// current state and opens a queue-blocked decision for the owner only while
// item is still the first ready design in the queue and QueuedStartRefusal
// still refuses it. The decision names the design and the reason. An open
// one with the same reason is kept, and one with another reason is withdrawn
// and replaced.
func (f *Factory) HoldQueue(tx *store.Tx, item string) error {
	r := tx.Reader()
	first, err := firstReady(r)
	if err != nil || first.ID != item {
		return err
	}
	why, err := f.QueuedStartRefusal(r, item)
	if err != nil || why == "" {
		return err
	}
	question := holdQuestion(first, why)
	open, err := r.OpenDecisionsOn(item)
	if err != nil {
		return err
	}
	for _, d := range open {
		if d.Kind != string(machine.QueueBlocked) {
			continue
		}
		if d.Question == question {
			return nil
		}
		if err := f.Core.Withdraw(tx, d.ID, reasonChanged); err != nil {
			return err
		}
	}
	_, err = f.Core.Open(tx, core.Ask{Kind: machine.QueueBlocked, Subject: item, Question: question, Detail: queueBlockedDetail})
	return err
}

const (
	canStart      = "the design can start now"
	reasonChanged = "the reason the design cannot start changed"
)

func holdQuestion(item QueueItem, why string) string {
	return fmt.Sprintf("The queued design %q cannot start: %s", item.Title, why)
}

func firstReady(r *store.Reader) (QueueItem, error) {
	items, err := ReadQueue(r)
	if err != nil {
		return QueueItem{}, err
	}
	for _, it := range items {
		if it.Status == string(machine.Ready) {
			return it, nil
		}
	}
	return QueueItem{}, nil
}

// RefreshQueueHolds keeps the open queue-blocked decisions true to current
// state, whatever the minimum and the pause, when refill would not try their
// designs again. It withdraws a decision whose design is still queued and
// can start now. While the design is the first ready one and its start is
// refused for another reason than the decision gives, it withdraws the
// decision and opens one for the current reason. It reads first and writes
// only when a decision changes.
func (f *Factory) RefreshQueueHolds(ctx context.Context) error {
	var stale []staleHold
	err := f.Store.View(ctx, func(r *store.Reader) (err error) {
		stale, err = f.staleHolds(r)
		return err
	})
	if err != nil || len(stale) == 0 {
		return err
	}
	return f.Store.Update(ctx, func(tx *store.Tx) error {
		stale, err := f.staleHolds(tx.Reader())
		if err != nil {
			return err
		}
		for _, h := range stale {
			if err := f.Core.Withdraw(tx, h.decision, h.why); err != nil {
				return err
			}
			if err := f.HoldQueue(tx, h.item); err != nil {
				return err
			}
		}
		return nil
	})
}

type staleHold struct {
	decision, item, why string
}

func (f *Factory) staleHolds(r *store.Reader) ([]staleHold, error) {
	open, err := r.OpenDecisions()
	if err != nil {
		return nil, err
	}
	first, err := firstReady(r)
	if err != nil {
		return nil, err
	}
	var stale []staleHold
	for _, d := range open {
		if d.Kind != string(machine.QueueBlocked) {
			continue
		}
		s, err := r.Subject(d.Subject)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !waiting(s) {
			continue
		}
		why, err := f.QueuedStartRefusal(r, s.ID)
		if err != nil {
			return nil, err
		}
		switch {
		case why == "":
			stale = append(stale, staleHold{d.ID, s.ID, canStart})
		case s.ID == first.ID && d.Question != holdQuestion(first, why):
			stale = append(stale, staleHold{d.ID, s.ID, reasonChanged})
		}
	}
	return stale, nil
}
