package fleet

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestTimingSettlesOnlyTheClaimedOffer(t *testing.T) {
	f := connected(t, nil)
	observed := make(chan sessiontiming.Observation, 2)
	run := func(ctx context.Context) chan ended {
		done := make(chan ended, 1)
		go func() {
			slot := f.Reserve("", false)
			defer slot.Release()
			result, err := slot.Run(ctx, turns.Request{
				Turn: store.Turn{ID: "t1", Attempt: 1}, Profile: config.Profile{Agent: agent.AgentCodex},
				Tools: []turns.Tool{{Name: "tool", Call: func(context.Context, json.RawMessage) (string, error) {
					return "private result", nil
				}}},
				Timing: func(o sessiontiming.Observation) { observed <- o },
			})
			done <- ended{result, err}
		}()
		return done
	}

	ctx, cancel := context.WithCancel(t.Context())
	previous := run(ctx)
	old := claim(t, f)
	cancel()
	if out := receive(t, previous); out.err != context.Canceled {
		t.Fatalf("cancelled placement returned %v", out.err)
	}
	lost := <-observed
	if lost.Placement != old.Turn || lost.Batch.Reason != sessiontiming.LostReport || lost.Batch.Missing != 0 {
		t.Fatalf("lost placement: %+v", lost)
	}

	next := run(t.Context())
	offer := claim(t, f)
	token, call := sessiontiming.NewID(), sessiontiming.NewID()
	report := agent.InvocationTiming{SchemaVersion: sessiontiming.Schema, ID: sessiontiming.NewID(), Backend: "codex", Placement: agent.TimingConfinedHost}
	report.Calls = []agent.CallTiming{{ID: call, Kind: agent.TimingMCPTool, Source: "rollout_bridge"}}
	outcome := Outcome{Reply: "kept", Timing: &sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, Reports: []sessiontiming.Report{
		{InvocationTiming: report, Forwarded: map[string]string{call: token}},
	}}}
	if offer.Turn == old.Turn || offer.TimingSchema != sessiontiming.Schema {
		t.Fatalf("replacement offer: %+v", offer)
	}
	if err := f.Finish("workshop", old.Turn, outcome); err == nil {
		t.Fatal("a late result credited the new placement")
	}
	if _, err := f.Tool(sessiontiming.Forward(t.Context(), token), "workshop", old.Turn, "tool", nil); err == nil {
		t.Fatal("a late tool request ran against the replacement placement")
	}
	if text, err := f.Tool(sessiontiming.Forward(t.Context(), token), "workshop", offer.Turn, "tool", nil); err != nil || text != "private result" {
		t.Fatalf("forwarded tool: %q, %v", text, err)
	}
	if err := f.Finish("workshop", offer.Turn, outcome); err != nil {
		t.Fatal(err)
	}
	if err := f.Finish("workshop", offer.Turn, outcome); err == nil {
		t.Fatal("a repeated result was accepted")
	}
	if out := receive(t, next); out.err != nil || out.result.Reply != "kept" {
		t.Fatalf("replacement result: %+v", out)
	}
	got := <-observed
	if got.Placement != offer.Turn || got.Client != "workshop" || got.Sandbox != "confined" ||
		len(got.Batch.Reports) != 1 || got.Batch.Reports[0].ID != report.ID || len(observed) != 0 {
		t.Fatalf("accepted timing: %+v", got)
	}
	measured := got.Batch.Reports[0]
	if measured.HandlerDurations[call] == nil || measured.Calls[0].Interval.Valid() || len(got.Unmatched) != 0 {
		t.Fatalf("forwarded handler did not augment exactly one partial call: %+v, unmatched %v", measured, got.Unmatched)
	}
	legacy := run(t.Context())
	legacyOffer := claim(t, f)
	if err := f.Finish("workshop", legacyOffer.Turn, Outcome{Reply: "legacy"}); err != nil {
		t.Fatal(err)
	}
	if out := receive(t, legacy); out.err != nil || out.result.Reply != "legacy" {
		t.Fatalf("legacy result: %+v", out)
	}
	if got := <-observed; got.Batch.Reason != sessiontiming.OldWorker || len(got.Batch.Reports) != 0 {
		t.Fatalf("legacy worker supplied timing measurements: %+v", got)
	}
}

func TestResultSizeLimitLeavesOrdinaryResultsIntact(t *testing.T) {
	one := 1
	base := Outcome{TokensInput: 105, Sessions: &one, Backend: "codex"}
	wire, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	base.Reply = strings.Repeat("r", MaxResult-len(wire))
	report := sessiontiming.Report{InvocationTiming: agent.InvocationTiming{
		SchemaVersion: sessiontiming.Schema, ID: sessiontiming.NewID(), Backend: "codex", Placement: agent.TimingSbx,
	}, ModelLosses: 1}
	out := base
	out.Timing = &sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, Reports: []sessiontiming.Report{report}}
	got := fitTiming(out)
	encoded, err := json.Marshal(got)
	if err != nil || len(encoded) != MaxResult || got.Timing != nil || got.Reply != base.Reply || got.usage() != base.usage() {
		t.Fatalf("an ordinary result at the limit changed, size %d, timing %v, error %v", len(encoded), got.Timing, err)
	}
	out.Reply = out.Reply[:len(out.Reply)-1000]
	for range 30 {
		out.Timing.Reports[0].Calls = append(out.Timing.Reports[0].Calls,
			agent.CallTiming{ID: sessiontiming.NewID(), Kind: agent.TimingModel, Source: "rollout_inference"})
	}
	got = fitTiming(out)
	if !fits(got) || got.Timing == nil || len(got.Timing.Reports) != 1 || got.Timing.Reason != sessiontiming.SizeLimit {
		t.Fatalf("bounded payload lost its timing summary: %+v", got.Timing)
	}
	kept := got.Timing.Reports[0]
	if kept.ModelLosses <= 1 || kept.ModelLosses+len(kept.Calls) != 31 {
		t.Fatalf("retained calls and losses do not reconcile: %+v", kept)
	}
}
