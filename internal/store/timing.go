package store

import (
	"encoding/json"
	"fmt"
	"time"
)

// TimingKind names a timing span without the osmia. prefix.
type TimingKind string

const (
	TimingSession       TimingKind = "session-timing"
	TimingSessionCall   TimingKind = "session-call"
	TimingDecision      TimingKind = "decision-timing"
	TimingFinalChecks   TimingKind = "final-checks"
	TimingSchedulerWait TimingKind = "scheduler-wait"
)

const timingVersion = "1"

const SessionTimingVersion = "2"

var timingFields = map[TimingKind][]string{
	TimingSession: {
		"placement", "invocation", "backend", "client", "sandbox", "cli_version", "outcome",
		"session_coverage", "model_coverage", "tool_coverage", "reported_invocations",
		"reported_model_calls", "reported_tool_calls", "bounded_model_calls", "bounded_tool_calls",
		"missing_invocations", "not_run_invocations", "model_losses", "tool_losses", "coverage_reason",
		"timing_schema", "quality", "clock", "resolution_ms", "resolution_ns", "start_source", "end_source",
		"start_provenance", "end_provenance", "max_early_ms", "max_late_ms", "max_duration_inflation_ms",
		"max_duration_omission_ms", "session_coverage_reasons", "model_coverage_reasons", "tool_coverage_reasons",
		"launch_latest_unix_nano", "exit_earliest_unix_nano",
	},
	TimingSessionCall: {
		"timing_schema", "placement", "invocation", "call", "call_kind", "parent_call", "outcome",
		"call_source", "reported_duration_ms", "handler_duration_ms", "clock", "quality",
		"backend", "client", "sandbox",
	},
	TimingDecision:      {"subject_kind", "decision", "decision_kind", "gate", "gate_kind", "event", "holder", "previous_holder", "answered_by"},
	TimingFinalChecks:   {"operation", "round", "commit", "outcome"},
	TimingSchedulerWait: {"cause", "outcome"},
}

// TimingCoverage describes how much evidence an observation supplies.
type TimingCoverage string

const (
	TimingComplete TimingCoverage = "complete"
	TimingPartial  TimingCoverage = "partial"
	TimingUnknown  TimingCoverage = "unknown"
	TimingNotRun   TimingCoverage = "not-run"
)

// Timing holds structured timing evidence. Set EventAt for an instantaneous
// event or Start and End to the observed interval boundaries. Leave missing
// boundaries zero. Fields holds only producer-owned IDs, codes and counts.
type Timing struct {
	Kind       TimingKind        `json:"-"`
	Project    string            `json:"-"`
	Workgroup  string            `json:"-"`
	Workstream string            `json:"-"`
	Subject    string            `json:"-"`
	Turn       string            `json:"turn,omitempty"`
	Type       string            `json:"type,omitempty"`
	Role       string            `json:"role,omitempty"`
	EventAt    time.Time         `json:"event_at,omitzero"`
	Start      time.Time         `json:"start,omitzero"`
	End        time.Time         `json:"end,omitzero"`
	Qualified  bool              `json:"qualified,omitempty"`
	Coverage   TimingCoverage    `json:"coverage"`
	Version    string            `json:"version"`
	Fields     map[string]string `json:"fields,omitempty"`
}

func (m Timing) allowedFields() map[string]string {
	out := make(map[string]string)
	for _, key := range timingFields[m.Kind] {
		if value := m.Fields[key]; value != "" && len(value) <= 512 {
			out[key] = value
		}
	}
	return out
}

// AppendTiming writes evidence to the scope's history. The row sequence
// gives each observation a stable export identity.
func (t *Tx) AppendTiming(m Timing) error {
	if _, ok := timingFields[m.Kind]; !ok {
		return fmt.Errorf("unknown timing kind %q", m.Kind)
	}
	m.Fields = m.allowedFields()
	if m.Version != SessionTimingVersion || m.Kind != TimingSession && m.Kind != TimingSessionCall {
		m.Version = timingVersion
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return t.Append(Event{Kind: string(m.Kind), Project: m.Project, Workgroup: m.Workgroup, Workstream: m.Workstream, Subject: m.Subject, Body: body})
}

// Timing decodes a timing row. The boolean identifies timing kinds, which
// use only allowlisted attributes even when the body is unavailable.
func (e Event) Timing() (Timing, bool) {
	kind := TimingKind(e.Kind)
	if _, ok := timingFields[kind]; !ok {
		return Timing{}, false
	}
	var m Timing
	if json.Unmarshal(e.Body, &m) != nil {
		m = Timing{}
	}
	m.Kind, m.Project, m.Workgroup, m.Workstream, m.Subject = kind, e.Project, e.Workgroup, e.Workstream, e.Subject
	m.Fields = m.allowedFields()
	return m, true
}

// DirectLanding carries the original identity and structured fields of a
// successful land-delivery row for best-effort export after commit.
type DirectLanding struct {
	Seq        int64
	At         time.Time
	Started    time.Time
	Project    string
	Workgroup  string
	Workstream string
	Subject    string
	Operation  string
	Attempt    int
}

func (t *Tx) captureDirectLanding(e Event) {
	if e.Workstream == "" {
		return
	}
	var body struct {
		Action    string    `json:"action"`
		Outcome   string    `json:"outcome"`
		Operation string    `json:"operation"`
		Attempt   int       `json:"attempt"`
		Started   time.Time `json:"started"`
	}
	if json.Unmarshal(e.Body, &body) != nil || body.Action != "land-delivery" || body.Outcome != "succeeded" {
		return
	}
	t.pendingLandings = append(t.pendingLandings, DirectLanding{
		Seq: e.Seq, At: e.At, Started: body.Started, Project: e.Project, Workgroup: e.Workgroup,
		Workstream: e.Workstream, Subject: e.Subject, Operation: body.Operation, Attempt: body.Attempt,
	})
}
