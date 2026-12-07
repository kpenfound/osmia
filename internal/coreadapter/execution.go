package coreadapter

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/admission"
)

// ErrSessionCostCap is the error a turn's run carries when core stopped it,
// or it ended, at its per-session cost cap (Profile.CostLimitUSD).
var ErrSessionCostCap = errors.New("per-session cost cap reached")

func sessionCapError(limit float64) error {
	return fmt.Errorf("%w: budget.per_session %.2f USD", ErrSessionCostCap, limit)
}

// UnsupportedError identifies a capability that cannot be supplied before launch.
type UnsupportedError struct{ Capability, Reason string }

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%s: %s: %s", ErrUnsupported, e.Capability, e.Reason)
}
func (e *UnsupportedError) Unwrap() error         { return ErrUnsupported }
func unsupported(capability, reason string) error { return &UnsupportedError{capability, reason} }

// ExecutionSettings contains only caller-approved mounts and sandbox settings.
// Mounts never include provider VCS resources. The workspace is passed separately.
type ExecutionSettings struct {
	Mode, Image     string
	Domains, Mounts []string
	DaggerAgent     *DaggerAgentSettings
	// CPUs and Memory size an sbx turn's sandbox: a CPU count and a limit
	// such as 4g, passed to the sandbox's creation. Zero and empty leave the
	// size to sbx.
	CPUs   int
	Memory string
	// Agent is the resolved backend supplied by the executor when preparing a sandbox.
	Agent string
	// Dagger gives an sbx turn that may execute commands the Dagger CLI and
	// a host engine; nil gives neither.
	Dagger *agent.Dagger
	// DaggerCloudTokenEnv, for an sbx turn that may execute commands and has
	// no host engine, names the service's variable holding the Dagger Cloud
	// token. The turn's sandbox runs its own Dagger CLI on Dagger Cloud with
	// DaggerCloudEnvironment. Empty is no Dagger Cloud.
	DaggerCloudTokenEnv string
	// Skills are the skill references of the role. Only a Claude or Codex turn
	// is given them.
	Skills []string
}

// RunsDagger reports whether a turn with settings runs Dagger, on a host
// engine or on Dagger Cloud.
func (s ExecutionSettings) RunsDagger() bool {
	return s.Dagger != nil || s.DaggerCloudTokenEnv != ""
}

// Dagger Cloud variables a sandbox's Dagger CLI reads: the engine selection
// and the token.
const (
	DaggerEngineEnvironment     = "DAGGER_ENGINE"
	DaggerCloudTokenEnvironment = "DAGGER_CLOUD_TOKEN"
)

// DaggerCloudEnvironment is what a Dagger Cloud turn adds to its sandbox's
// environment: DAGGER_ENGINE=cloud and the token read from the service's
// variable settings name. It is empty for any other turn, and an error when
// the variable is unset.
func DaggerCloudEnvironment(settings ExecutionSettings, getenv func(string) string) (map[string]string, error) {
	if settings.DaggerCloudTokenEnv == "" {
		return nil, nil
	}
	token := getenv(settings.DaggerCloudTokenEnv)
	if token == "" {
		return nil, fmt.Errorf("the Dagger Cloud token variable %s is not set", settings.DaggerCloudTokenEnv)
	}
	return map[string]string{DaggerEngineEnvironment: "cloud", DaggerCloudTokenEnvironment: token}, nil
}

func turnSkills(settings ExecutionSettings, backend string) []string {
	switch backend {
	case "", agent.AgentClaude, agent.AgentCodex, agent.AgentDagger:
		return settings.Skills
	}
	return nil
}

// TurnSkills are the skill references a turn on backend is given, the ones the
// execution boundary holds its request to.
func TurnSkills(settings ExecutionSettings, backend string) []string {
	return turnSkills(settings, backend)
}

// SessionExecutor is the core-facing execution seam. Check must reject boundaries
// it cannot enforce. Run must use Request.Env as the complete environment, without
// host inheritance or expansion, and must not add tools, mounts or credentials.
// Implementations own backend and container cleanup within one attempt.
type SessionExecutor interface {
	Check(context.Context, Isolation, ExecutionSettings) error
	Run(context.Context, agent.Request, ExecutionSettings) (*agent.Result, error)
}

// TurnRunner performs one attempt; it never selects work or advances workflow.
type TurnRunner struct{ Executor SessionExecutor }

type startAdmissionKey struct{}

type startAdmission struct {
	task    admission.Reference
	refresh admission.Refresh
}

func refreshStart(ctx context.Context) error {
	a, _ := ctx.Value(startAdmissionKey{}).(startAdmission)
	if a.refresh != nil {
		return a.refresh(ctx, a.task)
	}
	if a.task != (admission.Reference{}) {
		return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "final-start observer is unavailable"}}
	}
	return nil
}

