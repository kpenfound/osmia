package sessiontiming

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
)

func TestSchemaOneUsesAgentcoreQualificationOnTheWire(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	for _, test := range []struct {
		name    string
		elapsed int64
		a, b    int64
		clock   string
		want    bool
	}{
		{"common", 12000, 12, 16, "execution_utc", true},
		{"clipped_later", 10000, 4, 6, "execution_utc", true},
		{"relative_limit", 1010, 4, 6, "execution_utc", true},
		{"relative_limit_exceeded", 1009, 4, 6, "execution_utc", false},
		{"absolute_limit", 10100, 50, 50, "execution_utc", true},
		{"absolute_limit_exceeded", 60101, 50, 51, "execution_utc", false},
		{"missing_clock", 10000, 4, 6, "", false},
		{"inward", 10000, -1, 2, "execution_utc", false},
		{"coincident_estimate", 0, 0, 0, "execution_utc", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			inflation, omission := test.a+test.b, int64(0)
			report := agent.InvocationTiming{SchemaVersion: Schema, ID: NewID(), Backend: agent.AgentCodex, Placement: agent.TimingSbx,
				Session:         agent.TimingInterval{StartedAt: start, EndedAt: start.Add(time.Duration(test.elapsed) * time.Millisecond)},
				SessionCoverage: agent.TimingCoverage{Level: agent.TimingPartial},
				SessionEvidence: agent.SessionTimingEvidence{Quality: agent.TimingBounded, Clock: test.clock, ResolutionMS: 1,
					Start:                  &agent.TimingBoundaryEvidence{Source: "spawn_bracket", Provenance: "estimated", MaxEarlyMS: &test.a},
					End:                    &agent.TimingBoundaryEvidence{Source: "child_exit_bracket", Provenance: "estimated", MaxLateMS: &test.b},
					MaxDurationInflationMS: &inflation, MaxDurationOmissionMS: &omission,
				}}
			if report.ValidateSession() != test.want {
				t.Fatal("fixture disagrees with agentcore")
			}
			b, err := json.Marshal(Batch{SchemaVersion: Schema, Reports: []Report{{InvocationTiming: report}}})
			if err != nil {
				t.Fatal(err)
			}
			var wire Batch
			if err := json.Unmarshal(b, &wire); err != nil {
				t.Fatal(err)
			}
			got := CleanBatch(wire, agent.AgentCodex, "sbx")
			if len(got.Reports) != 1 || got.Reports[0].ValidateSession() != test.want || got.Reports[0].Session != report.Session {
				t.Fatalf("wire and validation changed the enclosure: %+v", got)
			}
		})
	}
}

func TestTimingDecodeKeepsSiblingsAndIndependentCallEdges(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC().Format(time.RFC3339Nano)
	wire := fmt.Sprintf(`{"schema_version":1,"reports":[
		{"schema_version":1,"id":"bad provider payload"},
		{"schema_version":1,"id":%q,"backend":"codex","placement":"sbx",
		 "session":{"started_at":%q,"ended_at":"bad boundary"},
		 "calls":[
		  {"id":%q,"kind":"model_request","source":"rollout_inference","interval":{"started_at":%q,"ended_at":"bad boundary"}},
		  {"id":%q,"kind":"native_tool","source":"rollout_runtime","reported_duration_ms":"bad duration"},
		  {"id":%q,"kind":"mcp_tool","source":"app_server_duration","interval":{"started_at":%q,"ended_at":%q},"reported_duration_ms":0}
		 ]}
	]}`, NewID(), start, NewID(), start, NewID(), NewID(), start, start)
	var got Batch
	if err := json.Unmarshal([]byte(wire), &got); err != nil {
		t.Fatal(err)
	}
	got = CleanBatch(got, agent.AgentCodex, "sbx")
	if len(got.Reports) != 1 || got.Missing != 1 {
		t.Fatalf("report counts: %+v", got)
	}
	r := got.Reports[0]
	if r.ValidateSession() || r.Session.StartedAt.IsZero() || r.ToolLosses != 1 || len(r.Calls) != 2 {
		t.Fatalf("independent observations were lost: %+v", r)
	}
	if c := r.Calls[0]; c.Interval.Valid() || c.Observed == nil || c.Observed.StartedAt.IsZero() {
		t.Fatalf("a one-sided model observation changed: %+v", c)
	}
	if c := r.Calls[1]; c.Interval.Valid() || c.ReportedDurationMS == nil || *c.ReportedDurationMS != 0 {
		t.Fatalf("duration-only MCP zero: %+v", c)
	}
}
