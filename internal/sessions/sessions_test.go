package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/sandbox"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type fixture struct {
	runner *Runner
	cli    *agenttest.SessionFixture
	bin    string
	view   string
}

func newFixture(t *testing.T, cfg config.Sandbox, backend string, turn agenttest.Turn) fixture {
	t.Helper()
	cli := agenttest.Session(t, backend, turn)
	path := []string{cli.Dir, os.Getenv("PATH")}
	bin := ""
	if cfg.Provider == config.SandboxSbx {
		bin = filepath.Dir(agenttest.Sbx(t, "PWD"))
		path = append([]string{bin}, path...)
	}
	t.Setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
	view := t.TempDir()
	if err := os.WriteFile(filepath.Join(view, "readme.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runner, err := New(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{runner: runner, cli: cli, bin: bin, view: view}
}

func newHost(t *testing.T, backend string, turn agenttest.Turn) fixture {
	t.Helper()
	return newFixture(t, config.Sandbox{Provider: config.SandboxSbx}, backend, turn)
}

func (h fixture) request(backend string, kind turns.Type) turns.Request {
	return turns.Request{
		Turn: store.Turn{ID: "turn-1", Attempt: 1}, Type: kind, System: "You review one unit.", Prompt: "Review the unit.", View: h.view,
		Tools:   []turns.Tool{{Name: "verdict", Description: "Record the verdict.", Schema: json.RawMessage(`{"type":"object"}`), Call: func(context.Context, json.RawMessage) (string, error) { return "ok", nil }}},
		Profile: config.Profile{Agent: backend, Timeout: config.Duration(time.Minute)},
		Role:    config.Role{Profile: "default"},
	}
}

func (h fixture) recorded(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.bin, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestAReadOnlyTurnAsksForTheTemplateAndAReadOnlyViewAndReturnsItsReply(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			h := newHost(t, backend, agenttest.Turn{ResultText: "The unit holds.", SessionID: "session-7", CostUSD: 0.5})
			result, err := h.runner.Run(context.Background(), h.request(backend, turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err != nil {
				t.Fatal(err)
			}
			if result.Reply != "The unit holds." || result.Session != "session-7" || result.Backend != backend {
				t.Fatalf("result %+v", result)
			}
			if backend == "claude" && result.CostUSD != 0.5 {
				t.Errorf("Claude cost %g USD, want its reported 0.50 USD", result.CostUSD)
			}
			view, _ := filepath.EvalSymlinks(h.view)
			if !strings.Contains(strings.Join(h.recorded(t, "sbx-exec.txt"), " "), "denied-bin") {
				t.Error("the read-only session can run version control by name")
			}
			create := h.recorded(t, "sbx-create.txt")
			if i := slices.Index(create, "--template"); i < 0 || create[i+1] != sandbox.Template {
				t.Errorf("sbx create does not name the template %s: %q", sandbox.Template, create)
			}
			if !slices.Contains(create, view+":ro") {
				t.Errorf("sbx create does not bind the view read-only: %q", create)
			}
		})
	}
}

func TestABuilderIsGivenTheServicesEngineAndAViewDaggerCanUse(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{ResultText: "Built.", Files: map[string]string{"built.txt": "done\n"}})
	h.runner.boundary = sbx{engine: func(context.Context) (string, string, error) {
		return "docker-container://dagger-engine-v1.2.3", "v1.2.3", nil
	}}
	if _, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.view, "built.txt")); err != nil {
		t.Errorf("the session's file is not in the view: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.view, ".git")); err != nil {
		t.Errorf("the view is not a Dagger workspace: %v", err)
	}
	var engine string
	for _, root := range []string{filepath.Dir(h.runner.Directory), h.view, h.bin, "."} {
		filepath.WalkDir(root, func(path string, _ os.DirEntry, _ error) error {
			if filepath.Base(path) == "sbx-exec-env.txt" {
				data, _ := os.ReadFile(path)
				for _, line := range strings.Split(string(data), "\n") {
					if value, ok := strings.CutPrefix(line, "DAGGER_ENGINE="); ok {
						engine = value
					}
				}
			}
			return nil
		})
	}
	if engine == "" {
		t.Fatal("the session was started without a Dagger engine")
	}
}

func TestAProvidersUsageLimitIsReportedWithItsResetTime(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	h := newHost(t, "claude", agenttest.Turn{End: agenttest.TurnRateLimited, ResetAt: reset})
	_, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	var limited *turns.Limited
	if !errors.As(err, &limited) {
		t.Fatalf("a rate-limited session returned %v, want a limit", err)
	}
	if !limited.Until.Equal(reset) || limited.Profile != "default" {
		t.Fatalf("limit %+v, want profile default until %s", limited, reset)
	}
}

