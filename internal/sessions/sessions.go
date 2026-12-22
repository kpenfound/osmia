// Package sessions runs a turn's agent session through agentcore, in the
// sandbox this machine is configured with. It is the boundary between the
// service and the model: the session is given its view, its skills and one
// MCP endpoint that serves the turn's tools. What else it can reach is the
// sandbox's to say.
package sessions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/mcphost"
	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/sandbox"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/skills"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	serverName       = "osmia"
	tokenEnvironment = "OSMIA_MCP_TOKEN"
	scratch          = "work"
)

// Engine returns the address and release of the Dagger engine a session
// that executes code is given.
type Engine func(context.Context) (address, release string, err error)

type boundary interface {
	check(ctx context.Context, r agent.Runner) error
	reap(ctx context.Context, sessions string) error
	run(ctx context.Context, r agent.Runner, in invocation) (*agent.Result, error)
}

type invocation struct {
	request  agent.Request
	enter    func()
	grants   agent.Grants
	endpoint mcphost.Endpoint
	view     string
	writable bool
	execute  bool
	native   []string
	role     config.Role
}

// Runner runs sessions in one sandbox.
type Runner struct {
	// Directory holds one directory per session attempt.
	Directory string
	Skills    *skills.Manager
	// Confiner, when set, confines a confined session in place of the
	// operating system's own confinement.
	Confiner agent.Confiner

	provider  string
	boundary  boundary
	hostName  string
	builderID string
	native    *Runner
}

// New returns a runner of sessions in the sandbox cfg names, which keeps
// its files under root. Engine, when not nil, is the Dagger engine an sbx
// session that executes code is given.
func New(root string, cfg config.Sandbox, engine Engine) (*Runner, error) {
	r := &Runner{Directory: filepath.Join(root, "sessions"), Skills: skills.NewManager(filepath.Join(root, "skills")), provider: cfg.Provider}
	switch cfg.Provider {
	case config.SandboxSbx:
		r.boundary = sbx{engine: engine}
		if cfg.BuilderHost != "" {
			id, err := builderIdentity(root, cfg)
			if err != nil {
				return nil, fmt.Errorf("builder identity: %w", err)
			}
			r.builderID = id
			r.hostName = runtime.GOOS + "/" + cfg.BuilderHost
			cfg.Provider, cfg.BuilderHost = config.SandboxConfined, ""
			native, err := New(root, cfg, nil)
			if err != nil {
				return nil, err
			}
			native.Skills = r.Skills
			r.native = native
		}
	case config.SandboxConfined, config.SandboxNone:
		if _, err := agent.NewPolicy(agent.SandboxNone, agent.Grants{Env: cfg.Env}); err != nil {
			return nil, fmt.Errorf("sandbox.env: %w", err)
		}
		r.boundary = host{confined: cfg.Provider == config.SandboxConfined, cfg: cfg}
	default:
		return nil, fmt.Errorf("sandbox %q is not one this build runs sessions in", cfg.Provider)
	}
	return r, nil
}

func builderIdentity(root string, cfg config.Sandbox) (string, error) {
	path := filepath.Join(root, "builder-id")
	seed, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(root, 0700); err != nil {
			return "", err
		}
		seed = []byte(rand.Text())
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return "", err
		}
		_, err = f.Write(seed)
		if err = errors.Join(err, f.Close()); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if len(seed) < 16 {
		return "", errors.New("invalid builder-id")
	}
	policy, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(append(seed, policy...))), nil
}

// BuilderID binds native offers to this installation and its configured grants.
func (r *Runner) BuilderID() string { return r.builderID }

// BuilderHost names the optional, confined implementation environment.
func (r *Runner) BuilderHost() string { return r.hostName }

// Sandbox names the sandbox the runner's sessions run in.
func (r *Runner) Sandbox() string { return r.provider }

// Check reports whether this machine can run sessions in the runner's
// sandbox. It starts no agent.
func (r *Runner) Check(ctx context.Context) error {
	if err := os.MkdirAll(r.Directory, 0700); err != nil {
		return err
	}
	if r.native != nil {
		if err := r.native.Check(ctx); err != nil {
			return err
		}
		if err := CheckGit(ctx, config.SandboxConfined); err != nil {
			return err
		}
	}
	return r.boundary.check(ctx, r.runner())
}

// Reap removes what sessions of a stopped process left running. It must run
// before any session starts, so that everything it finds belongs to a
// process that is gone.
func (r *Runner) Reap(ctx context.Context) error {
	if r.native != nil {
		if err := r.native.Reap(ctx); err != nil {
			return err
		}
	}
	return r.boundary.reap(ctx, r.Directory)
}

