package scheduler

import (
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/reconcile"
	"github.com/kpenfound/osmia/internal/trace"
)

// ObservedOperation carries the owning reconciler's policy and live hold facts.
type ObservedOperation struct {
	Record  trace.OperationRecord
	Bounded bool
	Limit   reconcile.GiveUpLimit
	Held    HoldCause
	Active  bool
}

// WorkObservation is a complete read of legitimate work and waits.
// Callers must resolve HeldByOther and include all owning projects before
// declaring Complete. Capacity and reservations come from the live scheduler.
type WorkObservation struct {
	Complete   bool
	Paused     bool
	Owner      bool
	Dependency bool
	External   bool
	Capacity   bool
	Reserved   bool
	Threads    []trace.Thread
	Operations []ObservedOperation
}

// WorkAssessment distinguishes an explained wait from an unexplained complete scan.
// Unexplained requires separate stall confirmation and never authorizes execution.
type WorkAssessment struct {
	admission.Assessment
	Unexplained bool
}

// AssessWork reads existing scheduling and reconciliation authority.
func AssessWork(observed WorkObservation, now time.Time) WorkAssessment {
	pending := func(why string, next time.Time) WorkAssessment {
		return WorkAssessment{Assessment: admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: why, NextObservation: next}.Normalize(now)}
	}
	if !observed.Complete {
		return WorkAssessment{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "incomplete work observation"}.Normalize(now)}
	}
	for _, wait := range []struct {
		set bool
		why string
	}{
		{observed.Paused, "pause"}, {observed.Owner, "owner attention"}, {observed.Dependency, "dependency wait"},
		{observed.External, "external wait"}, {observed.Capacity, "capacity wait"}, {observed.Reserved, "reservation wait"},
	} {
		if wait.set {
			return pending(wait.why, time.Time{})
		}
	}
	for _, t := range observed.Threads {
		for _, q := range t.Turns {
			if q.CompletedAt.IsZero() {
				return pending("running, queued or recoverable turn", time.Time{})
			}
		}
	}
	for _, op := range observed.Operations {
		if op.Held == HeldByOther {
			return WorkAssessment{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "operation hold authority is unresolved"}.Normalize(now)}
		}
		if op.Held != NotHeld {
			return pending(string(op.Held), time.Time{})
		}
		state := reconcile.AssessOperation(op.Record, now, op.Bounded, op.Limit)
		if op.Active {
			return pending("active operation", time.Time{})
		}
		if state.State != "completed" {
			return pending("operation "+state.State, state.NextObservation)
		}
	}
	return WorkAssessment{Assessment: admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "no legitimate work or wait observed"}.Normalize(now), Unexplained: true}
}
