package claude_test

import (
	"context"
	"path/filepath"
	"testing"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

func TestClaudeRecoversBufferedAcknowledgementAndTranscript(t *testing.T) {
	b, l, c := launch(t, fixtureConfig{Cost: 1.25}, "")
	result, err := b.Start(context.Background(), l, c.observe)
	cleanup(t, b, result)
	if err != nil || result.Acceptance != kr.Accepted {
		t.Fatalf("start: %+v %v", result, err)
	}
	c.wait(t, kr.ProcessExited)
	before := read(t, filepath.Join(l.Environment.Home, "lead.json"))
	record := kr.Record{NativeSession: result.NativeSession, Workspace: workspace.Record{Directory: l.Directory}, Attempt: kr.Attempt{ID: "retained-attempt", Submission: kr.Submission{Acceptance: kr.Unknown, Process: result.Process}}}
	var observations []kr.Observation
	recovered, phase, err := b.Recover(context.Background(), record, func(o kr.Observation) error { observations = append(observations, o); return nil })
	if err != nil || recovered.Acceptance != kr.Accepted || phase != kr.Quiet || recovered.NativeSession != result.NativeSession {
		t.Fatalf("retained acknowledgement not recovered: %+v %s %v", recovered, phase, err)
	}
	text, ended, unavailable := false, false, false
	for _, o := range observations {
		if o.Kind == kr.Narration && o.Text == "Here is the observed answer." {
			text = true
		}
		if o.Kind == state.TurnEnded {
			ended = true
		}
		if o.Cost != nil && o.Cost.Coverage == state.Unavailable {
			unavailable = true
		}
		record.Events = append(record.Events, kr.Event{Attempt: record.Attempt.ID, Observation: o})
	}
	if !text || !ended || !unavailable || read(t, filepath.Join(l.Environment.Home, "lead.json")) != before {
		t.Fatal("recovery lost transcript, invented cost coverage or launched new work")
	}
	_, _, err = b.Recover(context.Background(), record, func(kr.Observation) error { t.Fatal("retained output duplicated an observation"); return nil })
	if err != nil {
		t.Fatal(err)
	}
}
