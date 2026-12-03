package execution_test

import (
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/recordspans"
	"github.com/kpenfound/osmia/internal/telemetry"
	"github.com/kpenfound/osmia/internal/trace"
)

func init() {
	execution.SpanObserver = func(sink *telemetry.Sink) func(trace.CommitDetail) {
		return recordspans.Recorder{Sink: sink}.Observe
	}
}
