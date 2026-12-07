package intake

import (
	"context"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

// ComparisonHoldSubject marks work whose landing requires explicit owner review.
const ComparisonHoldSubject = "comparison-owner-review"

// RecordComparisonHold binds a compared member to its owner review requirement.
func RecordComparisonHold(ctx context.Context, r *trace.Repository, stream config.WorkstreamID, comparison string, at time.Time) error {
	st, err := r.Workflow(stream, ComparisonHoldSubject)
	if err != nil {
		return err
	}
	if st.Value == comparison {
		return nil
	}
	if st.Value != "" {
		return trace.ErrConflict
	}
	_, err = r.Transact(ctx, trace.Transaction{ExpectedVersion: st.Version, Transition: trace.Transition{
		Header:  OwnerHeader(ComparisonHoldSubject, r.Project(), stream, ComparisonHoldSubject, at),
		Subject: ComparisonHoldSubject, To: comparison, Reason: "Both requires the owner's explicit review before landing, including on Jev projects",
	}})
	return err
}

// ComparedWorkstream reports the durable owner-review exception.
func ComparedWorkstream(r *trace.Repository, stream config.WorkstreamID) (bool, error) {
	st, err := r.Workflow(stream, ComparisonHoldSubject)
	return st.Value != "", err
}
