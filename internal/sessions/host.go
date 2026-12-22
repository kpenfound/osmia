package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/config"
)

const root = string(filepath.Separator)

var agentFiles = map[string][]string{
	agent.AgentClaude: {".claude", ".claude.json"},
	agent.AgentCodex:  {".codex"},
}

type host struct {
	confined bool
	cfg      config.Sandbox
}

func (host) reap(context.Context, string) error { return nil }

func expand(path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, rest)
	}
	return filepath.Abs(path)
}

func (h host) mounts(backend string) ([]agent.Mount, error) {
	var out []agent.Mount
	add := func(paths []string, access agent.Access, field string) error {
		for _, path := range paths {
			resolved, err := expand(path)
			if err != nil {
				return err
			}
			if _, err := os.Stat(resolved); err != nil {
				return fmt.Errorf("sandbox.%s names %s, which this machine does not have", field, path)
			}
			out = append(out, agent.Mount{Path: resolved, Access: access})
		}
		return nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range agentFiles[backend] {
			if path := filepath.Join(home, name); exists(path) {
				out = append(out, agent.Mount{Path: path, Access: agent.ReadWrite})
			}
		}
	}
	if err := add(h.cfg.Read, agent.ReadOnly, "read"); err != nil {
		return nil, err
	}
	return out, add(h.cfg.Write, agent.ReadWrite, "write")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (h host) environment(backend string) []string {
	names := append([]string{"PATH", "HOME"}, agent.AgentCredentials[backend]...)
	return append(names, h.cfg.Env...)
}

func (h host) check(ctx context.Context, r agent.Runner) error {
	if !h.confined {
		return nil
	}
	for _, backend := range config.Agents {
		mounts, err := h.mounts(backend)
		if err != nil {
			return err
		}
		grants := agent.Grants{Env: h.environment(backend), Tools: []string{"Read"}, Mounts: append([]agent.Mount{{Path: r.SessionsDir, Access: agent.ReadOnly}}, mounts...)}
		session, err := agent.NewHostNone(r).Prepare(ctx, grants)
		if errors.Is(err, agent.ErrUnsupported) {
			return fmt.Errorf("this machine cannot confine a session: %w", err)
		}
		if err != nil {
			return err
		}
		session.Release(ctx)
	}
	return nil
}

func (h host) run(ctx context.Context, r agent.Runner, in invocation) (*agent.Result, error) {
	backend := in.request.Profile.Agent
	request, grants := in.request, in.grants
	request.Profile.Sandbox = agent.SandboxNone
	request.Profile.MCP = map[string]agent.MCPEntry{serverName: {Type: "http", URL: in.endpoint.URL, BearerTokenEnv: tokenEnvironment}}
	grants.Env = append(grants.Env, h.environment(backend)...)
	if !h.confined {
		grants.Mounts, grants.VCS = []agent.Mount{{Path: root, Access: agent.ReadWrite}}, true
		request.Profile.VCSAccess, request.Grants = true, &grants
		in.enter()
		return r.Run(ctx, request)
	}
	temporary := filepath.Join(request.SessionDir, "tmp")
	if err := os.MkdirAll(temporary, 0700); err != nil {
		return nil, err
	}
	extra, err := h.mounts(backend)
	if err != nil {
		return nil, err
	}
	grants.Env = append(grants.Env, "TMPDIR")
	grants.Mounts = append(append(grants.Mounts, agent.Mount{Path: temporary, Access: agent.ReadWrite}), extra...)
	request.Env["TMPDIR"] = temporary
	session, err := agent.NewHostNone(r).Prepare(ctx, grants)
	if err != nil {
		return nil, err
	}
	defer session.Release(context.WithoutCancel(ctx))
	p := session.Policy()
	if p.Sandbox != agent.SandboxNone {
		return nil, fmt.Errorf("the prepared sandbox does not match the turn's grant: it is not a confined host session")
	}
	if err := checkPolicy(p, grants, in); err != nil {
		return nil, err
	}
	request.Grants = &grants
	in.enter()
	return session.Run(ctx, request)
}