func (r *Runner) runner() agent.Runner {
	return agent.Runner{
		SessionsDir: r.Directory, Skills: r.Skills, SkillMountDirs: []string{r.Skills.Dir},
		NamePrefix: "osmia", Confiner: r.Confiner, TokenPrices: codexPrices(),
	}
}

func nativeTools(backend string, t turns.Type, withSkills bool) []string {
	tools := []string{}
	shell := t.Writable && (t.Execute || t.Git) || !t.Writable && t.Commands
	switch backend {
	case agent.AgentClaude:
		tools = append(tools, "Read", "Glob", "Grep")
		if t.Writable {
			tools = append(tools, "Write", "Edit")
		}
		if shell {
			tools = append(tools, "Bash")
		}
		if withSkills {
			tools = append(tools, "Skill")
		}
		if t.Web {
			tools = append(tools, "WebSearch", "WebFetch")
		}
	case agent.AgentCodex:
		if t.Writable || shell {
			tools = append(tools, "apply_patch")
		}
		if shell {
			tools = append(tools, "shell")
		}
		if t.Web {
			tools = append(tools, "web_search")
		}
	}
	return tools
}

func server(req turns.Request, timing *handlerTiming) (*mcp.Server, error) {
	registry := mcphost.NewRegistry([]string{req.Type.Role}, mcphost.RejectRole, mcphost.RejectRole)
	for _, tool := range req.Tools {
		var schema map[string]any
		if err := json.Unmarshal(tool.Schema, &schema); err != nil || schema == nil {
			return nil, fmt.Errorf("tool %s has no object schema", tool.Name)
		}
		mcphost.AddTool(registry, &mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: schema},
			func(ctx context.Context, call *mcp.CallToolRequest, input map[string]any) (*mcp.CallToolResult, any, error) {
				raw, err := json.Marshal(input)
				if err != nil {
					return nil, nil, err
				}
				out, err := timing.call(ctx, tool, raw, call)
				if err != nil {
					return nil, nil, err
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
			}, req.Type.Role)
	}
	return registry.NewServer(req.Type.Role, mcp.Implementation{Name: serverName, Version: "1"})
}

func checkPolicy(p agent.Policy, grants agent.Grants, in invocation) error {
	problem := func(what string) error {
		return fmt.Errorf("the prepared sandbox does not match the turn's grant: %s", what)
	}
	switch {
	case !p.Reads(in.view) || p.Writes(in.view) != in.writable:
		return problem("its access to the view differs")
	case p.VCS != grants.VCS:
		return problem("its version control access differs")
	case p.Tools == nil || !slices.Equal(p.Tools, in.native):
		return problem("its built-in tools differ")
	case !slices.Equal(p.MCPServers, []string{serverName}):
		return problem("its MCP servers differ")
	}
	for _, mount := range grants.Mounts {
		if !p.Reads(mount.Path) || p.Writes(mount.Path) != (mount.Access == agent.ReadWrite) {
			return problem("its access to " + mount.Path + " differs")
		}
	}
	for _, name := range agent.VCSExecutables {
		if slices.Contains(p.DeniedExecutables, name) == grants.VCS {
			return problem("its permission to run " + name + " differs")
		}
	}
	return nil
}

// CheckGit verifies that the sandbox provides a usable Git executable.
func CheckGit(ctx context.Context, provider string) error {
	ctx, cancel := context.WithTimeout(ctx, sandbox.CheckTimeout)
	defer cancel()
	if provider == config.SandboxSbx {
		return sandbox.Host{}.CheckGit(ctx)
	}
	return exec.CommandContext(ctx, "git", "--version").Run()
}

// ProbeGit reports whether the machine can take Git turns and whether a
// temporary registry limit prevented the check.
func ProbeGit(ctx context.Context, provider string, log *slog.Logger) (available, limited bool) {
	err := CheckGit(ctx, provider)
	if err != nil && ctx.Err() == nil {
		log.Warn("machine cannot run Git turns", "error", err)
	}
	return err == nil, errors.Is(err, agent.ErrRegistryRateLimited)
}

// RetryGit retries a limited probe until it can establish Git support.
func RetryGit(ctx context.Context, provider string, log *slog.Logger) bool {
	for delay := 2 * time.Second; ; delay = min(2*delay, time.Minute) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		if available, limited := ProbeGit(ctx, provider, log); !limited {
			return available
		}
	}
}

