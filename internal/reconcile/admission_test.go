package reconcile

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
)

func TestAdmissionDeferralDoesNotConsumeOperationFailureAllowance(t *testing.T) {
	for _, during := range []string{"inspection", "apply"} {
		t.Run(during, func(t *testing.T) {
			f := setup(t, coreadapter.RunnerBoundary)
			next := f.clock.Now().Add(time.Minute)
			blocked := &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "authority unavailable", NextObservation: next}}
			if during == "inspection" {
				f.system.inspectErr = blocked
			} else {
				f.system.applyErr = blocked
			}
			must(t, f.controller(t).Pass(context.Background()))
			record := f.record(t)
			last := record.History[len(record.History)-1]
			if last.Kind != "defer" || record.Claim != nil || record.Acknowledged || !record.RetryAt.Equal(next) || StatusOf(record).Failures != 0 || ConsecutiveFailures(record) != 0 {
				t.Fatalf("deferral spent failure allowance: %+v", record)
			}
			f.reopen(t)
			must(t, f.controller(t).Pass(context.Background()))
			if got := len(f.record(t).History); got != len(record.History) {
				t.Fatalf("observation ran before due: %d", got)
			}
			f.clock.Advance(time.Minute)
			f.system.inspectErr, f.system.applyErr = nil, nil
			must(t, f.controller(t).Pass(context.Background()))
			f.completed(t)
			if StatusOf(f.record(t)).Failures != 0 {
				t.Fatal("deferral became a failure after restart")
			}
		})
	}
}
