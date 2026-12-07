package codex_test

import (
	"context"
	"testing"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

func TestCodexRecoversBufferedOutputWithoutNewInvocation(t *testing.T) {
	f := setup(t, "")
	result, err := f.backend.Start(context.Background(), f.launch, f.events.observe)
	if err != nil || result.Acceptance != kr.Accepted {
		t.Fatalf("start: %+v %v", result, err)
	}
	f.finish(t)
	before := len(readInvocations(t, f.launch.Environment.Home))
	record := kr.Record{NativeSession: result.NativeSession, Workspace: workspace.Record{Directory: f.launch.Directory}, Attempt: kr.Attempt{ID: "retained-attempt", Submission: kr.Submission{Acceptance: kr.Unknown, Process: result.Process}}}
	var observations []kr.Observation
	observer := func(o kr.Observation) error { observations = append(observations, o); return nil }
	recovered, phase, err := f.backend.Recover(context.Background(), record, observer)
	if err != nil || recovered.Acceptance != kr.Accepted || phase != kr.Quiet || recovered.NativeSession != result.NativeSession || !hasKind(observations, kr.Narration) {
		t.Fatalf("retained output not recovered: %+v %s %v %+v", recovered, phase, err, observations)
	}
	if len(readInvocations(t, f.launch.Environment.Home)) != before {
		t.Fatal("recovery launched another CLI")
	}
	for _, o := range observations {
		record.Events = append(record.Events, kr.Event{Attempt: record.Attempt.ID, Observation: o})
	}
	_, _, err = f.backend.Recover(context.Background(), record, func(kr.Observation) error { t.Fatal("retained output duplicated an observation"); return nil })
	if err != nil {
		t.Fatal(err)
	}
}