// RegistryLimit describes a sandbox creation blocked by Docker Hub.
const RegistryLimit = "Docker Hub's pull rate limit holds back new sandboxes"

// Run runs one session to its end.
func (r *Runner) Run(ctx context.Context, req turns.Request) (turns.Result, error) {
	if req.BuilderHost != "" {
		if !turns.BuilderPlacement(req.Type.Name, req.Type.Role) || r.native == nil || r.hostName != req.BuilderHost {
			return turns.Result{}, fmt.Errorf("builder environment %q unavailable for %s", req.BuilderHost, req.Type.Name)
		}
		req.BuilderHost = ""
		return r.native.Run(ctx, req)
	}
	backend := req.Profile.Agent
	observed := sessiontiming.Observation{
		Placement: req.Placement, Client: "local", Sandbox: r.provider, Backend: backend,
		Batch: sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, NotRun: 1, Reason: sessiontiming.NoLaunch},
	}
	if req.Timing != nil {
		defer func() { req.Timing(observed) }()
	}
	if backend != agent.AgentClaude && backend != agent.AgentCodex {
		return turns.Result{}, fmt.Errorf("profile agent %q is not run yet; use claude or codex", backend)
	}
	view, err := filepath.EvalSymlinks(req.View)
	if err != nil {
		return turns.Result{}, err
	}
	if req.Type.UsesGit() {
		if err := CheckGit(ctx, r.provider); err != nil {
			if errors.Is(err, agent.ErrRegistryRateLimited) {
				return turns.Result{}, &turns.Limited{Profile: req.Role.Profile, Why: RegistryLimit}
			}
			return turns.Result{}, fmt.Errorf("the session needs Git: %w", err)
		}
		meta := filepath.Join(view, ".git")
		if info, err := os.Lstat(meta); err != nil || !info.IsDir() {
			return turns.Result{}, fmt.Errorf("no disposable Git repository in %s", view)
		}
		for _, file := range []string{"HEAD", "index"} {
			if info, err := os.Lstat(filepath.Join(meta, file)); err != nil || !info.Mode().IsRegular() {
				return turns.Result{}, fmt.Errorf("the disposable Git repository in %s lacks %s", view, file)
			}
		}
	}
	sessionDir, err := filepath.Abs(filepath.Join(r.Directory, fmt.Sprintf("%s-%d", req.Turn.ID, req.Turn.Attempt)))
	if err != nil {
		return turns.Result{}, err
	}
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		return turns.Result{}, err
	}
	if req.Type.UsesGit() && !req.Type.Writable {
		defer os.RemoveAll(sessionDir)
	}
	access := agent.ReadOnly
	if req.Type.Writable {
		access = agent.ReadWrite
	}
	env := map[string]string{}
	grants := agent.Grants{
		VCS:    req.Type.UsesGit(),
		Env:    []string{tokenEnvironment},
		Mounts: []agent.Mount{{Path: view, Access: access}, {Path: sessionDir, Access: agent.ReadOnly}},
	}
	if grants.VCS {
		grants.Env = append(grants.Env, "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM")
		env["GIT_CONFIG_GLOBAL"] = os.DevNull
		env["GIT_CONFIG_NOSYSTEM"] = "1"
	}
	prompt := req.Prompt
	workspace := vcs.Directory(view)
	if !req.Type.Writable {
		work := filepath.Join(sessionDir, scratch)
		if err := os.MkdirAll(work, 0700); err != nil {
			return turns.Result{}, err
		}
		grants.Mounts = append(grants.Mounts, agent.Mount{Path: work, Access: agent.ReadWrite})
		workspace = vcs.Directory(work)
		prompt = fmt.Sprintf("Your view is the read-only directory %s. The paths your task names are relative to it. You start in a separate, empty scratch directory.\n\n%s", view, prompt)
	}
	if len(req.Skills) != 0 {
		if err := os.MkdirAll(r.Skills.Dir, 0700); err != nil {
			return turns.Result{}, err
		}
		grants.Mounts = append(grants.Mounts, agent.Mount{Path: r.Skills.Dir, Access: agent.ReadOnly})
	}
	profile := agent.Profile{
		Name: req.Type.Role, Agent: backend, Model: req.Profile.Model, Effort: req.Profile.Effort, Timeout: req.Profile.Timeout.D(),
		Skills: slices.Clone(req.Skills),
	}
	for _, tool := range req.Tools {
		profile.AllowedTools = append(profile.AllowedTools, "mcp__"+serverName+"__"+tool.Name)
	}
	if len(req.Skills) != 0 && backend == agent.AgentClaude {
		profile.AllowedTools = append(profile.AllowedTools, "Skill")
	}
	if req.History != "" {
		prompt = "Earlier turns of this conversation:\n\n" + req.History + "\n\n---\n\n" + prompt
	}
	var usage store.Usage
	observed.Batch.NotRun = 0
	observed.Batch.Reason = ""
	run := func(t turns.Type, prompt string) (*agent.Result, error) {
		var timing *handlerTiming
		if req.Timing != nil && backend == agent.AgentCodex {
			timing = &handlerTiming{forwarded: req.Forwarded}
		}
		hosted, err := server(req, timing)
		if err != nil {
			observed.Batch.NotRun++
			observed.Batch.Reason = sessiontiming.NoLaunch
			return nil, err
		}
		endpoint, lease, err := mcphost.Start(ctx, hosted)
		if err != nil {
			observed.Batch.NotRun++
			return nil, fmt.Errorf("host the turn's tools: %w", err)
		}
		defer lease.Close()
		env[tokenEnvironment] = endpoint.Token
		native := nativeTools(backend, t, len(req.Skills) != 0)
		granted := grants
		granted.Mounts = slices.Clone(grants.Mounts)
		granted.Tools = append(slices.Clone(native), "mcp__"+serverName)
		var report *agent.InvocationTiming
		var onTiming func(agent.InvocationTiming)
		if req.Timing != nil {
			onTiming = func(found agent.InvocationTiming) { report = &found }
		}
		entered := false
		result, err := r.boundary.run(ctx, r.runner(), invocation{
			request: agent.Request{Name: req.Turn.ID, Profile: profile, Workspace: workspace, SystemPrompt: req.System, Prompt: prompt, Env: env, SessionDir: sessionDir, OnTiming: onTiming},
			enter:   func() { entered = true },
			grants:  granted, endpoint: endpoint, view: view, writable: t.Writable, execute: t.Writable && t.Execute, native: native, role: req.Role,
		})
		switch {
		case report != nil:
			reconciled, unmatched := timing.reconcile(*report)
			observed.Batch.Reports = append(observed.Batch.Reports, reconciled)
			observed.Unmatched = append(observed.Unmatched, unmatched...)
		case !entered || result == nil && (errors.Is(err, agent.ErrUnsupported) || errors.Is(err, agent.ErrNotGranted)):
			observed.Batch.NotRun++
		default:
			if result != nil {
				observed.Batch.Missing++
			}
			observed.Batch.Reason = sessiontiming.NoReport
			observed.Unmatched = append(observed.Unmatched, timing.unmatched()...)
		}
		usage = usage.Add(usageOf(result, err))
		return result, err
	}
	result, err := run(req.Type, prompt)
	if err != nil && req.Type.Web && (errors.Is(err, agent.ErrUnsupported) || errors.Is(err, agent.ErrNotGranted)) {
		reduced := req.Type
		reduced.Web = false
		result, err = run(reduced, turns.NoWeb+prompt)
	}
	if observed.Batch.NotRun > 0 && len(observed.Batch.Reports) == 0 && observed.Batch.Missing == 0 {
		observed.Batch.Reason = sessiontiming.NoLaunch
	}
	if errors.Is(err, agent.ErrRegistryRateLimited) {
		return turns.Result{Usage: usage}, &turns.Limited{Profile: req.Role.Profile, Why: RegistryLimit}
	}
	if err != nil {
		return turns.Result{Usage: usage}, err
	}
	out := turns.Result{Reply: result.ResultText, Session: result.ClaudeID, Backend: backend, CostUSD: result.CostUSD, Usage: usage}
	if until, limited := result.SessionLimited(); limited {
		return out, &turns.Limited{Profile: req.Role.Profile, Until: until, Why: "the provider's usage limit was reached"}
	}
	if result.IsError {
		return out, fmt.Errorf("the session ended in error: %s", firstNonEmpty(result.ErrorSubtype, "unknown"))
	}
	return out, nil
}

func usageOf(result *agent.Result, err error) store.Usage {
	switch {
	case result != nil && result.UsageKnown:
		u := result.Usage
		return store.Usage{Input: u.Input, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Output: u.Output, Sessions: 1}
	case result == nil && (errors.Is(err, agent.ErrUnsupported) || errors.Is(err, agent.ErrNotGranted)):
		return store.Usage{}
	default:
		return store.Usage{Sessions: 1, Unreported: 1}
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
