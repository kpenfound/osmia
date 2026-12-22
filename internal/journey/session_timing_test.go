package journey

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestMergedUnitSessionTimingSurvivesFallbackLocallyAndOnAWorker(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker=%t", remote), func(t *testing.T) {
			collector := receiveTiming(t, nil)
			f := newFactory(t, func(c *config.Config) {
				c.Telemetry.Endpoint = collector.endpoint
				c.Profiles["default"] = config.Profile{Agent: "codex", Model: "primary", Fallback: "backup"}
				c.Profiles["backup"] = config.Profile{Agent: "codex", Model: "backup"}
				if remote {
					none := 0
					c.Capacity.LocalSlots = &none
				}
			})
			f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
			original := f.agents.scripts["implement"]
			first, rejected, second := sessiontiming.NewID(), sessiontiming.NewID(), sessiontiming.NewID()
			modelCall, toolCall := sessiontiming.NewID(), sessiontiming.NewID()
			start := time.Now().UTC().Add(-20 * time.Second).Truncate(time.Millisecond)
			f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
				if !strings.HasSuffix(req.Turn.Thread, "/resume") {
					return original(t, req)
				}
				if req.Timing == nil {
					t.Error("implement did not receive a timing callback")
					return original(t, req)
				}
				batch := sessiontiming.Batch{SchemaVersion: sessiontiming.Schema}
				ids := []string{second}
				if req.Profile.Model == "primary" {
					ids = []string{first, rejected}
					batch.NotRun = 1
				}
				for _, id := range ids {
					r := fixtureTiming(start, id)
					switch id {
					case first:
						r.Outcome = agent.TimingFailed
						r.Calls = []agent.CallTiming{
							{ID: modelCall, Kind: agent.TimingModel, Source: "rollout_inference",
								Interval: agent.TimingInterval{StartedAt: start.Add(time.Second), EndedAt: start.Add(2500 * time.Millisecond)}},
							{ID: toolCall, Kind: agent.TimingMCPTool, Source: "app_server_duration", ReportedDurationMS: timingNumber(25)},
						}
					case rejected:
						r.SessionEvidence.Clock = "private payload"
						r.SessionEvidence.MaxDurationInflationMS = nil
						r.Calls = []agent.CallTiming{{ID: sessiontiming.NewID(), Kind: agent.TimingNativeTool,
							Source: "rollout_runtime", Interval: agent.TimingInterval{StartedAt: start.Add(3 * time.Second), EndedAt: start.Add(4 * time.Second)}}}
					case second:
						r.Session.EndedAt = start
						r.SessionCoverage.Level = agent.TimingComplete
						r.SessionEvidence = agent.SessionTimingEvidence{Quality: agent.TimingDirect, Clock: "execution_utc", ResolutionNS: 1,
							Start: &agent.TimingBoundaryEvidence{Source: "exec_event", Provenance: "observed"},
							End:   &agent.TimingBoundaryEvidence{Source: "process_exit_event", Provenance: "observed"},
						}
					}
					batch.Reports = append(batch.Reports, sessiontiming.Report{InvocationTiming: r})
				}
				req.Timing(sessiontiming.Observation{Placement: req.Placement, Client: "local", Backend: "codex", Sandbox: "sbx", Batch: batch})
				if req.Profile.Model == "primary" {
					return "", &turns.Limited{Why: "offline provider limit"}
				}
				return original(t, req)
			})
			client := "local"
			if remote {
				client = "workshop"
				bin := filepath.Dir(agenttest.Sbx(t, "PWD"))
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				f.startWorker(1, "sbx", nil)
			}
			group, ws := f.handIn("record invocations")
			f.answer(f.card("ratify"), "ratify", "")
			f.card("deliver")
			firstSpan := f.timingSpans(collector, "session-timing", map[string]string{
				"invocation": first, "session_coverage": "partial", "quality": "bounded_estimate", "timing_bounds": "interval",
				"timing_schema": "1", "timing_version": "2", "workgroup": group, "workstream": ws, "client": client, "sandbox": "sbx",
				"type": "implement", "role": "builder", "outcome": "failed", "max_duration_inflation_ms": "28",
				"reported_model_calls": "1", "bounded_model_calls": "1", "reported_tool_calls": "1", "bounded_tool_calls": "0",
			}, 1)[0]
			unit := firstSpan.fields()["subject"]
			f.timingSpans(collector, "transition", map[string]string{"workstream": ws, "subject": unit, "to": "merged"}, 1)
			if firstSpan.StartTimeUnixNano != timingNS(start) || firstSpan.EndTimeUnixNano != timingNS(start.Add(12*time.Second)) {
				t.Fatalf("estimate changed at export: %+v", firstSpan)
			}
			failed := f.timingSpans(collector, "session-timing", map[string]string{
				"invocation": rejected, "quality": "unknown", "session_coverage": "unknown", "timing_bounds": "unknown",
				"observed_start_unix_nano": timingNS(start), "observed_end_unix_nano": timingNS(start.Add(12 * time.Second)),
			}, 1)[0]
			if failed.StartTimeUnixNano != failed.EndTimeUnixNano || failed.fields()["clock"] != "" {
				t.Fatalf("rejected bounds or private clock escaped: %+v", failed)
			}
			zero := f.timingSpans(collector, "session-timing", map[string]string{
				"invocation": second, "quality": "direct", "timing_bounds": "interval", "turn": firstSpan.fields()["turn"],
			}, 1)[0]
			if zero.StartTimeUnixNano != timingNS(start) || zero.EndTimeUnixNano != timingNS(start) ||
				zero.fields()["placement"] == firstSpan.fields()["placement"] || failed.fields()["placement"] != firstSpan.fields()["placement"] {
				t.Fatalf("run or placement correlation failed: %+v %+v %+v", firstSpan, failed, zero)
			}
			f.timingSpans(collector, "session-timing", map[string]string{
				"placement": firstSpan.fields()["placement"], "reported_invocations": "2", "not_run_invocations": "1",
			}, 1)
			model := f.timingSpans(collector, "session-call", map[string]string{
				"invocation": first, "call": modelCall, "call_kind": "model_request", "call_source": "rollout_inference", "timing_bounds": "interval",
			}, 1)[0]
			if model.StartTimeUnixNano != timingNS(start.Add(time.Second)) || model.EndTimeUnixNano != timingNS(start.Add(2500*time.Millisecond)) {
				t.Fatalf("model request moved on the clock: %+v", model)
			}
			f.timingSpans(collector, "session-call", map[string]string{
				"invocation": first, "call": toolCall, "call_kind": "mcp_tool", "reported_duration_ms": "25", "timing_bounds": "unknown",
			}, 1)
			f.timingSpans(collector, "session-call", map[string]string{
				"invocation": rejected, "call_kind": "native_tool", "timing_bounds": "interval",
			}, 1)
			for _, row := range f.telemetryHistory(ws, "session-timing") {
				if strings.Contains(string(row.Body), "private payload") {
					t.Fatal("the unrecognized clock was stored")
				}
				if row.Subject == unit && strings.Contains(string(row.Body), first) && historySpanID(row.Seq) != firstSpan.SpanID {
					t.Fatalf("unexpected span identity for row: %+v", row)
				}
			}
		})
	}
}