var _ Turns = (*TurnRunner)(nil)

func (r *TurnRunner) Run(ctx context.Context, turn PreparedTurn) (result SessionResult, err error) {
	result.Session.Backend = turn.Profile.Backend
	result.SessionDirectory = turn.SessionDirectory
	defer func() {
		if result.Session.ID == "" {
			result.Session = BackendSession{}
		}
		cleanup := context.WithoutCancel(ctx)
		for i := len(turn.Cleanup) - 1; i >= 0; i-- {
			if turn.Cleanup[i] != nil {
				err = errors.Join(err, turn.Cleanup[i].Release(cleanup))
			}
		}
		if turn.WorkspaceLease != nil && !turn.RetainWorkspace && turn.WorkspaceLease.Lease != nil {
			err = errors.Join(err, turn.WorkspaceLease.Lease.Release(cleanup))
		}
		if err != nil {
			result.IsError = true
		}
	}()
	if err = ctx.Err(); err != nil {
		result.Cancelled = errors.Is(err, context.Canceled)
		result.TimedOut = errors.Is(err, context.DeadlineExceeded)
		result.IsError = true
		return
	}
	req, err := translateTurn(turn)
	if err != nil {
		return result, err
	}
	if r.Executor == nil {
		return result, unsupported("executor", "no execution boundary supplied")
	}
	if err = r.Executor.Check(ctx, turn.Sandbox.Verified, turn.Execution); err != nil {
		return result, err
	}
	ctx = context.WithValue(ctx, startAdmissionKey{}, startAdmission{turn.Task, turn.BeforeStart})
	raw, runErr := r.Executor.Run(ctx, req, turn.Execution)
	if raw != nil {
		result.Session.ID = raw.ClaudeID
		result.SessionDirectory = raw.SessionDir
		result.StartedAt, result.Duration = raw.StartedAt, raw.Duration
		result.FinalResponse = raw.ResultText
		result.ExitCode, result.Signal = raw.ExitCode, raw.Signal
		result.TimedOut, result.IsError, result.ErrorSubtype = raw.TimedOut, raw.IsError, raw.ErrorSubtype
		result.Usage = Usage{raw.CostUSD, raw.CostKnown, raw.NumTurns}
		if raw.RateLimit != nil {
			result.Limit = &ProviderLimit{raw.RateLimit.Status, raw.RateLimit.Type, raw.RateLimit.ResetsAt}
		}
		if reset, limited := raw.SessionLimited(); limited && (result.Limit == nil || !result.Limit.Blocking()) {
			result.Limit = &ProviderLimit{Status: "blocked", Kind: "session", ResetsAt: reset}
		}
		if raw.HasOutcome {
			if validationErr := agent.ValidateOutcome(turn.Scope.Role, raw.Outcome.Status, req.ValidOutcomes); validationErr != nil {
				runErr = errors.Join(runErr, validationErr)
				result.IsError = true
				result.ErrorSubtype = invalidOutcome
			} else {
				result.Outcome = &Outcome{Status: raw.Outcome.Status, Report: raw.Outcome.Note}
			}
		}
	} else if runErr == nil {
		runErr = errors.New("executor returned no result")
	}
	if raw != nil && raw.CostCapped {
		runErr = errors.Join(runErr, sessionCapError(turn.Profile.CostLimitUSD))
		result.IsError = true
		result.ErrorSubtype = "session_cost_cap"
		result.Outcome = nil
	}
	if errors.Is(runErr, agent.ErrRegistryRateLimited) {
		result.Limit = &ProviderLimit{Status: "blocked", Kind: RegistryLimitKind, ResetsAt: time.Now().Add(RegistryRateLimitWait)}
		result.ErrorSubtype = "registry_rate_limit"
	}
	if runErr != nil {
		result.IsError = true
		result.Cancelled = errors.Is(runErr, context.Canceled) && !errors.Is(runErr, ErrSessionCostCap)
		result.TimedOut = result.TimedOut || errors.Is(runErr, context.DeadlineExceeded)
		if result.ErrorSubtype == "" {
			switch {
			case result.Cancelled:
				result.ErrorSubtype = "cancelled"
			case result.TimedOut:
				result.ErrorSubtype = "timeout"
			default:
				result.ErrorSubtype = "execution"
			}
		}
	}
	return result, runErr
}

const invalidOutcome = "invalid_outcome"

