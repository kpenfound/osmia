package sessiontiming

import (
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/store"
)

func Append(tx *store.Tx, turn store.Turn, observed Observation) error {
	batch := CleanBatch(observed.Batch, observed.Backend, observed.Sandbox)
	base := store.Timing{
		Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Subject: turn.Subject,
		Turn: turn.ID, Type: turn.Type, Role: turn.Role, Version: store.SessionTimingVersion,
	}
	fields := map[string]string{
		"timing_schema": strconv.Itoa(Schema), "placement": observed.Placement,
		"client": observed.Client, "sandbox": observed.Sandbox, "backend": observed.Backend,
	}
	summary := base
	summary.Kind = store.TimingSession
	summary.Coverage = store.TimingUnknown
	summary.Fields = maps.Clone(fields)
	summary.Fields["reported_invocations"] = strconv.Itoa(len(batch.Reports))
	if batch.Missing > 0 {
		summary.Fields["missing_invocations"] = strconv.Itoa(batch.Missing)
	}
	if batch.NotRun > 0 {
		summary.Fields["not_run_invocations"] = strconv.Itoa(batch.NotRun)
	}
	switch {
	case batch.Reason == NoLaunch && len(batch.Reports) == 0 && batch.Missing == 0:
		summary.Coverage = store.TimingNotRun
		summary.EventAt = tx.Now()
	case len(batch.Reports) > 0:
		summary.Coverage = store.TimingPartial
	}
	summary.Fields["coverage_reason"] = batch.Reason
	if err := tx.AppendTiming(summary); err != nil {
		return err
	}
	for _, report := range batch.Reports {
		if len(observed.Unmatched) > 0 {
			markIncomplete(&report.ToolCoverage)
		}
		if err := appendInvocation(tx, base, fields, report); err != nil {
			return err
		}
	}
	for _, call := range observed.Unmatched {
		if !Opaque(call.ID) || call.Kind != agent.TimingMCPTool || call.Source != "managed_mcp_unmatched" {
			continue
		}
		call.Interval, call.Observed, call.Outcome = agent.TimingInterval{}, nil, cleanOutcome(call.Outcome)
		if err := appendCall(tx, base, fields, call, nil); err != nil {
			return err
		}
	}
	return nil
}

