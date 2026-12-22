package fleet

import (
	"encoding/json"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/sessiontiming"
)

const MaxResult = 4 << 20

func (f *Fleet) recordHandler(p *placed, id string, duration time.Duration, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.returned || !p.claimed || p.offer.TimingSchema != sessiontiming.Schema {
		return
	}
	if p.handlers == nil {
		p.handlers = make(map[string][]agent.CallTiming)
	}
	outcome := agent.TimingSucceeded
	if err != nil {
		outcome = agent.TimingFailed
	}
	call := agent.CallTiming{ID: id, Kind: agent.TimingMCPTool, Source: "managed_mcp_unmatched", ReportedDurationMS: sessiontiming.DurationMS(duration), Outcome: outcome}
	p.handlers[id] = append(p.handlers[id], call)
}

func (p *placed) timing(batch *sessiontiming.Batch) sessiontiming.Observation {
	out := sessiontiming.Observation{Placement: p.offer.Turn, Client: p.client, Sandbox: p.sandbox, Backend: p.req.Profile.Agent}
	switch {
	case !p.claimed:
		out.Batch = sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, NotRun: 1, Reason: sessiontiming.NoLaunch}
	case batch == nil:
		out.Batch = sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, Reason: sessiontiming.OldWorker}
	default:
		out.Batch = sessiontiming.CleanBatch(*batch, out.Backend, out.Sandbox)
	}
	matches := make(map[string]int)
	for _, r := range out.Batch.Reports {
		for _, token := range r.Forwarded {
			matches[token]++
		}
	}
	for i := range out.Batch.Reports {
		r := &out.Batch.Reports[i]
		for call, token := range r.Forwarded {
			if len(p.handlers[token]) != 1 || matches[token] != 1 {
				continue
			}
			if r.HandlerDurations == nil {
				r.HandlerDurations = make(map[string]*int64)
			}
			r.HandlerDurations[call] = p.handlers[token][0].ReportedDurationMS
		}
		r.Forwarded = nil
	}
	for token, calls := range p.handlers {
		if len(calls) == 1 && matches[token] == 1 {
			continue
		}
		for _, call := range calls {
			call.ID = sessiontiming.NewID()
			out.Unmatched = append(out.Unmatched, call)
		}
	}
	return out
}

func fitTiming(out Outcome) Outcome {
	if out.Timing == nil {
		return out
	}
	batch := *out.Timing
	out.Timing = &batch
	if fits(out) {
		return out
	}
	batch.Reason = sessiontiming.SizeLimit
	batch.Reports = append([]sessiontiming.Report(nil), batch.Reports...)
	for trimCalls(batch.Reports) {
		if fits(out) {
			return out
		}
	}
	batch.Missing += len(batch.Reports)
	batch.Reports = nil
	if !fits(out) {
		out.Timing = nil
	}
	return out
}

func trimCalls(reports []sessiontiming.Report) bool {
	trimmed := false
	for i := range reports {
		report := &reports[i]
		if len(report.Calls) == 0 {
			continue
		}
		trimmed = true
		keep := len(report.Calls) / 2
		for _, c := range report.Calls[keep:] {
			if c.Kind == agent.TimingModel {
				report.ModelLosses++
			} else {
				report.ToolLosses++
			}
		}
		report.Calls = report.Calls[:keep]
		forwarded := make(map[string]string)
		for _, c := range report.Calls {
			if token := report.Forwarded[c.ID]; token != "" {
				forwarded[c.ID] = token
			}
		}
		report.Forwarded = forwarded
	}
	return trimmed
}

func fits(out Outcome) bool {
	data, err := json.Marshal(out)
	return err == nil && len(data) <= MaxResult
}