func TestASessionThatEndsInErrorFailsTheTurn(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{End: agenttest.TurnError, ErrorSubtype: "error_during_execution", ExitCode: 1})
	_, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	var limited *turns.Limited
	if err == nil || errors.As(err, &limited) {
		t.Fatalf("a session that ended in error returned %v", err)
	}
}

func TestASessionReportsTheTokensAgentcoreCounted(t *testing.T) {
	spent := &agenttest.Usage{Input: 120, CacheRead: 3400, CacheWrite: 560, Output: 78}
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			h := newHost(t, backend, agenttest.Turn{ResultText: "The unit holds.", Usage: spent})
			result, err := h.runner.Run(context.Background(), h.request(backend, turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err != nil {
				t.Fatal(err)
			}
			u := result.Usage
			if u.Sessions != 1 || u.Unreported != 0 || u.Total() != 120+3400+560+78 || u.CacheRead != 3400 || u.Output != 78 {
				t.Fatalf("usage %+v, want one session reporting %+v", u, *spent)
			}
		})
	}
}

func TestASessionWithoutUsageCountsAsOneUnreportedSession(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{ResultText: "The unit holds."})
	result, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	if err != nil {
		t.Fatal(err)
	}
	if result.Usage != (store.Usage{Sessions: 1, Unreported: 1}) {
		t.Fatalf("usage %+v, want one session of unknown usage", result.Usage)
	}
}

func TestASessionThatEndsInErrorOrAtItsLimitKeepsItsTokens(t *testing.T) {
	spent := &agenttest.Usage{Input: 90, CacheRead: 1000, CacheWrite: 10, Output: 40}
	want := store.Usage{Input: 90, CacheRead: 1000, CacheWrite: 10, Output: 40, Sessions: 1}
	for name, turn := range map[string]agenttest.Turn{
		"error":   {End: agenttest.TurnError, ErrorSubtype: "error_during_execution", ExitCode: 1, Usage: spent},
		"limited": {End: agenttest.TurnRateLimited, ResetAt: time.Now().Add(time.Hour), Usage: spent},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, "claude", turn)
			result, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err == nil {
				t.Fatal("the session succeeded")
			}
			if result.Usage != want {
				t.Fatalf("usage %+v, want %+v", result.Usage, want)
			}
		})
	}
}

func TestAnAgentThatIsNotRunCountsNoSession(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{ResultText: "The unit holds."})
	req := h.request("opencode", turns.Type{Name: "review-unit", Role: "reviewer"})
	result, err := h.runner.Run(context.Background(), req)
	if err == nil || result.Usage != (store.Usage{}) {
		t.Fatalf("usage %+v and error %v, want no session and an error", result.Usage, err)
	}
}

type confiner struct {
	refuse error
	held   []agent.Confinement
}

func (c *confiner) Check(agent.Confinement) error { return c.refuse }

func (c *confiner) Start(cmd *exec.Cmd, held agent.Confinement) error {
	c.held = append(c.held, held)
	return cmd.Start()
}

func access(mounts []agent.Mount, path string) agent.Access {
	resolved, _ := filepath.EvalSymlinks(path)
	for _, m := range mounts {
		if m.Path == resolved {
			return m.Access
		}
	}
	return ""
}

