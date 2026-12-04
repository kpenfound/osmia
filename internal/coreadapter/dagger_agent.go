package coreadapter

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/kpenfound/agentcore/agent"
)

// DaggerBackend selects a native MCP-only Dagger turn.
const DaggerBackend = "dagger"

// DaggerMCPProvider prepares the exact tools on one per-turn Osmia server.
type DaggerMCPProvider interface {
	DaggerMCPEnforcer(name, endpoint, token string, tools []string) agent.Enforcer
}

func (e CoreEngine) DaggerMCPEnforcer(name, endpoint, token string, tools []string) agent.Enforcer {
	if engine, ok := any(e.Runner).(DaggerMCPProvider); ok {
		return engine.DaggerMCPEnforcer(name, endpoint, token, tools)
	}
	return nil
}

func (e CoreExecutor) runDagger(ctx context.Context, req agent.Request, settings ExecutionSettings) (_ *agent.Result, runErr error) {
	iso := e.Required
	if settings.Mode != agent.SandboxNone || settings.Image != "" || settings.CPUs != 0 || settings.Memory != "" || settings.RunsDagger() || len(settings.Skills) != 0 {
		return nil, unsupported("Dagger execution", "native Dagger cannot take a sandbox, an engine grant or packaged skills")
	}
	if req.Workspace == nil || req.Workspace.Directory() != iso.Workspace.Directory || req.Workspace.VCS() != nil || !maps.Equal(req.Env, iso.Environment) ||
		req.Grants != nil || req.HostMCP != nil || req.Profile.Sandbox != "" || req.Profile.ContainerUseEnvironment != "" || req.Profile.VCSAccess ||
		req.Profile.SandboxImage != "" || req.Profile.SandboxCPUs != 0 || req.Profile.SandboxMemory != "" || req.Profile.Confine ||
		len(req.VCSEnv)+len(req.VCSContainerEnv)+len(req.VCSContainerPath)+len(req.ContainerEnv)+len(req.Profile.Skills)+len(req.Profile.SandboxDomains) != 0 || req.Profile.Dagger != nil || req.SessionDir == "" {
		return nil, unsupported("Dagger execution", "request differs from the service view")
	}
	if req.ResumeID != "" || req.CostCapUSD != 0 {
		return nil, unsupported("Dagger execution", "resume and dollar cost caps are unavailable")
	}
	const name = "osmia_0"
	entry, present := req.Profile.MCP[name]
	token := req.Env[TokenEnvironment]
	if !present || len(req.Profile.MCP) != 1 || entry.Type != "http" || entry.BearerTokenEnv != TokenEnvironment || token == "" || entry.Command != "" || len(entry.Args)+len(entry.Env)+len(entry.Headers)+len(entry.EnvVars) != 0 ||
		!slices.Equal(req.Profile.AllowedTools, AllowedTools([]string{name}, iso.Capabilities.Tools)) {
		return nil, unsupported("MCP", "native Dagger requires the turn's exact service tool list and authenticated endpoint")
	}
	provider, ok := e.Runner.(DaggerMCPProvider)
	if !ok {
		return nil, unsupported("Dagger execution", "execution engine has no scoped Dagger support")
	}
	enforcer := provider.DaggerMCPEnforcer(name, entry.URL, token, iso.Capabilities.Tools)
	if enforcer == nil {
		return nil, unsupported("Dagger execution", "agentcore does not provide a scoped Dagger enforcer")
	}
	access := agent.ReadOnly
	if iso.Workspace.Access == ReadWrite {
		access = agent.ReadWrite
	}
	grants := agent.Grants{Mounts: []agent.Mount{{Path: iso.Workspace.Directory, Access: access}}, Tools: []string{"mcp__" + name}}
	session, err := enforcer.Prepare(ctx, grants)
	if err != nil {
		return nil, refusal(err)
	}
	defer func() { runErr = errors.Join(runErr, session.Release(context.WithoutCancel(ctx))) }()
	policy := session.Policy()
	if err := checkDaggerPolicy(policy, grants, e.Pinned, name, iso.Capabilities.Tools); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(req.SessionDir, 0o700); err != nil {
		return nil, err
	}
	req.Env = nil
	req.Profile.MCP = nil
	req.Profile.AllowedTools = nil
	if iso.Capabilities.Web {
		req.Prompt = webUnavailable + "\n\n" + req.Prompt
	}
	if iso.Capabilities.Execute {
		req.Prompt = "This Dagger turn has no shell. Use file tools for edits; the service runs the candidate checks.\n\n" + req.Prompt
	}
	result, err := session.Run(ctx, req)
	return result, refusal(err)
}

func checkDaggerPolicy(policy agent.Policy, grants agent.Grants, pinned []string, server string, tools []string) error {
	scoped, ok := any(policy).(interface{ ExactMCPTools(string) []string })
	if !ok || !slices.Equal(slices.Sorted(slices.Values(scoped.ExactMCPTools(server))), slices.Sorted(slices.Values(tools))) ||
		policy.Agent != DaggerBackend || policy.Sandbox != agent.SandboxNone || policy.Image != "" || policy.VCS || policy.DaggerEngine != "" || len(policy.HostServers) != 0 || len(policy.Env) != 0 || len(policy.System) != 0 || len(policy.Binds) != 0 ||
		policy.Tools == nil || len(policy.Tools) != 0 || !slices.Equal(policy.MCPServers, []string{server}) || len(policy.Mounts) != 1 {
		return unsupported("Dagger session policy", "scope differs from the service grant")
	}
	mount := grants.Mounts[0]
	path, err := filepath.EvalSymlinks(mount.Path)
	if err != nil || policy.Mounts[0].Path != path || policy.Mounts[0].Access != mount.Access {
		return unsupported("Dagger session policy", "view differs from the service grant")
	}
	for _, dir := range pinned {
		if policy.Writes(dir) {
			return unsupported("Dagger session policy", "pinned revision "+dir+" is writable")
		}
	}
	return nil
}
