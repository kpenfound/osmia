package runtime

import (
	"errors"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// AuthorizeResend retains an unresolved attempt as history after an explicit owner choice.
// External reconciliation must first prove quiescence; original submission remains unknown.
func (r *Runtime) AuthorizeResend(order state.OrderID, attempt string, choice state.EventID) error {
	if attempt == "" || choice == "" {
		return errors.New("resend requires an explicit owner choice")
	}
	lock, err := localstate.TryOpen(r.options.Directory, "invocation:"+string(order))
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.update(order, func(record *Record) error {
		if record.Attempt.ID != attempt || record.Attempt.Submission.Acceptance != Unknown || record.Phase != Quiet || record.NativeSession == "" {
			return errors.New("reconcile native session, process cessation and side effects before resending")
		}
		for _, process := range record.Processes {
			if process.Kind != "lead" && process.Kind != "helper" {
				continue
			}
			presence := Inspect(process)
			if presence != Gone && presence != Reused {
				return errors.New("identified lead or helper may still be active")
			}
		}
		for _, stop := range record.Stops {
			if stop.Result.Stage != "confirmed" {
				return errors.New("stop outcome remains unresolved")
			}
		}
		record.Resends = append(record.Resends, ResendAuthorization{Attempt: attempt, Choice: choice})
		record.History = append(record.History, record.Attempt)
		record.Attempt = Attempt{}
		record.Begun = true
		return nil
	})
}
