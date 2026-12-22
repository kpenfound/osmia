package sessiontiming

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"time"

	"github.com/kpenfound/agentcore/agent"
)

const Schema = agent.TimingSchemaVersion

const (
	NoLaunch      = "not_launched"
	NoReport      = "missing_report"
	LostReport    = "lost_report"
	OldWorker     = "unsupported_worker"
	InvalidReport = "invalid_report"
	SizeLimit     = "result_size_limit"
)

type Batch struct {
	SchemaVersion int      `json:"schema_version"`
	Reports       []Report `json:"reports,omitempty"`
	NotRun        int      `json:"not_run,omitempty"`
	Missing       int      `json:"missing_invocations,omitempty"`
	Reason        string   `json:"reason,omitempty"`
}

type Report struct {
	agent.InvocationTiming
	ModelLosses      int               `json:"model_losses,omitempty"`
	ToolLosses       int               `json:"tool_losses,omitempty"`
	Forwarded        map[string]string `json:"forwarded,omitempty"`
	HandlerDurations map[string]*int64 `json:"-"`
}

type Observation struct {
	Placement string
	Client    string
	Sandbox   string
	Backend   string
	Batch     Batch
	Unmatched []agent.CallTiming
}

func (b *Batch) UnmarshalJSON(data []byte) error {
	var wire struct {
		SchemaVersion int               `json:"schema_version"`
		Reports       []json.RawMessage `json:"reports"`
		NotRun        int               `json:"not_run"`
		Missing       int               `json:"missing_invocations"`
		Reason        string            `json:"reason"`
	}
	if json.Unmarshal(data, &wire) != nil || wire.SchemaVersion != Schema {
		*b = Batch{SchemaVersion: Schema, Reason: InvalidReport}
		return nil
	}
	*b = Batch{SchemaVersion: Schema, NotRun: wire.NotRun, Missing: wire.Missing, Reason: wire.Reason}
	for _, raw := range wire.Reports {
		report, ok := decodeReport(raw)
		if !ok {
			b.Missing++
			b.Reason = InvalidReport
			continue
		}
		b.Reports = append(b.Reports, report)
	}
	return nil
}

func decodeReport(raw json.RawMessage) (Report, bool) {
	var wire struct {
		SchemaVersion   int                   `json:"schema_version"`
		ID              string                `json:"id"`
		Backend         string                `json:"backend"`
		Placement       agent.TimingPlacement `json:"placement"`
		Version         string                `json:"version"`
		Outcome         agent.TimingOutcome   `json:"outcome"`
		Session         json.RawMessage       `json:"session"`
		SessionEvidence json.RawMessage       `json:"session_evidence"`
		SessionCoverage json.RawMessage       `json:"session_coverage"`
		ModelCoverage   json.RawMessage       `json:"model_coverage"`
		ToolCoverage    json.RawMessage       `json:"tool_coverage"`
		Calls           json.RawMessage       `json:"calls"`
		ModelLosses     int                   `json:"model_losses"`
		ToolLosses      int                   `json:"tool_losses"`
		Forwarded       map[string]string     `json:"forwarded"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.SchemaVersion != Schema || !Opaque(wire.ID) {
		return Report{}, false
	}
	r := Report{InvocationTiming: agent.InvocationTiming{
		SchemaVersion: wire.SchemaVersion, ID: wire.ID, Backend: wire.Backend, Placement: wire.Placement,
		Version: wire.Version, Outcome: wire.Outcome,
		SessionCoverage: decodeCoverage(wire.SessionCoverage),
		ModelCoverage:   decodeCoverage(wire.ModelCoverage), ToolCoverage: decodeCoverage(wire.ToolCoverage),
	}, ModelLosses: wire.ModelLosses, ToolLosses: wire.ToolLosses, Forwarded: wire.Forwarded}
	if len(wire.SessionEvidence) > 0 && json.Unmarshal(wire.SessionEvidence, &r.SessionEvidence) != nil {
		r.SessionEvidence.Quality = agent.TimingQualityUnknown
	}
	r.Session = decodeInterval(wire.Session)
	var rawCalls []json.RawMessage
	if len(wire.Calls) > 0 && json.Unmarshal(wire.Calls, &rawCalls) != nil {
		markIncomplete(&r.ModelCoverage)
		markIncomplete(&r.ToolCoverage)
	}
	for _, rawCall := range rawCalls {
		var wireCall struct {
			agent.CallTiming
			Interval json.RawMessage `json:"interval"`
			Observed json.RawMessage `json:"observed"`
			Duration json.RawMessage `json:"reported_duration_ms"`
		}
		if json.Unmarshal(rawCall, &wireCall) != nil {
			r.loseCall(wireCall.Kind)
			continue
		}
		call := wireCall.CallTiming
		call.Interval = decodeInterval(wireCall.Interval)
		if len(wireCall.Duration) != 0 && json.Unmarshal(wireCall.Duration, &call.ReportedDurationMS) != nil {
			call.ReportedDurationMS = nil
			if !call.Interval.Valid() {
				r.loseCall(call.Kind)
				continue
			}
		}
		if len(wireCall.Observed) > 0 && string(wireCall.Observed) != "null" {
			observed := decodeInterval(wireCall.Observed)
			call.Observed = &observed
		}
		r.Calls = append(r.Calls, call)
	}
	return r, true
}

func decodeCoverage(raw json.RawMessage) agent.TimingCoverage {
	var coverage agent.TimingCoverage
	if len(raw) > 0 && json.Unmarshal(raw, &coverage) != nil {
		return agent.TimingCoverage{Level: agent.TimingUnknown, Reasons: []agent.TimingReason{InvalidReport}}
	}
	return coverage
}

func (r *Report) loseCall(kind agent.TimingKind) {
	switch kind {
	case agent.TimingModel:
		r.ModelLosses++
	case agent.TimingNativeTool, agent.TimingMCPTool:
		r.ToolLosses++
	default:
		markIncomplete(&r.ModelCoverage)
		markIncomplete(&r.ToolCoverage)
	}
}

func decodeInterval(raw json.RawMessage) agent.TimingInterval {
	var edges struct {
		Start json.RawMessage `json:"started_at"`
		End   json.RawMessage `json:"ended_at"`
	}
	if json.Unmarshal(raw, &edges) != nil {
		return agent.TimingInterval{}
	}
	var start, end time.Time
	_ = json.Unmarshal(edges.Start, &start)
	_ = json.Unmarshal(edges.End, &end)
	return agent.TimingInterval{StartedAt: start, EndedAt: end}
}

var (
	opaque  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	version = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}$`)
)