func TestAConfinedSessionIsHeldToItsViewTheAgentsFilesAndTheConfiguredPaths(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			home, toolchain, cache := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			for _, dir := range []string{".claude", ".codex", ".ssh"} {
				if err := os.Mkdir(filepath.Join(home, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			h := newFixture(t, config.Sandbox{Provider: config.SandboxConfined, Read: []string{toolchain}, Write: []string{cache}}, backend, agenttest.Turn{ResultText: "The unit holds."})
			held := &confiner{}
			h.runner.Confiner = held
			result, err := h.runner.Run(context.Background(), h.request(backend, turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err != nil {
				t.Fatal(err)
			}
			if result.Reply != "The unit holds." || len(held.held) == 0 {
				t.Fatalf("result %+v after %d confined starts", result, len(held.held))
			}
			confinement := held.held[len(held.held)-1]
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			git, err = filepath.EvalSymlinks(git)
			if err != nil || !slices.Contains(confinement.Denied, git) {
				t.Errorf("Git missing from denied executables: %v, %v", confinement.Denied, err)
			}
			mounts := confinement.Mounts
			own := map[string]string{"claude": ".claude", "codex": ".codex"}[backend]
			for path, want := range map[string]agent.Access{h.view: agent.ReadOnly, toolchain: agent.ReadOnly, cache: agent.ReadWrite, filepath.Join(home, own): agent.ReadWrite, filepath.Join(home, ".ssh"): "", home: "", "/": ""} {
				if got := access(mounts, path); got != want {
					t.Errorf("the session is held to %s with access %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestNativeIdentityTracksInstallationAndGrants(t *testing.T) {
	cfg := config.Sandbox{Provider: "sbx", BuilderHost: "native"}
	id := func(root string) string {
		runner, err := New(root, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		return runner.BuilderID()
	}
	root := t.TempDir()
	first := id(root)
	if first == "" || first != id(root) || first == id(t.TempDir()) {
		t.Fatal("builder identity must be stable for one installation")
	}
	cfg.Read = []string{"/another/toolchain"}
	if id(root) == first {
		t.Fatal("different host policy kept the same identity")
	}
}

func TestNativePlacementIsBoundToABuilderAndHeldToItsView(t *testing.T) {
	h := newFixture(t, config.Sandbox{Provider: config.SandboxSbx, BuilderHost: "native"}, "codex", agenttest.Turn{ResultText: "Built."})
	held := &confiner{}
	h.runner.native.Confiner = held
	req := h.request("codex", turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true})
	req.BuilderHost = h.runner.BuilderHost()
	for _, bad := range []turns.Type{{Name: "review-final", Role: "reviewer"}, {Name: "implement", Role: "architect"}} {
		attempt := req
		attempt.Type = bad
		if _, err := h.runner.Run(t.Context(), attempt); err == nil {
			t.Fatalf("accepted placement for %s", bad.Role)
		}
	}
	if _, err := h.runner.Run(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(held.held) == 0 || access(held.held[len(held.held)-1].Mounts, h.view) != agent.ReadWrite {
		t.Fatalf("unconfined native assignment: %+v", held.held)
	}
}

func TestAConfinedBuilderWritesItsView(t *testing.T) {
	h := newFixture(t, config.Sandbox{Provider: config.SandboxConfined}, "claude", agenttest.Turn{ResultText: "Built.", Files: map[string]string{"built.txt": "done\n"}})
	held := &confiner{}
	h.runner.Confiner = held
	if _, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.view, "built.txt")); err != nil {
		t.Errorf("the session's file is not in the view: %v", err)
	}
	if len(held.held) == 0 || access(held.held[len(held.held)-1].Mounts, h.view) != agent.ReadWrite {
		t.Errorf("the builder's view was not held writable: %+v", held.held)
	}
}

func TestAMachineThatCannotConfineRunsNoConfinedSession(t *testing.T) {
	h := newFixture(t, config.Sandbox{Provider: config.SandboxConfined}, "claude", agenttest.Turn{ResultText: "The unit holds."})
	held := &confiner{refuse: fmt.Errorf("%w: this kernel has no Landlock", agent.ErrUnsupported)}
	h.runner.Confiner = held
	if err := h.runner.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot confine") {
		t.Fatalf("the check of a machine that cannot confine returned %v", err)
	}
	result, err := h.runner.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	if err == nil || result.Reply != "" || len(held.held) != 0 {
		t.Fatalf("a session ran on a machine that cannot confine it: %+v, %v", result, err)
	}
}

func TestAConfiguredPathTheMachineLacksFailsTheCheck(t *testing.T) {
	h := newFixture(t, config.Sandbox{Provider: config.SandboxConfined, Read: []string{filepath.Join(t.TempDir(), "missing")}}, "claude", agenttest.Turn{ResultText: "The unit holds."})
	h.runner.Confiner = &confiner{}
	if err := h.runner.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "sandbox.read") {
		t.Fatalf("the check with a missing sandbox.read path returned %v", err)
	}
}

func TestASessionWithNoSandboxRunsUnconfinedAndReturnsItsReply(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			h := newFixture(t, config.Sandbox{Provider: config.SandboxNone}, backend, agenttest.Turn{ResultText: "Built.", Files: map[string]string{"built.txt": "done\n"}})
			held := &confiner{}
			h.runner.Confiner = held
			if err := h.runner.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			result, err := h.runner.Run(context.Background(), h.request(backend, turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true}))
			if err != nil {
				t.Fatal(err)
			}
			if result.Reply != "Built." || len(held.held) != 0 {
				t.Fatalf("result %+v after %d confined starts, want the reply and none", result, len(held.held))
			}
			if _, err := os.Stat(filepath.Join(h.view, "built.txt")); err != nil {
				t.Errorf("the session's file is not in the view: %v", err)
			}
		})
	}
}

func (h fixture) prepareGit(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q", "--template="}, {"config", "user.name", "Session"}, {"config", "user.email", "session@localhost"}, {"add", "."}, {"commit", "-qm", "base"}, {"tag", "osmia-base"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = h.view
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args, err, out)
		}
	}
}

