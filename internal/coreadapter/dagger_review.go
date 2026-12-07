package coreadapter

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/mcphost"
	"github.com/kpenfound/agentcore/vcs"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	daggerReviewConfig    = "OSMIA_DAGGER_REVIEW_CONFIG"
	daggerReviewEngine    = "OSMIA_DAGGER_REVIEW_ENGINE"
	daggerReviewWorkspace = "OSMIA_DAGGER_REVIEW_WORKSPACE"
	daggerReviewMCPIP     = "OSMIA_DAGGER_REVIEW_MCP_IP"
)

var reviewEngine = regexp.MustCompile(`^container\+(podman|docker)://[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type brokeredReviewer interface {
	RunDaggerReview(context.Context, agent.Request) (*agent.Result, error)
}

// RunDaggerReview runs a review with the agentcore brokered Dagger backend.
func (e CoreEngine) RunDaggerReview(ctx context.Context, req agent.Request) (*agent.Result, error) {
	return e.Runner.Run(ctx, req)
}

func daggerReviewIP() (netip.Addr, error) {
	ip, err := netip.ParseAddr(os.Getenv(daggerReviewMCPIP))
	if err != nil || !ip.IsPrivate() || ip.Zone() != "" {
		return netip.Addr{}, unsupported("Dagger reviewer", daggerReviewMCPIP+" must be a private IP on the engine's dedicated network")
	}
	return ip, nil
}

func daggerReviewTransport() (CoreTransport, error) {
	ip, err := daggerReviewIP()
	if err != nil {
		return CoreTransport{}, err
	}
	return CoreTransport{Serve: func(ctx context.Context, server *mcp.Server) (mcphost.Endpoint, mcphost.Lease, error) {
		return mcphost.StartOn(ctx, server, net.JoinHostPort(ip.String(), "0"))
	}}, nil
}

func (e CoreExecutor) checkDaggerReview(iso Isolation, settings ExecutionSettings) error {
	if _, ok := e.Runner.(brokeredReviewer); !ok {
		return unsupported("Dagger reviewer", "the executor does not run brokered Dagger turns")
	}
	if settings.Mode != agent.SandboxNone || settings.Dagger != nil || settings.DaggerCloudTokenEnv != "" || len(settings.Skills) != 0 ||
		iso.Workspace.Access != ReadOnly || iso.Capabilities.WriteFiles || iso.Capabilities.Execute || iso.Capabilities.Network || iso.Capabilities.Web {
		return unsupported("Dagger reviewer", "requires a read-only view, no sandbox, skills, web or execution grants")
	}
	if !filepath.IsAbs(os.Getenv(daggerReviewWorkspace)) || !filepath.IsAbs(os.Getenv(daggerReviewConfig)) || !reviewEngine.MatchString(os.Getenv(daggerReviewEngine)) {
		return unsupported("Dagger reviewer", fmt.Sprintf("requires absolute %s and %s paths and a dedicated local container in %s", daggerReviewConfig, daggerReviewWorkspace, daggerReviewEngine))
	}
	_, err := daggerReviewIP()
	return err
}

func (e CoreExecutor) runDaggerReview(ctx context.Context, req agent.Request) (*agent.Result, error) {
	if req.Profile.Name != "reviewer" || req.Profile.Agent != agent.AgentDagger || req.ResumeID != "" || req.CostCapUSD != 0 || req.Profile.MaxTurns != 0 || req.Profile.Effort != "" ||
		req.Workspace == nil || req.Workspace.Directory() != e.Required.Workspace.Directory || !maps.Equal(req.Env, e.Required.Environment) || len(req.Profile.MCP) != 1 {
		return nil, unsupported("Dagger reviewer", "request differs from the brokered reviewer grant")
	}
	ip, err := daggerReviewIP()
	if err != nil {
		return nil, err
	}
	var server string
	for name, endpoint := range req.Profile.MCP {
		u, parseErr := url.Parse(endpoint.URL)
		if parseErr != nil || u.Scheme != "http" || u.Hostname() != ip.String() || u.Port() == "" || u.Path != mcphost.EndpointPath ||
			endpoint.BearerTokenEnv != TokenEnvironment || req.Env[TokenEnvironment] == "" {
			return nil, unsupported("Dagger reviewer", "requires the turn's authenticated MCP endpoint on the dedicated network")
		}
		server = name
	}
	workspace := os.Getenv(daggerReviewWorkspace)
	env := map[string]string{
		"DAGGER_CONFIG":           os.Getenv(daggerReviewConfig),
		agent.EnvDaggerRunnerHost: os.Getenv(daggerReviewEngine),
		TokenEnvironment:          req.Env[TokenEnvironment],
	}
	for _, key := range []string{"PATH", "HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME"} {
		if value, ok := os.LookupEnv(key); ok {
			env[key] = value
		}
	}
	if err := os.MkdirAll(req.SessionDir, 0o700); err != nil {
		return nil, err
	}
	if err := refreshStart(ctx); err != nil {
		return nil, err
	}
	return e.Runner.(brokeredReviewer).RunDaggerReview(ctx, agent.Request{
		Name: req.Name, SessionDir: req.SessionDir, Prompt: req.Prompt,
		SystemPrompt: req.SystemPrompt + "\n\nAfter a verdict is recorded, end with one plain-text sentence. The sentence is not a verdict.",
		Workspace:    vcs.Directory(workspace), Env: env,
		Profile: agent.Profile{Name: req.Profile.Name, Agent: agent.AgentDagger, Model: req.Profile.Model, Timeout: req.Profile.Timeout, MCP: req.Profile.MCP},
		Grants:  &agent.Grants{Env: slices.Sorted(maps.Keys(env)), Tools: []string{agent.ToolsAll, "mcp__" + server}, Mounts: []agent.Mount{{Path: workspace, Access: agent.ReadOnly}}},
	})
}
