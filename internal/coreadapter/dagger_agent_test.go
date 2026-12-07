package coreadapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent"
)

type reviewRunner struct {
	CoreEngine
	run func(agent.Request) (*agent.Result, error)
}

func (r reviewRunner) RunDaggerAgent(_ context.Context, req agent.Request) (*agent.Result, error) {
	return r.run(req)
}

func TestDaggerAgentUsesTheServiceEngineAndOnlyAnEmptyWorkspace(t *testing.T) {
	scratch, view := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(view, "candidate.go"), []byte("package fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DAGGER_CONFIG", filepath.Join(t.TempDir(), "dagger.toml"))
	t.Setenv("DOCKER_HOST", "tcp://fixture-host:2375")
	t.Setenv(daggerMCPIP, "100.105.98.1")
	const engineAddress = "docker-container://osmia-dagger-engine"
	t.Setenv("GITHUB_TOKEN", "must-not-reach-review")
	iso := Isolation{Workspace: Workspace{Directory: view, Access: ReadOnly}, Environment: map[string]string{TokenEnvironment: "fixture-bearer"},
		Capabilities: Capabilities{Tools: []string{"file_read", "verdict"}}, DenyVCS: true, DenyDeliveryCredentials: true, DenyInheritedEnvironment: true}
	turn := PreparedTurn{Scope: Scope{Role: "reviewer", Turn: "review-1"}, SessionDirectory: t.TempDir(),
		Profile: Profile{Backend: agent.AgentDagger, Model: "openai-codex/gpt-6.2-sol"}, Execution: ExecutionSettings{Mode: agent.SandboxNone, DaggerAgent: &DaggerAgentSettings{Engine: engineAddress, Workspace: scratch}},
		Sandbox: SandboxLease{Verified: iso}, AllowedOutcomes: []string{"verdict"}, Prompt: "Review the candidate.", History: "Prior question and answer.",
		MCP: []Endpoint{{URL: "http://100.105.98.1:31415/mcp", BearerTokenEnvironment: TokenEnvironment}}}
	engine := reviewRunner{run: func(req agent.Request) (*agent.Result, error) {
		if req.Workspace.Directory() != scratch || len(req.Grants.Mounts) != 1 || req.Grants.Mounts[0] != (agent.Mount{Path: scratch, Access: agent.ReadOnly}) || req.Grants.VCS {
			t.Fatalf("review workspace or mounts: %s %+v", req.Workspace.Directory(), req.Grants.Mounts)
		}
		if req.Profile.Sandbox != "" || req.ResumeID != "" || req.ValidOutcomes != nil || !slices.Equal(req.Grants.Tools, []string{agent.ToolsAll, "mcp__osmia_0"}) {
			t.Fatalf("review grants or session options: %+v", req.Grants)
		}
		if req.Env["GITHUB_TOKEN"] != "" || req.Env[TokenEnvironment] != "fixture-bearer" || req.Env[agent.EnvDaggerRunnerHost] != engineAddress ||
			req.Env[DaggerEngineEnvironment] != engineAddress || req.Env["DOCKER_HOST"] != "tcp://fixture-host:2375" || req.Profile.MCP["osmia_0"].URL != turn.MCP[0].URL {
			t.Fatal("review does not reach only its configured engine and broker")
		}
		if !strings.Contains(req.Prompt, turn.History) || !strings.Contains(req.SystemPrompt, "The sentence does not record an outcome.") {
			t.Fatal("review lost its replay history or reply instructions")
		}
		return &agent.Result{ResultText: "Review recorded.", SessionDir: req.SessionDir}, nil
	}}
	runner := TurnRunner{Executor: CoreExecutor{Runner: engine, Required: iso}}
	if got, err := runner.Run(t.Context(), turn); err != nil || got.FinalResponse != "Review recorded." || got.Outcome != nil {
		t.Fatalf("review result: %+v %v", got, err)
	}
	turn.Scope.Role = "mason"
	turn.AllowedOutcomes = []string{"done"}
	iso.Workspace.Access = ReadWrite
	iso.Capabilities = Capabilities{Tools: []string{"file_read", "file_write", "done"}, WriteFiles: true, Execute: true}
	turn.Sandbox.Verified = iso
	runner.Executor = CoreExecutor{Runner: engine, Required: iso}
	if _, err := runner.Run(t.Context(), turn); err != nil {
		t.Fatalf("Dagger mason with a service-owned writable view: %v", err)
	}
	turn.MCP[0].URL = "http://10.42.99.1:31415/mcp"
	if _, err := runner.Run(t.Context(), turn); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unrelated MCP endpoint: %v", err)
	}
	turn.Scope.Role = "session"
	if _, err := runner.Run(t.Context(), turn); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("exploratory Dagger session: %v", err)
	}
}
