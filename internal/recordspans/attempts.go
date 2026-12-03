package recordspans

import (
	"strconv"

	"github.com/kpenfound/osmia/internal/telemetry"
	"github.com/kpenfound/osmia/internal/trace"
)

// What superseded a retried failure, the values of the superseded-by attribute
// of a turn attempt span: an attempt on another profile, or a further attempt
// on the same one.
const (
	SupersededByFallback = "fallback"
	SupersededByRetry    = "retry"
)

func (r Recorder) attempts(d trace.CommitDetail, turn trace.FinishedTurn) {
	for i := 0; i+1 < len(turn.Attempts); i++ {
		r.attempt(d, turn, turn.Attempts[i], turn.Attempts[i+1])
	}
}

func (r Recorder) attempt(d trace.CommitDetail, turn trace.FinishedTurn, a, next trace.TurnAttempt) {
	if a.Result == nil || next.Reason == trace.ResumeRejectedReason {
		return
	}
	w, res := d.Workstream, *a.Result
	outcome, cause := TurnOutcome(trace.TurnResponse{Result: res, Failure: a.Failure, FailureClass: a.FailureClass})
	if outcome != TurnFailed {
		return
	}
	superseded := SupersededByRetry
	if next.Profile.Name != a.Profile.Name {
		superseded = SupersededByFallback
	}
	attrs := []telemetry.Attr{
		telemetry.GenAIAgentID(turn.Response.AgentID),
		telemetry.Role(turn.Role), telemetry.Backend(a.Profile.Backend), telemetry.Model(a.Profile.Model), telemetry.Profile(a.Profile.Name),
		telemetry.Project(d.Project), telemetry.Workstream(w), telemetry.Record(turn.Response.ID),
		telemetry.Outcome(outcome), telemetry.CostKnown(res.Usage.CostKnown),
		telemetry.Attempt(a.Number), telemetry.SupersededBy(superseded),
	}
	if unit := turn.Request.Unit; unit != "" {
		attrs = append(attrs, telemetry.Unit(unit))
	}
	if cause != "" {
		attrs = append(attrs, telemetry.Cause(cause))
	}
	if res.Usage.CostKnown {
		attrs = append(attrs, telemetry.CostUSD(res.Usage.CostUSD))
	}
	r.Sink.Emit(telemetry.Span{
		Name: telemetry.SpanName("turn", "attempt"), Trace: telemetry.WorkstreamTrace(w),
		ID:     telemetry.WorkstreamSpan(w, "turn-attempt", turn.Response.ID, strconv.Itoa(turn.Response.Revision), strconv.Itoa(a.Number)),
		Parent: telemetry.WorkstreamRoot(w), Start: res.StartedAt, End: res.StartedAt.Add(res.Duration),
		Attrs: attrs, Failed: true,
	})
}
