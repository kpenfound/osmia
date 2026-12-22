package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPreparedCodexTimingPreservesGrantsAndSurvivesCancellation(t *testing.T) {
	for _, writable := range []bool{false, true} {
		name, role, mode := "review-unit", "reviewer", ":ro"
		if writable {
			name, role, mode = "implement", "builder", ""
		}
		t.Run(role, func(t *testing.T) {
			h := newHost(t, "codex", agenttest.Turn{End: agenttest.TurnNeverEnds})
			req := h.request("codex", turns.Type{Name: name, Role: role, Writable: writable})
			req.Placement = sessiontiming.NewID()
			reported := make(chan sessiontiming.Observation, 1)
			req.Timing = func(o sessiontiming.Observation) { reported <- o }
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := h.runner.Run(ctx, req)
				done <- err
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				record := h.cli.Record(t)
				if record.Starts != 0 && slices.Contains(record.Sessions[0].Methods, "turn/start") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("scripted Codex did not start: %+v", record)
				}
				time.Sleep(time.Millisecond)
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled run: %v", err)
				}
			case <-time.After(25 * time.Second):
				t.Fatal("Codex runner did not stop after cancellation")
			}
			select {
			case observation := <-reported:
				if observation.Placement != req.Placement || observation.Sandbox != "sbx" || len(observation.Batch.Reports) != 1 {
					t.Fatalf("cancelled report: %+v", observation)
				}
				report := observation.Batch.Reports[0]
				if report.Outcome != agent.TimingCancelled || !sessiontiming.Opaque(report.ID) || report.ValidateSession() {
					t.Fatalf("the script's unqualified invocation: %+v", report)
				}
			default:
				t.Fatal("the interrupted session returned without a timing report")
			}
			create := h.recorded(t, "sbx-create.txt")
			session := filepath.Join(h.runner.Directory, "turn-1-1")
			if !slices.Contains(create, session+":ro") || !slices.Contains(create, h.view+mode) {
				t.Fatalf("timing changed the prepared grants: %v", create)
			}
			if _, err := os.Stat(filepath.Join(session, "result.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("this run should have no result.json: %v", err)
			}
			if _, err := os.Stat(filepath.Join(h.bin, "sbx-rm.txt")); err != nil {
				t.Fatalf("the sandbox was not removed: %v", err)
			}
			for _, root := range []string{h.view, session} {
				if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
					if err == nil && (entry.Name() == "manifest.json" || entry.Name() == "events.jsonl") {
						t.Errorf("rollout diagnostics reached a granted mount: %s", path)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestManagedMCPAddsOnlyOneUnpositionedHandlerDuration(t *testing.T) {
	h := &handlerTiming{}
	tool := turns.Tool{Call: func(_ context.Context, raw json.RawMessage) (string, error) {
		if string(raw) != `"private input"` {
			t.Fatalf("the handler received %s", raw)
		}
		return "private result", nil
	}}
	call := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"codex_bridge_mcp_call_id": "bridge-id"}}}
	if text, err := h.call(t.Context(), tool, json.RawMessage(`"private input"`), call); err != nil || text != "private result" {
		t.Fatalf("managed result = %q, %v", text, err)
	}
	id, invocation := sessiontiming.NewID(), sessiontiming.NewID()
	timing := agent.InvocationTiming{ID: invocation, Placement: agent.TimingSbx, Calls: []agent.CallTiming{{
		ID: id, Kind: agent.TimingMCPTool, Source: "rollout_bridge", MCPCorrelation: agent.MCPBridgeCorrelation(invocation, "bridge-id"),
	}}}
	report, unmatched := h.reconcile(timing)
	if len(report.Calls) != 1 || report.Calls[0].Interval.Valid() || report.HandlerDurations[id] == nil || len(unmatched) != 0 {
		t.Fatalf("matched managed observation: %+v, unmatched %v", report, unmatched)
	}
}
