// Package sessions runs a turn's agent session in a Docker Sandbox through
// agentcore. It is the boundary between the service and the model: the
// session is given its view, its skills, one MCP endpoint that serves the
// turn's tools, and nothing else.
package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/procs"
	"github.com/kpenfound/agentcore/mcphost"
	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/sandbox"
	"github.com/kpenfound/osmia/internal/skills"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	serverName       = "osmia"
	tokenEnvironment = "OSMIA_MCP_TOKEN"
	sandboxHost      = "host.docker.internal"
	scratch          = "work"
)

// Sbx runs sessions in Docker Sandboxes.
type Sbx struct {
	// Directory holds one directory per session attempt.
	Directory string
	Skills    *skills.Manager
	// Engine, when set, returns the address and release of the Dagger engine
	// a session that executes code is given.
	Engine func(context.Context) (address, release string, err error)
}

// New returns a runner of sandbox sessions that keeps its files under root.
func New(root string) *Sbx {
	return &Sbx{Directory: filepath.Join(root, "sessions"), Skills: skills.NewManager(filepath.Join(root, "skills"))}
}

// Reap removes the sandboxes that sessions of a stopped process left
// running. It must run before any session starts, so that every sandbox it
// finds belongs to a process that is gone.
func (s *Sbx) Reap(ctx context.Context) error {
	return procs.CleanSandboxes(ctx, agent.SandboxCLI, s.Directory)
}

func (s *Sbx) runner() agent.Runner {
	return agent.Runner{SessionsDir: s.Directory, Skills: s.Skills, SkillMountDirs: []string{s.Skills.Dir}, NamePrefix: "osmia"}
}

func nativeTools(backend string, t turns.Type, withSkills bool) []string {
	tools := []string{}
	switch backend {
	case agent.AgentClaude:
		tools = append(tools, "Read", "Glob", "Grep")
		if t.Writable {
			tools = append(tools, "Write", "Edit")
			if t.Execute {
				tools = append(tools, "Bash")
			}
		}
		if withSkills {
			tools = append(tools, "Skill")
		}
		if t.Web {
			tools = append(tools, "WebSearch", "WebFetch")
		}
	case agent.AgentCodex:
		if t.Writable {
			tools = append(tools, "apply_patch")
			if t.Execute {
				tools = append(tools, "shell")
			}
		}
		if t.Web {
			tools = append(tools, "web_search")
		}
	}
	return tools
}

func server(req turns.Request) (*mcp.Server, error) {
	registry := mcphost.NewRegistry([]string{req.Type.Role}, mcphost.RejectRole, mcphost.RejectRole)
	for _, tool := range req.Tools {
		var schema map[string]any
		if err := json.Unmarshal(tool.Schema, &schema); err != nil || schema == nil {
			return nil, fmt.Errorf("tool %s has no object schema", tool.Name)
		}
		mcphost.AddTool(registry, &mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: schema},
			func(ctx context.Context, _ *mcp.CallToolRequest, input map[string]any) (*mcp.CallToolResult, any, error) {
				raw, err := json.Marshal(input)
				if err != nil {
					return nil, nil, err
				}
				out, err := tool.Call(ctx, raw)
				if err != nil {
					return nil, nil, err
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
			}, req.Type.Role)
	}
	return registry.NewServer(req.Type.Role, mcp.Implementation{Name: serverName, Version: "1"})
}

func checkPolicy(p agent.Policy, grants agent.Grants, backend, view string, writable bool, native []string) error {
	problem := func(what string) error {
		return fmt.Errorf("the prepared sandbox does not match the turn's grant: %s", what)
	}
	switch {
	case p.Sandbox != agent.SandboxSbx || p.Image != sandbox.Template || p.Agent != backend:
		return problem("it is not the Osmia sandbox template for " + backend)
	case p.DaggerEngine != grants.DaggerEngine || !slices.Equal(p.HostServers, grants.HostServers):
		return problem("its host services differ")
	case !p.Reads(view) || p.Writes(view) != writable:
		return problem("its access to the view differs")
	case p.VCS:
		return problem("it grants version control")
	case p.Tools == nil || !slices.Equal(p.Tools, native):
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
		if !slices.Contains(p.DeniedExecutables, name) {
			return problem("it does not deny " + name)
		}
	}
	return nil
}

