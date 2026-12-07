package coreadapter

import (
	"context"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/mcphost"
	"github.com/kpenfound/agentcore/vcs"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const daggerMCPIP = "OSMIA_DAGGER_MCP_IP"

var tailnetIPv4 = netip.MustParsePrefix("100.64.0.0/10")

// DaggerAgentSettings selects the service's Dagger engine and an empty workspace for agent turns.
type DaggerAgentSettings struct {
	Engine    string
	Workspace string
}

type daggerAgentRunner interface {
	RunDaggerAgent(context.Context, agent.Request) (*agent.Result, error)
}

// RunDaggerAgent runs a Dagger agent through agentcore.
func (e CoreEngine) RunDaggerAgent(ctx context.Context, req agent.Request) (*agent.Result, error) {
	return e.Runner.Run(ctx, req)
}

func daggerAgentIP() (netip.Addr, error) {
	ip, err := netip.ParseAddr(os.Getenv(daggerMCPIP))
	if err != nil || (!ip.IsPrivate() && !tailnetIPv4.Contains(ip)) || ip.Zone() != "" {
		return netip.Addr{}, unsupported("Dagger MCP", daggerMCPIP+" must be a private IP on the service host that the configured engine can reach")
	}
	return ip, nil
}

func daggerAgentTransport() (CoreTransport, error) {
	ip, err := daggerAgentIP()
	if err != nil {
		return CoreTransport{}, err
	}
	return CoreTransport{Serve: func(ctx context.Context, server *mcp.Server) (mcphost.Endpoint, mcphost.Lease, error) {
		return mcphost.StartOn(ctx, server, net.JoinHostPort(ip.String(), "0"))
	}}, nil
}

func (e CoreExecutor) checkDaggerAgent(settings ExecutionSettings) error {
	if _, ok := e.Runner.(daggerAgentRunner); !ok {
		return unsupported("Dagger agent", "the executor does not run Dagger agents")
	}
	if settings.Mode != agent.SandboxNone || settings.Dagger != nil || settings.DaggerCloudTokenEnv != "" {
		return unsupported("Dagger agent", "requires sandbox none")
	}
	if !filepath.IsAbs(settings.DaggerAgent.Workspace) || agent.CheckDaggerEngine(settings.DaggerAgent.Engine) != nil {
		return unsupported("Dagger agent", "requires the configured service engine and an absolute workspace path")
	}
	_, err := daggerAgentIP()
	return err
}

func (e CoreExecutor) runDaggerAgent(ctx context.Context, req agent.Request, settings DaggerAgentSettings) (*agent.Result, error) {
	if req.Profile.Name == "" || req.Profile.Name == "session" || req.Profile.Agent != agent.AgentDagger || req.ResumeID != "" || req.CostCapUSD != 0 || req.Profile.MaxTurns != 0 || req.Profile.Effort != "" ||
		req.Workspace == nil || req.Workspace.Directory() != e.Required.Workspace.Directory || !maps.Equal(req.Env, e.Required.Environment) || len(req.Profile.MCP) != 1 {
		return nil, unsupported("Dagger agent", "request differs from the turn's grant")
	}
	ip, err := daggerAgentIP()
	if err != nil {
		return nil, err
	}
	var server string
	for name, endpoint := range req.Profile.MCP {
		u, parseErr := url.Parse(endpoint.URL)
		if parseErr != nil || u.Scheme != "http" || u.Hostname() != ip.String() || u.Port() == "" || u.Path != mcphost.EndpointPath ||
			endpoint.BearerTokenEnv != TokenEnvironment || req.Env[TokenEnvironment] == "" {
			return nil, unsupported("Dagger agent", "requires the turn's authenticated Osmia MCP endpoint")
		}
		server = name
	}
	config := os.Getenv("DAGGER_CONFIG")
	if config == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		config = filepath.Join(dir, "dagger", "config.toml")
	}
	env := map[string]string{
		"DAGGER_CONFIG":           config,
		DaggerEngineEnvironment:   settings.Engine,
		agent.EnvDaggerRunnerHost: settings.Engine,
		TokenEnvironment:          req.Env[TokenEnvironment],
	}
	for _, key := range []string{"PATH", "HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "DAGGER_X_RELEASE"} {
		if value, ok := os.LookupEnv(key); ok {
			env[key] = value
		}
	}
	if dockerHost := os.Getenv("DOCKER_HOST"); strings.HasPrefix(settings.Engine, "docker-container://") && dockerHost != "" {
		env["DOCKER_HOST"] = dockerHost
	}
	if err := os.MkdirAll(settings.Workspace, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(req.SessionDir, 0o700); err != nil {
		return nil, err
	}
	if err := refreshStart(ctx); err != nil {
		return nil, err
	}
	return e.Runner.(daggerAgentRunner).RunDaggerAgent(ctx, agent.Request{
		Name: req.Name, SessionDir: req.SessionDir, Prompt: req.Prompt,
		SystemPrompt: req.SystemPrompt + "\n\nYour Dagger workspace starts empty. Use Osmia's scoped tools for the service view. After an outcome tool records your result, end with one plain-text sentence. The sentence does not record an outcome.",
		Workspace:    vcs.Directory(settings.Workspace), Env: env,
		Profile: agent.Profile{Name: req.Profile.Name, Agent: agent.AgentDagger, Model: req.Profile.Model, Timeout: req.Profile.Timeout, MCP: req.Profile.MCP},
		Grants:  &agent.Grants{Env: slices.Sorted(maps.Keys(env)), Tools: []string{agent.ToolsAll, "mcp__" + server}, Mounts: []agent.Mount{{Path: settings.Workspace, Access: agent.ReadOnly}}},
	})
}