func translateTurn(t PreparedTurn) (agent.Request, error) {
	var req agent.Request
	p := t.Profile
	if p.Backend == agent.AgentDagger {
		if t.Scope.Role == "session" || t.Execution.DaggerAgent == nil || t.Resume != nil || len(t.MCP) != 1 {
			return req, unsupported("backend", "Dagger requires a factory turn with one MCP endpoint and no resume")
		}
	} else if !slices.Contains([]string{agent.AgentClaude, agent.AgentCodex, agent.AgentOpenCode}, p.Backend) || t.Execution.DaggerAgent != nil {
		return req, unsupported("backend", p.Backend)
	}
	if p.CostLimitUSD < 0 || math.IsNaN(p.CostLimitUSD) || math.IsInf(p.CostLimitUSD, 0) {
		return req, errors.New("invalid session cost limit")
	}
	if p.MaxTurns != 0 && p.Backend != agent.AgentClaude {
		return req, unsupported("turn limit", "backend does not enforce max turns")
	}
	if t.Scope.Role == "" || t.SessionDirectory == "" || t.Sandbox.Verified.Workspace.Directory == "" {
		return req, errors.New("turn requires role, session directory and verified workspace directory")
	}
	if len(t.Sandbox.Verified.Credentials) != 0 {
		return req, unsupported("credential references", "resolve scoped credentials at the execution boundary before preparing a turn")
	}
	if t.WorkspaceLease != nil && t.WorkspaceLease.Workspace != t.Sandbox.Verified.Workspace {
		return req, errors.New("workspace lease does not match verified sandbox workspace")
	}
	req = agent.Request{
		Name: t.Scope.Turn, SessionDir: t.SessionDirectory, SystemPrompt: t.SystemPrompt, Prompt: t.Prompt,
		Workspace: vcs.Directory(t.Sandbox.Verified.Workspace.Directory), Env: maps.Clone(t.Sandbox.Verified.Environment),
		ValidOutcomes: append([]string{}, t.AllowedOutcomes...), CostCapUSD: p.CostLimitUSD,
		Profile: agent.Profile{Name: t.Scope.Role, Agent: p.Backend, Model: p.Model, Effort: p.Effort, Timeout: p.Timeout, MaxTurns: p.MaxTurns,
			Sandbox: t.Execution.Mode, SandboxImage: t.Execution.Image, SandboxCPUs: t.Execution.CPUs, SandboxMemory: t.Execution.Memory, SandboxDomains: slices.Clone(t.Execution.Domains), MCP: map[string]agent.MCPEntry{}, VCSAccess: false},
	}
	if d := t.Execution.Dagger; d != nil {
		req.Profile.Dagger = &agent.Dagger{Engine: d.Engine, Version: d.Version}
	}
	req.Profile.Skills = slices.Clone(turnSkills(t.Execution, p.Backend))
	var servers []string
	for i := range t.MCP {
		servers = append(servers, fmt.Sprintf("osmia_%d", i))
	}
	if len(t.Sandbox.Verified.Capabilities.Tools) != 0 && len(servers) == 0 {
		return agent.Request{}, unsupported("tools", "granted tools require a service MCP endpoint")
	}
	if p.Backend != agent.AgentDagger {
		req.Profile.AllowedTools = allowedTools(p.Backend, servers, t.Sandbox.Verified.Capabilities.Tools, len(req.Profile.Skills) != 0)
		if err := req.Profile.Validate(); err != nil {
			return agent.Request{}, unsupported("sandbox", err.Error())
		}
	}
	if t.Resume != nil {
		if t.Resume.Backend != p.Backend || p.Backend == agent.AgentCodex || !ValidSession(*t.Resume) {
			return agent.Request{}, unsupported("resume", "backend/session cannot resume; caller must render history")
		}
		req.ResumeID = t.Resume.ID
	}
	if t.History != "" {
		req.Prompt = t.History + "\n\n" + t.Prompt
	}
	for i, endpoint := range t.MCP {
		if endpoint.URL == "" {
			return agent.Request{}, errors.New("MCP endpoint URL is empty")
		}
		req.Profile.MCP[servers[i]] = agent.MCPEntry{Type: "http", URL: endpoint.URL, BearerTokenEnv: endpoint.BearerTokenEnvironment}
	}
	return req, nil
}

// AllowedTools names each granted tool the way the backend identifies MCP
// tools, under every service server, so the allow list pins exactly the hosted
// tools. Bare names would match nothing. Core uses the scoped MCP registry to
// bound these tools on every supported backend.
func AllowedTools(servers, tools []string) []string {
	var allowed []string
	for _, server := range slices.Sorted(slices.Values(servers)) {
		for _, tool := range tools {
			allowed = append(allowed, "mcp__"+server+"__"+tool)
		}
	}
	return allowed
}

func allowedTools(backend string, servers, tools []string, skills bool) []string {
	allowed := AllowedTools(servers, tools)
	if skills && (backend == "" || backend == agent.AgentClaude) {
		allowed = append(allowed, skillTool)
	}
	return allowed
}