func TestSessionTimingSurvivesCancellationWithoutATurnSpan(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = collector.endpoint
		c.Profiles["default"] = config.Profile{Agent: "codex"}
	})
	id := sessiontiming.NewID()
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		report := fixtureTiming(time.Now().UTC().Add(-20*time.Second).Truncate(time.Millisecond), id)
		report.Outcome = agent.TimingCancelled
		req.Timing(sessiontiming.Observation{Placement: req.Placement, Client: "local", Backend: "codex", Sandbox: "sbx",
			Batch: sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, Reports: []sessiontiming.Report{{InvocationTiming: report}}},
		})
		err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
			turn, err := tx.Reader().Turn(req.Turn.ID)
			if err != nil {
				return err
			}
			turn.State = store.TurnCancelled
			return tx.SaveTurn(turn, store.TurnRunning)
		})
		if err != nil {
			t.Error(err)
		}
		return "", fmt.Errorf("the invocation was interrupted without a result file")
	})
	ws := f.handInDirect("cancelled timing")
	run := f.timingSpans(collector, "session-timing", map[string]string{
		"invocation": id, "outcome": "cancelled", "timing_bounds": "interval", "workstream": ws,
	}, 1)[0]
	for _, row := range f.telemetryHistory(ws, "turn") {
		if strings.Contains(string(row.Body), run.fields()["turn"]) {
			t.Fatalf("a cancelled turn supplied a final turn row: %+v", row)
		}
	}
}