func Opaque(value string) bool { return opaque.MatchString(value) }

func NewID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type forwardKey struct{}

func Forward(ctx context.Context, token string) context.Context {
	if !Opaque(token) {
		return ctx
	}
	return context.WithValue(ctx, forwardKey{}, token)
}

func ForwardToken(ctx context.Context) string {
	token, _ := ctx.Value(forwardKey{}).(string)
	return token
}

func DurationMS(elapsed time.Duration) *int64 {
	ms := int64(elapsed / time.Millisecond)
	if elapsed%time.Millisecond > 0 {
		ms++
	}
	return &ms
}

func count(n int) int { return min(max(n, 0), 1<<20) }

func CleanBatch(batch Batch, backend, sandbox string) Batch {
	out := Batch{SchemaVersion: Schema, NotRun: count(batch.NotRun), Missing: count(batch.Missing)}
	switch batch.Reason {
	case NoLaunch, NoReport, LostReport, OldWorker, InvalidReport, SizeLimit:
		out.Reason = batch.Reason
	}
	if batch.SchemaVersion != Schema {
		out.Reason = InvalidReport
		return out
	}
	ids := make(map[string]int)
	for _, r := range batch.Reports {
		ids[r.ID]++
	}
	for _, r := range batch.Reports {
		if r.SchemaVersion != Schema || !Opaque(r.ID) || ids[r.ID] != 1 ||
			r.Backend != backend || !matchesSandbox(r.Placement, sandbox) {
			out.Missing++
			out.Reason = InvalidReport
			continue
		}
		out.Reports = append(out.Reports, cleanReport(r))
	}
	if len(out.Reports) == 0 && out.NotRun == 0 && out.Reason == "" {
		out.Reason = NoReport
	}
	return out
}

func matchesSandbox(placement agent.TimingPlacement, sandbox string) bool {
	switch placement {
	case agent.TimingSbx:
		return sandbox == "sbx"
	case agent.TimingHost:
		return sandbox == "none"
	case agent.TimingConfinedHost:
		return sandbox == "confined"
	default:
		return false
	}
}

func cleanReport(r Report) Report {
	if !version.MatchString(r.Version) {
		r.Version = ""
	}
	r.Outcome = cleanOutcome(r.Outcome)
	r.Session = cleanInterval(r.Session)
	r.SessionCoverage = cleanCoverage(r.SessionCoverage)
	r.ModelCoverage = cleanCoverage(r.ModelCoverage)
	r.ToolCoverage = cleanCoverage(r.ToolCoverage)
	r.ModelLosses = count(r.ModelLosses)
	r.ToolLosses = count(r.ToolLosses)
	e := &r.SessionEvidence
	if e.Observed != nil {
		e.Observed = &agent.SessionTimingBrackets{Launch: cleanInterval(e.Observed.Launch), Exit: cleanInterval(e.Observed.Exit)}
	}
	qualified := !slices.Contains(r.SessionCoverage.Reasons, agent.TimingClockUnverified) && r.ValidateSession()
	r.Calls, r.Forwarded = cleanCalls(&r)
	if !qualified {
		if e.Quality == agent.TimingDirect || e.Quality == agent.TimingBounded {
			addReason(&r.SessionCoverage, InvalidReport)
		}
		e.Quality = agent.TimingQualityUnknown
		r.SessionCoverage.Level = agent.TimingUnknown
	}
	if e.Clock != "execution_utc" {
		e.Clock = ""
	}
	e.Start = cleanEdge(e.Start)
	e.End = cleanEdge(e.End)
	return r
}

