package reconcile

import (
	"time"

	"github.com/kpenfound/osmia/internal/trace"
)

// OperationAssessment reads scheduling and failure authority without aging out work.
type OperationAssessment struct {
	State           string
	Status          OperationStatus
	NextObservation time.Time
}

// AssessOperation distinguishes pending work, backoff, recorded effects and
// existing terminal-failure handling. Only bounded adapters have a give-up limit.
func AssessOperation(record trace.OperationRecord, now time.Time, bounded bool, limit GiveUpLimit) OperationAssessment {
	out := OperationAssessment{State: "pending", Status: StatusOf(record)}
	switch {
	case record.Acknowledged:
		out.State = "completed"
	case record.Result != nil:
		out.State = "settling"
	case now.Before(record.RetryAt):
		out.State, out.NextObservation = "backoff", record.RetryAt
	case bounded && limit.Reached(out.Status, now):
		out.State = "terminal_handling"
	}
	return out
}
