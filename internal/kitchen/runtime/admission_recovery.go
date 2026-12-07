package runtime

import (
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// RecoverAdmission proves no backend call crossed a retained admission intent.
// Invocation ownership prevents cancelling a live authorization; the proof survives a lost server acknowledgement.
func (r *Runtime) RecoverAdmission(order state.OrderID) error {
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.update(order, func(record *Record) error {
		if record.Order == "" {
			return state.ErrNotFound
		}
		if record.Admission == "" {
			return nil
		}
		record.UnsubmittedAdmission = &Attempt{ID: record.Admission, At: time.Now().UTC(), Submission: Submission{Acceptance: NotStarted, Evidence: "Durable admission intent did not cross the local backend invocation boundary"}}
		record.Admission = ""
		return nil
	})
}