func cleanEdge(e *agent.TimingBoundaryEvidence) *agent.TimingBoundaryEvidence {
	if e == nil {
		return nil
	}
	out := *e
	switch out.Source {
	case "exec_event", "process_exit_event", "spawn_bracket", "child_exit_bracket":
	default:
		out.Source = ""
	}
	switch out.Provenance {
	case "observed", "estimated":
	default:
		out.Provenance = ""
	}
	return &out
}

func cleanCalls(r *Report) ([]agent.CallTiming, map[string]string) {
	ids := make(map[string]int)
	for _, c := range r.Calls {
		ids[c.ID]++
	}
	var calls []agent.CallTiming
	forwarded := make(map[string]string)
	clockUnverified := slices.Contains(r.SessionCoverage.Reasons, agent.TimingClockUnverified)
	for _, c := range r.Calls {
		if !Opaque(c.ID) || ids[c.ID] != 1 || !validSource(c) {
			r.loseCall(c.Kind)
			continue
		}
		c.Interval = cleanInterval(c.Interval)
		if c.Observed != nil {
			observed := cleanInterval(*c.Observed)
			c.Observed = &observed
		}
		managed := c.Source == "managed_mcp" && r.Placement != agent.TimingSbx && r.HandlerDurations[c.ID] != nil
		anchored := c.Source == "rollout_inference" || c.Source == "rollout_runtime" || managed
		if !anchored || clockUnverified || c.Observed != nil || !c.Interval.Valid() {
			if c.Observed == nil && c.Interval != (agent.TimingInterval{}) {
				observed := c.Interval
				c.Observed = &observed
			}
			c.Interval = agent.TimingInterval{}
			if c.Kind == agent.TimingModel {
				markIncomplete(&r.ModelCoverage)
			} else {
				markIncomplete(&r.ToolCoverage)
			}
		}
		if c.ReportedDurationMS != nil && (*c.ReportedDurationMS < 0 || *c.ReportedDurationMS > int64((1<<63-1)/time.Millisecond)) {
			c.ReportedDurationMS = nil
		}
		c.Outcome = cleanOutcome(c.Outcome)
		c.MCPCorrelation = ""
		if token := r.Forwarded[c.ID]; c.Kind == agent.TimingMCPTool && Opaque(token) {
			forwarded[c.ID] = token
		}
		calls = append(calls, c)
	}
	if r.ModelLosses != 0 {
		markIncomplete(&r.ModelCoverage)
	}
	if r.ToolLosses != 0 {
		markIncomplete(&r.ToolCoverage)
	}
	return calls, forwarded
}

func validSource(c agent.CallTiming) bool {
	switch c.Source {
	case "rollout_inference":
		return c.Kind == agent.TimingModel
	case "rollout_runtime", "app_server_duration":
		return c.Kind == agent.TimingNativeTool || c.Kind == agent.TimingMCPTool
	case "rollout_bridge", "managed_mcp", "managed_mcp_unmatched":
		return c.Kind == agent.TimingMCPTool
	default:
		return false
	}
}

func cleanInterval(i agent.TimingInterval) agent.TimingInterval {
	for _, edge := range []*time.Time{&i.StartedAt, &i.EndedAt} {
		if !(agent.TimingInterval{StartedAt: *edge, EndedAt: *edge}).Valid() {
			*edge = time.Time{}
		}
	}
	return i
}

func cleanOutcome(outcome agent.TimingOutcome) agent.TimingOutcome {
	switch outcome {
	case agent.TimingSucceeded, agent.TimingFailed, agent.TimingCancelled, agent.TimingTimedOut, agent.TimingCostCapped:
		return outcome
	default:
		return ""
	}
}

func cleanCoverage(c agent.TimingCoverage) agent.TimingCoverage {
	out := agent.TimingCoverage{Level: c.Level}
	switch c.Level {
	case agent.TimingComplete, agent.TimingPartial:
	default:
		out.Level = agent.TimingUnknown
	}
	for _, reason := range c.Reasons {
		switch reason {
		case agent.TimingMissingBoundary, agent.TimingUnavailable, agent.TimingNoEvidence, agent.TimingUnprovenCoverage,
			agent.TimingUnsupportedVersion, agent.TimingUnknownVersion, agent.TimingIncompleteSource,
			agent.TimingCleanupFailed, agent.TimingClockUnverified, agent.TimingUncertaintyExceeded, agent.TimingCallOutsideSession,
			InvalidReport:
			addReason(&out, reason)
		}
	}
	return out
}

func addReason(c *agent.TimingCoverage, reason agent.TimingReason) {
	if !slices.Contains(c.Reasons, reason) {
		c.Reasons = append(c.Reasons, reason)
	}
}

func markIncomplete(c *agent.TimingCoverage) {
	if c.Level == agent.TimingComplete {
		c.Level = agent.TimingPartial
	}
	addReason(c, agent.TimingIncompleteSource)
}