func appendInvocation(tx *store.Tx, base store.Timing, fields map[string]string, r Report) error {
	row := base
	row.Kind = store.TimingSession
	row.Qualified = r.ValidateSession()
	row.Start, row.End = r.Session.StartedAt, r.Session.EndedAt
	row.Coverage = store.TimingCoverage(r.SessionCoverage.Level)
	row.Fields = maps.Clone(fields)
	e := r.SessionEvidence
	row.Fields["invocation"] = r.ID
	row.Fields["cli_version"] = r.Version
	row.Fields["outcome"] = string(r.Outcome)
	row.Fields["quality"] = string(e.Quality)
	row.Fields["clock"] = e.Clock
	row.Fields["session_coverage"] = string(r.SessionCoverage.Level)
	row.Fields["model_coverage"] = string(r.ModelCoverage.Level)
	row.Fields["tool_coverage"] = string(r.ToolCoverage.Level)
	row.Fields["session_coverage_reasons"] = reasons(r.SessionCoverage.Reasons)
	row.Fields["model_coverage_reasons"] = reasons(r.ModelCoverage.Reasons)
	row.Fields["tool_coverage_reasons"] = reasons(r.ToolCoverage.Reasons)
	if e.ResolutionMS > 0 {
		putNumber(row.Fields, "resolution_ms", &e.ResolutionMS)
	}
	if e.ResolutionNS > 0 {
		putNumber(row.Fields, "resolution_ns", &e.ResolutionNS)
	}
	if e.Start != nil {
		row.Fields["start_source"] = e.Start.Source
		row.Fields["start_provenance"] = e.Start.Provenance
		putNumber(row.Fields, "max_early_ms", e.Start.MaxEarlyMS)
	}
	if e.End != nil {
		row.Fields["end_source"] = e.End.Source
		row.Fields["end_provenance"] = e.End.Provenance
		putNumber(row.Fields, "max_late_ms", e.End.MaxLateMS)
	}
	putNumber(row.Fields, "max_duration_inflation_ms", e.MaxDurationInflationMS)
	putNumber(row.Fields, "max_duration_omission_ms", e.MaxDurationOmissionMS)
	if e.Observed != nil && !row.Qualified {
		if row.Start.IsZero() {
			row.Start = e.Observed.Launch.StartedAt
		}
		if row.End.IsZero() {
			row.End = e.Observed.Exit.EndedAt
		}
		putTime(row.Fields, "launch_latest_unix_nano", e.Observed.Launch.EndedAt)
		putTime(row.Fields, "exit_earliest_unix_nano", e.Observed.Exit.StartedAt)
	}

	model, tool, boundedModel, boundedTool := 0, 0, 0, 0
	for _, c := range r.Calls {
		if c.Kind == agent.TimingModel {
			model++
			if c.Interval.Valid() {
				boundedModel++
			}
		} else {
			tool++
			if c.Interval.Valid() {
				boundedTool++
			}
		}
	}
	if model > 0 || r.ModelCoverage.Level == agent.TimingComplete {
		row.Fields["reported_model_calls"] = strconv.Itoa(model)
		row.Fields["bounded_model_calls"] = strconv.Itoa(boundedModel)
	}
	if tool > 0 || r.ToolCoverage.Level == agent.TimingComplete {
		row.Fields["reported_tool_calls"] = strconv.Itoa(tool)
		row.Fields["bounded_tool_calls"] = strconv.Itoa(boundedTool)
	}
	if r.ModelLosses > 0 {
		row.Fields["model_losses"] = strconv.Itoa(r.ModelLosses)
	}
	if r.ToolLosses > 0 {
		row.Fields["tool_losses"] = strconv.Itoa(r.ToolLosses)
	}
	if err := tx.AppendTiming(row); err != nil {
		return err
	}
	callFields := maps.Clone(fields)
	callFields["invocation"] = r.ID
	for _, c := range r.Calls {
		if err := appendCall(tx, base, callFields, c, r.HandlerDurations[c.ID]); err != nil {
			return err
		}
	}
	return nil
}

func appendCall(tx *store.Tx, row store.Timing, fields map[string]string, c agent.CallTiming, handlerMS *int64) error {
	row.Kind = store.TimingSessionCall
	row.Fields = maps.Clone(fields)
	row.Fields["call"] = c.ID
	row.Fields["call_kind"] = string(c.Kind)
	row.Fields["call_source"] = c.Source
	row.Fields["outcome"] = string(c.Outcome)
	row.Fields["quality"] = "unknown"
	putNumber(row.Fields, "reported_duration_ms", c.ReportedDurationMS)
	putNumber(row.Fields, "handler_duration_ms", handlerMS)
	row.Start, row.End = c.Interval.StartedAt, c.Interval.EndedAt
	row.Qualified = c.Interval.Valid()
	row.Coverage = store.TimingPartial
	switch {
	case row.Qualified:
		row.Coverage = store.TimingComplete
		row.Fields["clock"] = "execution_utc"
		row.Fields["quality"] = "direct"
	case c.Observed != nil:
		row.Start, row.End = c.Observed.StartedAt, c.Observed.EndedAt
	case c.ReportedDurationMS == nil && handlerMS == nil:
		row.Coverage = store.TimingUnknown
	}
	return tx.AppendTiming(row)
}

func reasons(values []agent.TimingReason) string {
	out := make([]string, 0, len(values))
	for _, reason := range values {
		out = append(out, string(reason))
	}
	return strings.Join(out, ",")
}

func putNumber(fields map[string]string, key string, value *int64) {
	if value != nil && *value >= 0 {
		fields[key] = strconv.FormatInt(*value, 10)
	}
}

func putTime(fields map[string]string, key string, value time.Time) {
	if !value.IsZero() {
		fields[key] = strconv.FormatInt(value.UnixNano(), 10)
	}
}