func TestWorkerTimingSurvivesAFailedViewReturn(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = collector.endpoint
		c.Sandbox.Provider = config.SandboxNone
		c.Capacity.LocalSlots = new(int)
		c.Budget.Retries = 0
		c.Profiles["default"] = config.Profile{Agent: "codex", Fallback: "backup"}
		c.Profiles["backup"] = config.Profile{Agent: "codex"}
	})
	id := sessiontiming.NewID()
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		report := fixtureTiming(time.Now().UTC().Add(-20*time.Second).Truncate(time.Millisecond), id)
		report.Placement = agent.TimingHost
		req.Timing(sessiontiming.Observation{Placement: req.Placement, Backend: "codex", Sandbox: "none",
			Batch: sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, Reports: []sessiontiming.Report{{InvocationTiming: report}}},
		})
		if err := os.Symlink("../outside", filepath.Join(req.View, "bad")); err != nil {
			return "", err
		}
		return "", &turns.Limited{Why: "quota"}
	})
	f.startWorker(1, "none", nil)
	ws := f.handInDirect("failed view timing")
	f.eventually("the failed view return to block the unit", func(b server.Board) bool {
		for _, decision := range b.Decisions {
			if decision.Kind == "work-stuck" && strings.Contains(decision.Detail, "return the view") {
				return true
			}
		}
		return false
	})
	f.timingSpans(collector, "session-timing", map[string]string{
		"invocation": id, "client": "workshop", "workstream": ws, "timing_bounds": "interval",
	}, 1)
	if len(f.agents.turnsOf("implement")) != 1 {
		t.Fatal("timing changed the failed view's fallback behavior")
	}
}

func fixtureTiming(start time.Time, id string) agent.InvocationTiming {
	return agent.InvocationTiming{SchemaVersion: sessiontiming.Schema, ID: id, Backend: "codex", Placement: agent.TimingSbx,
		Version: "0.162.1", Outcome: agent.TimingSucceeded,
		Session:         agent.TimingInterval{StartedAt: start, EndedAt: start.Add(12 * time.Second)},
		SessionCoverage: agent.TimingCoverage{Level: agent.TimingPartial},
		ModelCoverage:   agent.TimingCoverage{Level: agent.TimingPartial},
		ToolCoverage:    agent.TimingCoverage{Level: agent.TimingPartial},
		SessionEvidence: agent.SessionTimingEvidence{Quality: agent.TimingBounded, Clock: "execution_utc", ResolutionMS: 1,
			Start:                  &agent.TimingBoundaryEvidence{Source: "spawn_bracket", Provenance: "estimated", MaxEarlyMS: timingNumber(12)},
			End:                    &agent.TimingBoundaryEvidence{Source: "child_exit_bracket", Provenance: "estimated", MaxLateMS: timingNumber(16)},
			MaxDurationInflationMS: timingNumber(28), MaxDurationOmissionMS: timingNumber(0),
		},
	}
}

func timingNumber(n int64) *int64 { return &n }

func timingNS(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }
