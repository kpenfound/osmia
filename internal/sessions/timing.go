package sessions

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type handlerCall struct {
	id       string
	bridge   string
	interval agent.TimingInterval
	duration *int64
	outcome  agent.TimingOutcome
}

type handlerTiming struct {
	forwarded bool
	mu        sync.Mutex
	calls     []handlerCall
}

func (h *handlerTiming) call(ctx context.Context, tool turns.Tool, input json.RawMessage, request *mcp.CallToolRequest) (string, error) {
	if h == nil {
		return tool.Call(ctx, input)
	}
	call := handlerCall{id: sessiontiming.NewID()}
	if request != nil && request.Params != nil {
		bridge, _ := request.Params.Meta["codex_bridge_mcp_call_id"].(string)
		if len(bridge) <= 256 {
			call.bridge = bridge
		}
	}
	if h.forwarded {
		ctx = sessiontiming.Forward(ctx, call.id)
	}
	start := time.Now()
	out, err := tool.Call(ctx, input)
	end := time.Now()
	if !h.forwarded {
		call.duration = sessiontiming.DurationMS(end.Sub(start))
		call.outcome = agent.TimingSucceeded
		if err != nil {
			call.outcome = agent.TimingFailed
		}
		wall := end.UTC().Sub(start.UTC())
		if delta := wall - end.Sub(start); delta >= -time.Millisecond && delta <= time.Millisecond {
			call.interval = agent.TimingInterval{StartedAt: start.UTC(), EndedAt: end.UTC()}
		}
	}
	h.mu.Lock()
	h.calls = append(h.calls, call)
	h.mu.Unlock()
	return out, err
}

func (h *handlerTiming) reconcile(timing agent.InvocationTiming) (sessiontiming.Report, []agent.CallTiming) {
	report := sessiontiming.Report{InvocationTiming: timing}
	if h == nil {
		return report, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	handlers := make(map[string][]handlerCall)
	for _, c := range h.calls {
		if alias := agent.MCPBridgeCorrelation(timing.ID, c.bridge); alias != "" {
			handlers[alias] = append(handlers[alias], c)
		}
	}
	providerCount := make(map[string]int)
	for _, c := range timing.Calls {
		if c.Kind == agent.TimingMCPTool {
			providerCount[c.MCPCorrelation]++
		}
	}
	matched := make(map[string]bool)
	for i, c := range report.Calls {
		alias := c.MCPCorrelation
		if c.Kind != agent.TimingMCPTool || providerCount[alias] != 1 || len(handlers[alias]) != 1 {
			continue
		}
		call := handlers[alias][0]
		matched[call.id] = true
		if h.forwarded {
			if report.Forwarded == nil {
				report.Forwarded = make(map[string]string)
			}
			report.Forwarded[c.ID] = call.id
			continue
		}
		if report.HandlerDurations == nil {
			report.HandlerDurations = make(map[string]*int64)
		}
		report.HandlerDurations[c.ID] = call.duration
		if timing.Placement != agent.TimingSbx && timing.ValidateSession() && call.interval.Valid() &&
			!call.interval.StartedAt.Before(timing.Session.StartedAt) && !call.interval.EndedAt.After(timing.Session.EndedAt) {
			report.Calls[i].Interval = call.interval
			report.Calls[i].Observed = nil
			report.Calls[i].Source = "managed_mcp"
		}
	}
	var unmatched []agent.CallTiming
	for _, c := range h.calls {
		if !matched[c.id] && !h.forwarded {
			unmatched = append(unmatched, unanchored(c))
		}
	}
	return report, unmatched
}

func (h *handlerTiming) unmatched() []agent.CallTiming {
	if h == nil || h.forwarded {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var calls []agent.CallTiming
	for _, c := range h.calls {
		calls = append(calls, unanchored(c))
	}
	return calls
}

func unanchored(c handlerCall) agent.CallTiming {
	return agent.CallTiming{ID: c.id, Kind: agent.TimingMCPTool, Source: "managed_mcp_unmatched", ReportedDurationMS: c.duration, Outcome: c.outcome}
}