func TestGitTurnsReceiveCommandsAndOnlyBuildersReceiveTheEngine(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		for _, provider := range []string{config.SandboxConfined, config.SandboxNone, config.SandboxSbx} {
			for _, mode := range []string{"builder", "reviewer", "builder with engine"} {
				if mode == "builder with engine" && provider != config.SandboxSbx {
					continue
				}
				t.Run(backend+"/"+provider+"/"+mode, func(t *testing.T) {
					checkGitSession(t, backend, provider, mode)
				})
			}
		}
	}
}

func checkGitSession(t *testing.T, backend, provider, mode string) {
	t.Helper()
	engine := mode == "builder with engine"
	credentials := []string{"GITHUB_TOKEN", "GIT_ASKPASS", "SSH_AUTH_SOCK"}
	t.Setenv("HOME", t.TempDir())
	for _, name := range credentials {
		t.Setenv(name, "private")
	}
	h := newFixture(t, config.Sandbox{Provider: provider}, backend, agenttest.Turn{ResultText: "done", Files: map[string]string{"written": "ok"}})
	h.prepareGit(t)
	held := &confiner{}
	h.runner.Confiner = held
	used := false
	if provider == config.SandboxSbx && mode != "builder" {
		h.runner.boundary = sbx{engine: func(context.Context) (string, string, error) {
			used = true
			return "docker-container://dagger-engine-v1.2.3", "v1.2.3", nil
		}}
	}
	review := mode == "reviewer"
	kind := turns.Type{Role: "builder", Writable: true, Execute: true, Git: true}
	if review {
		kind = turns.Type{Role: "reviewer", Commands: true}
	}
	if _, err := h.runner.Run(t.Context(), h.request(backend, kind)); err != nil {
		t.Fatal(err)
	}
	if used != engine {
		t.Fatalf("engine requested: %t", used)
	}
	session := h.cli.Record(t).Sessions[0]
	for _, name := range credentials {
		_, received := session.Environment[name]
		if provider == config.SandboxSbx {
			received = strings.Contains(strings.Join(h.recorded(t, "sbx-exec.txt"), " "), "--env "+name)
		}
		if received {
			t.Errorf("session received %s", name)
		}
	}
	view, _ := filepath.EvalSymlinks(h.view)
	want := agent.ReadWrite
	if review {
		want = agent.ReadOnly
		if _, err := os.Stat(filepath.Join(view, "written")); !os.IsNotExist(err) {
			t.Error("reviewer wrote into view")
		}
		if _, err := os.Stat(session.WorkingDirectory); !os.IsNotExist(err) {
			t.Errorf("review scratch left behind: %s", session.WorkingDirectory)
		}
	} else {
		for _, args := range [][]string{{"add", "written"}, {"commit", "-qm", "edited"}, {"branch", "local"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = view
			cmd.Env = []string{}
			for k, v := range session.Environment {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %s: %v: %s", args, err, out)
			}
		}
	}
	switch provider {
	case config.SandboxConfined:
		c := held.held[len(held.held)-1]
		if len(c.Denied) != 0 || access(c.Mounts, view) != want {
			t.Errorf("confinement: %+v", c)
		}
		if review && !slices.ContainsFunc(c.Mounts, func(m agent.Mount) bool { return m.Path == session.WorkingDirectory && m.Access == agent.ReadWrite }) {
			t.Errorf("no writable scratch in %+v", c.Mounts)
		}
	case config.SandboxSbx:
		if strings.Contains(strings.Join(h.recorded(t, "sbx-exec.txt"), " "), "denied-bin") {
			t.Error("the session has version control stand-ins on PATH")
		}
		binds := h.recorded(t, "sbx-create.txt")
		if review && (!slices.Contains(binds, view+":ro") || !slices.Contains(binds, session.WorkingDirectory)) {
			t.Errorf("review mounts: %v, cwd %q", binds, session.WorkingDirectory)
		}
		if !review && !slices.Contains(binds, view) {
			t.Errorf("builder mounts: %v", binds)
		}
	}
}

func TestOnlyCommandTurnsGetTheBackendShell(t *testing.T) {
	for _, tc := range []struct {
		kind  turns.Type
		shell bool
	}{
		{turns.Type{}, false},
		{turns.Type{Writable: true}, false},
		{turns.Type{Writable: true, Execute: true}, true},
		{turns.Type{Commands: true}, true},
	} {
		claude := nativeTools("claude", tc.kind, false)
		codex := nativeTools("codex", tc.kind, false)
		if slices.Contains(claude, "Bash") != tc.shell || slices.Contains(codex, "shell") != tc.shell || slices.Contains(codex, "apply_patch") != (tc.kind.Writable || tc.shell) {
			t.Errorf("shell %t, writable %t: Claude %v, Codex %v", tc.shell, tc.kind.Writable, claude, codex)
		}
	}
}

func TestAGitTurnCannotStartWithoutItsRepository(t *testing.T) {
	h := newHost(t, "codex", agenttest.Turn{ResultText: "ran"})
	_, err := h.runner.Run(t.Context(), h.request("codex", turns.Type{Role: "reviewer", Commands: true}))
	if err == nil || h.cli.Record(t).Starts != 0 {
		t.Fatalf("session without repository: %v", err)
	}
}

func TestGitGrantsCannotAddHostCredentialsToTheEnvironment(t *testing.T) {
	const secret = "glpat-secret"
	t.Setenv("GITLAB_TOKEN", secret)
	for _, sandbox := range []config.Sandbox{
		{Provider: config.SandboxConfined},
		{Provider: config.SandboxNone},
		{Provider: config.SandboxSbx, BuilderHost: "native"},
	} {
		start := func(name string) error {
			cfg := sandbox
			cfg.Env = []string{"GOPATH", name}
			_, err := New(t.TempDir(), cfg, nil)
			return err
		}
		for _, name := range []string{"GITHUB_TOKEN", "GITHUB_*", "GIT_*", "SSH_AUTH_SOCK", "G*", "*", "GITLAB-TOKEN"} {
			if err := start(name); err == nil {
				t.Errorf("%s accepted %s", sandbox.Provider, name)
			}
		}
		for _, name := range []string{"GITLAB_TOKEN", "GITLAB_*", "GITL*", "GITLAB_TOKEN*"} {
			err := start(name)
			if err == nil {
				t.Errorf("%s accepted %s", sandbox.Provider, name)
				continue
			}
			if message := err.Error(); !strings.HasPrefix(message, "sandbox.env: "+name+" ") || !strings.Contains(message, "GitLab delivery credential") || strings.Contains(message, secret) {
				t.Errorf("%s refused %s with %q", sandbox.Provider, name, message)
			}
		}
		for _, name := range []string{"GITLAB_HOST", "GITLAB_H*", "GITLAB_TOKEN_FILE", "GITLAB_TOKEN_*"} {
			if err := start(name); err != nil {
				t.Errorf("%s refused %s: %v", sandbox.Provider, name, err)
			}
		}
	}
}

func TestGitTurnNeedsGitInTheSavedTemplate(t *testing.T) {
	h := newHost(t, "codex", agenttest.Turn{ResultText: "ran"})
	h.prepareGit(t)
	if err := os.WriteFile(filepath.Join(h.bin, "fail-setup"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := h.runner.Run(t.Context(), h.request("codex", turns.Type{Role: "reviewer", Commands: true}))
	if err == nil || !strings.Contains(err.Error(), "git --version") || h.cli.Record(t).Starts != 0 {
		t.Fatalf("session without sandbox Git: %v, starts %d", err, h.cli.Record(t).Starts)
	}
}

func TestRegistryLimitsAtTheGitProbeAndSandboxCreationKeepTheirMeaning(t *testing.T) {
	for _, probe := range []bool{true, false} {
		t.Run(fmt.Sprintf("probe=%t", probe), func(t *testing.T) {
			h := newHost(t, "claude", agenttest.Turn{})
			if probe {
				script := `#!/bin/sh
if [ "$1" = create ]; then
  echo "fetch manifest: response status code 429" >&2
  echo "failed to create sandbox" >&2
  exit 1
fi
`
				if err := os.WriteFile(filepath.Join(h.bin, "sbx"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				h.runner.boundary = sbx{engine: func(context.Context) (string, string, error) {
					err := os.WriteFile(filepath.Join(h.bin, "rate-limit-create"), nil, 0600)
					return "docker-container://dagger-engine-v1.2.3", "v1.2.3", err
				}}
			}
			h.prepareGit(t)
			req := h.request("claude", turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true, Git: true})
			result, err := h.runner.Run(t.Context(), req)
			var limited *turns.Limited
			if !errors.As(err, &limited) || limited.Profile != "default" || !strings.Contains(limited.Why, "pull rate limit") {
				t.Fatalf("expected the profile's registry limit, got %v", err)
			}
			if probe && result.Usage.Sessions != 0 {
				t.Errorf("the probe counted as a session: %+v", result.Usage)
			}
		})
	}
}
