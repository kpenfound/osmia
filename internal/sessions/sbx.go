package sessions

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/procs"
	"github.com/kpenfound/osmia/internal/sandbox"
)

const sandboxHost = "host.docker.internal"

type sbx struct {
	engine Engine
}

func (sbx) check(context.Context, agent.Runner) error {
	if _, err := exec.LookPath(agent.SandboxCLI); err != nil {
		return fmt.Errorf("the sbx command of Docker Sandboxes is not installed: %w", err)
	}
	return nil
}

func (sbx) reap(ctx context.Context, sessions string) error {
	return procs.CleanSandboxes(ctx, agent.SandboxCLI, sessions)
}

func (s sbx) run(ctx context.Context, r agent.Runner, in invocation) (*agent.Result, error) {
	port, err := strconv.Atoi(in.endpoint.Port)
	if err != nil {
		return nil, fmt.Errorf("the turn's tool endpoint has no port: %s", in.endpoint.URL)
	}
	backend := in.request.Profile.Agent
	grants, profile := in.grants, in.request.Profile
	grants.HostServers = []agent.HostServer{{Name: serverName, Port: port}}
	profile.Sandbox, profile.SandboxImage, profile.SandboxCPUs, profile.SandboxMemory = agent.SandboxSbx, sandbox.Template, in.role.CPUs, in.role.Memory
	profile.MCP = map[string]agent.MCPEntry{serverName: {Type: "http", URL: in.endpoint.Via(sandboxHost), BearerTokenEnv: tokenEnvironment}}
	if in.execute && s.engine != nil {
		engine, release, err := s.engine(ctx)
		if err != nil {
			return nil, err
		}
		if !grants.VCS {
			if out, err := exec.CommandContext(ctx, "git", "init", "--quiet", "--template=", in.view).CombinedOutput(); err != nil {
				return nil, fmt.Errorf("prepare the view for Dagger: %s: %w", strings.TrimSpace(string(out)), err)
			}
			grants.Mounts[0].EmptyRepository = true
		}
		profile.Dagger = &agent.Dagger{Engine: engine, Version: release}
		grants.DaggerEngine = engine
	}
	session, err := agent.NewSbx(r, backend, sandbox.Template).Prepare(ctx, grants)
	if err != nil {
		return nil, err
	}
	defer session.Release(context.WithoutCancel(ctx))
	p := session.Policy()
	switch {
	case p.Sandbox != agent.SandboxSbx || p.Image != sandbox.Template || p.Agent != backend:
		return nil, fmt.Errorf("the prepared sandbox does not match the turn's grant: it is not the Osmia sandbox template for %s", backend)
	case p.DaggerEngine != grants.DaggerEngine || !slices.Equal(p.HostServers, grants.HostServers):
		return nil, fmt.Errorf("the prepared sandbox does not match the turn's grant: its host services differ")
	}
	if err := checkPolicy(p, grants, in); err != nil {
		return nil, err
	}
	request := in.request
	request.Profile, request.Grants = profile, &grants
	in.enter()
	return session.Run(ctx, request)
}