// Run runs one session to its end.
func (s *Sbx) Run(ctx context.Context, req turns.Request) (turns.Result, error) {
	backend := req.Profile.Agent
	if backend != agent.AgentClaude && backend != agent.AgentCodex {
		return turns.Result{}, fmt.Errorf("profile agent %q is not run yet; use claude or codex", backend)
	}
	view, err := filepath.EvalSymlinks(req.View)
	if err != nil {
		return turns.Result{}, err
	}
	sessionDir, err := filepath.Abs(filepath.Join(s.Directory, fmt.Sprintf("%s-%d", req.Turn.ID, req.Turn.Attempt)))
	if err != nil {
		return turns.Result{}, err
	}
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		return turns.Result{}, err
	}
	hosted, err := server(req)
	if err != nil {
		return turns.Result{}, err
	}
	endpoint, lease, err := mcphost.Start(ctx, hosted)
	if err != nil {
		return turns.Result{}, fmt.Errorf("host the turn's tools: %w", err)
	}
	defer lease.Close()
	address, err := url.Parse(endpoint.URL)
	if err != nil {
		return turns.Result{}, err
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		return turns.Result{}, fmt.Errorf("the turn's tool endpoint has no port: %s", endpoint.URL)
	}
	runner := s.runner()
	var skillDirs []string
	if len(req.Skills) != 0 {
		if err := os.MkdirAll(s.Skills.Dir, 0700); err != nil {
			return turns.Result{}, err
		}
		skillDirs = []string{s.Skills.Dir}
	}
	env := map[string]string{tokenEnvironment: endpoint.Token}
	access := agent.ReadOnly
	if req.Type.Writable {
		access = agent.ReadWrite
	}
	grants := agent.Grants{
		Env:         []string{tokenEnvironment},
		Mounts:      []agent.Mount{{Path: view, Access: access}, {Path: sessionDir, Access: agent.ReadOnly}},
		HostServers: []agent.HostServer{{Name: serverName, Port: port}},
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
	for _, dir := range skillDirs {
		grants.Mounts = append(grants.Mounts, agent.Mount{Path: dir, Access: agent.ReadOnly})
	}
	profile := agent.Profile{
		Name: req.Type.Role, Agent: backend, Model: req.Profile.Model, Effort: req.Profile.Effort, Timeout: req.Profile.Timeout.D(),
		Sandbox: agent.SandboxSbx, SandboxImage: sandbox.Template, SandboxCPUs: req.Role.CPUs, SandboxMemory: req.Role.Memory,
		MCP:    map[string]agent.MCPEntry{serverName: {Type: "http", URL: endpoint.Via(sandboxHost), BearerTokenEnv: tokenEnvironment}},
		Skills: slices.Clone(req.Skills),
	}
	if req.Type.Execute && s.Engine != nil {
		engine, release, err := s.Engine(ctx)
		if err != nil {
			return turns.Result{}, err
		}
		if out, err := exec.CommandContext(ctx, "git", "init", "--quiet", "--template=", view).CombinedOutput(); err != nil {
			return turns.Result{}, fmt.Errorf("prepare the view for Dagger: %s: %w", strings.TrimSpace(string(out)), err)
		}
		profile.Dagger = &agent.Dagger{Engine: engine, Version: release}
		grants.DaggerEngine, grants.Mounts[0].EmptyRepository = engine, true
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
	run := func(t turns.Type, prompt string) (*agent.Result, error) {
		native := nativeTools(backend, t, len(req.Skills) != 0)
		granted := grants
		granted.Tools = append(slices.Clone(native), "mcp__"+serverName)
		session, err := agent.NewSbx(runner, backend, sandbox.Template).Prepare(ctx, granted)
		if err != nil {
			return nil, err
		}
		defer session.Release(context.WithoutCancel(ctx))
		if err := checkPolicy(session.Policy(), granted, backend, view, t.Writable, native); err != nil {
			return nil, err
		}
		result, err := session.Run(ctx, agent.Request{Name: req.Turn.ID, Profile: profile, Workspace: workspace, SystemPrompt: req.System, Prompt: prompt, Env: env, SessionDir: sessionDir, Grants: &granted})
		usage = usage.Add(invocation(result, err))
		return result, err
	}
	result, err := run(req.Type, prompt)
	if err != nil && req.Type.Web && (errors.Is(err, agent.ErrUnsupported) || errors.Is(err, agent.ErrNotGranted)) {
		reduced := req.Type
		reduced.Web = false
		result, err = run(reduced, "Web search and page fetching are not available on this turn. Work without them, and cite no URL you did not read.\n\n"+prompt)
	}
	if errors.Is(err, agent.ErrRegistryRateLimited) {
		return turns.Result{Usage: usage}, &turns.Limited{Profile: req.Role.Profile, Why: "Docker Hub's pull rate limit holds back new sandboxes"}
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

func invocation(result *agent.Result, err error) store.Usage {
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
