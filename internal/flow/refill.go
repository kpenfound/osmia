package flow

import (
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// ActiveWorkgroups counts the workgroups with at least one member workstream
// that has not reached delivered. A workgroup counts once, however many
// members it has.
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
