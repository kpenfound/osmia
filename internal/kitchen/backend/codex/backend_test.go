package codex_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/kpenfound/osmia/internal/kitchen/backend/codex"
	"github.com/kpenfound/osmia/internal/kitchen/home"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

const nativeID = "019b3834-614e-7000-9000-000000000001"

func put(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

type evidence struct {
	mu     sync.Mutex
	events []kr.Observation
	notify chan struct{}
}

func (e *evidence) observe(o kr.Observation) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, o)
	select {
	case e.notify <- struct{}{}:
	default:
	}
	return nil
}

func (e *evidence) read() []kr.Observation {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.events)
}

func (e *evidence) wait(t *testing.T, predicate func([]kr.Observation) bool) []kr.Observation {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		events := e.read()
		if predicate(events) {
			return events
		}
		select {
		case <-e.notify:
		case <-timer.C:
			t.Fatalf("observation did not arrive: %+v", events)
		}
	}
}

func hasKind(events []kr.Observation, kind state.ObservationKind) bool {
	return slices.ContainsFunc(events, func(o kr.Observation) bool { return o.Kind == kind })
}

type fixture struct {
	backend *codex.Backend
	launch  kr.Launch
	events  *evidence
	root    string
}

func setup(t *testing.T, launcher string) fixture {
	t.Helper()
	root := t.TempDir()
	personal := filepath.Join(root, "personal")
	put(t, filepath.Join(personal, "startup"), "exit 99", 0600)
	bin := filepath.Join(root, "bin")
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	for _, backend := range []string{"codex", "claude"} {
		script := `#!/bin/sh
case "$*" in
--version) if [ "` + backend + `" = codex ]; then
  if [ -f "$PWD/version" ]; then cat "$PWD/version"; else printf 'codex-cli 0.174.0\n'; fi
  else printf '2.1.321 (Claude Code)\n'; fi; exit 0;;
--help) printf '%s\n' --config --strict-mcp-config --mcp-config --settings; exit 0;;
'login --help') printf 'status\n'; exit 0;;
'login status') test -f "$CODEX_HOME/auth.json"; exit $?;;
'auth status') printf '{"loggedIn":true}'; exit 0;;
'--config mcp_servers={} mcp list --json') printf '[]'; exit 0;;
esac
case "$*" in
*'exec resume --help') if [ -f "$PWD/no-resume" ]; then printf 'unsupported'; else printf '%s\n' --json --config --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check; fi; exit 0;;
*'exec --help') printf '%s\n' --json --config --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check; exit 0;;
esac
exec ` + quote(testExe) + ` -test.run=^TestFakeKitchenCLI$ -- ` + backend + ` "$@"
`
		put(t, filepath.Join(bin, backend), script, 0700)
	}
	if launcher == "" {
		launcher = "/bin/false"
	}
	environment, err := home.Prepare(home.Options{
		Home: filepath.Join(root, "shared home"), PersonalHome: personal, Launcher: launcher,
		Environ: []string{"PATH=" + bin + ":/usr/local/bin:/usr/bin:/bin", "HOME=" + personal, "CODEX_HOME=" + personal, "CLAUDE_CONFIG_DIR=" + personal,
			"XDG_CONFIG_HOME=" + personal, "BASH_ENV=" + filepath.Join(personal, "startup"), "ENV=" + filepath.Join(personal, "startup"),
			"OPENAI_API_KEY=personal-secret", "OSMIA_TOKEN=service-secret", "SSH_AUTH_SOCK=" + root + "/ssh-agent", "GH_TOKEN=local-github-access"},
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(environment.Home, ".codex/auth.json"), "local-codex-login", 0600)
	put(t, filepath.Join(environment.Home, ".claude/local-login"), "local-claude-login", 0600)
	dir := filepath.Join(root, "work", "project")
	put(t, filepath.Join(dir, "source"), "retained unpublished work", 0600)
	return fixture{
		backend: &codex.Backend{OutputDirectory: filepath.Join(root, "output")},
		launch:  kr.Launch{Task: "ordinary request", Directory: dir, Environment: environment, SessionName: "neutral-session"},
		events:  &evidence{notify: make(chan struct{}, 1)}, root: root,
	}
}

func (f fixture) finish(t *testing.T) []kr.Observation {
	t.Helper()
	return f.events.wait(t, func(events []kr.Observation) bool { return hasKind(events, kr.ProcessExited) })
}

func TestCodexConversationContinuesExactThreadAndDirectory(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"codex-cli 0.120.0", "codex-cli 0.174.0"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			f := setup(t, "")
			put(t, filepath.Join(f.launch.Directory, "version"), version, 0600)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			f.launch.Repositories = []kr.Repository{{Directory: f.launch.Directory}}
			f.launch.NotesIndex = filepath.Join(f.launch.Environment.Home, "notes/index.md")
			result, err := f.backend.Start(ctx, f.launch, f.events.observe)
			if err != nil || result.Acceptance != kr.Accepted || result.NativeSession != nativeID || result.Process == nil {
				t.Fatalf("start: %+v %v", result, err)
			}
			events := f.finish(t)
			var narration []string
			ids := map[string]bool{}
			for _, o := range events {
				if o.ID == "" || o.At.IsZero() || ids[o.ID] {
					t.Fatalf("invalid observation identity: %+v", o)
				}
				ids[o.ID] = true
				if o.Kind == kr.Narration {
					narration = append(narration, o.Text)
				}
				if o.Cost != nil && (o.Cost.USD != nil || o.Cost.Coverage != state.Unavailable || !strings.Contains(o.Cost.Helpers, "unavailable") || o.Cost.Source.ObservedAt.IsZero()) {
					t.Fatalf("fabricated accounting: %+v", o.Cost)
				}
			}
			if !slices.Equal(narration, []string{"Should the filters stay inline?", "I can continue after review."}) || !hasKind(events, state.TurnEnded) || !hasKind(events, kr.Spend) {
				t.Fatalf("conversation: %+v", events)
			}
			raw, err := os.ReadFile(result.Process.Stdout)
			if err != nil || !strings.Contains(string(raw), "turn.completed") {
				t.Fatalf("durable output: %s %v", raw, err)
			}
			f.launch.NativeSession, f.launch.Task = nativeID, "Keep them inline."
			f.events = &evidence{notify: make(chan struct{}, 1)}
			result, err = f.backend.Resume(ctx, f.launch, f.events.observe)
			if err != nil || result.Acceptance != kr.Accepted || result.NativeSession != nativeID {
				t.Fatalf("resume: %+v %v", result, err)
			}
			f.finish(t)
			invocations := readInvocations(t, f.launch.Directory)
			if len(invocations) != 2 || invocations[1].Input != "Keep them inline." || invocations[1].Directory != f.launch.Directory || !slices.Contains(invocations[1].Args, nativeID) {
				t.Fatalf("native continuation: %+v", invocations)
			}
			if !strings.Contains(invocations[0].Input, f.launch.NotesIndex) || !strings.Contains(invocations[0].Input, f.launch.Directory) {
				t.Fatalf("ordinary context missing: %+v", invocations[0])
			}
			for _, call := range invocations {
				for _, denied := range []string{"--last", "--ephemeral", "--output-schema", "--remote", "service-secret", "personal-secret", "neutral-session"} {
					if strings.Contains(strings.Join(call.Args, "\n")+call.Input, denied) {
						t.Fatalf("nonordinary context: %+v", call)
					}
				}
				if call.Home != f.launch.Environment.Home || call.CodexHome != filepath.Join(call.Home, ".codex") || call.ServiceToken != "" || call.APIKey != "" || call.Credential != "local-codex-login" {
					t.Fatalf("wrong local configuration: %+v", call)
				}
			}
		})
	}
}

func TestCodexNoStartAndUnknownExecutionRemainDistinct(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"unsupported", "name", "unknown-version", "arbitrary-failure", "wrong-thread", "malformed", "empty-end", "provider-limit"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := setup(t, "")
			f.launch.NativeSession = nativeID
			f.launch.Task = scenario
			switch scenario {
			case "unsupported":
				put(t, filepath.Join(f.launch.Directory, "no-resume"), "", 0600)
			case "name":
				f.launch.NativeSession = "human-name"
			case "unknown-version":
				put(t, filepath.Join(f.launch.Directory, "version"), "codex-cli 0.999.0", 0600)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			result, err := f.backend.Resume(ctx, f.launch, f.events.observe)
			noStart := slices.Contains([]string{"unsupported", "name", "unknown-version"}, scenario)
			if noStart {
				if err == nil || result.Acceptance != kr.NotStarted || !result.ResumeUnavailable || len(readInvocations(t, f.launch.Directory)) != 0 {
					t.Fatalf("unsupported resume executed: %+v %v", result, err)
				}
				return
			}
			if err != nil || result.ResumeUnavailable || result.Acceptance == kr.NotStarted {
				t.Fatalf("failure authorized replacement: %+v %v", result, err)
			}
			events := f.finish(t)
			switch scenario {
			case "arbitrary-failure", "wrong-thread", "malformed":
				if result.Acceptance != kr.Unknown || hasKind(events, state.TurnEnded) || !hasKind(events, kr.ExecutionUncertain) {
					t.Fatalf("uncertain execution claimed complete: %+v %+v", result, events)
				}
			case "empty-end", "provider-limit":
				if result.Acceptance != kr.Accepted || !hasKind(events, state.TurnEnded) || hasKind(events, kr.Narration) {
					t.Fatalf("empty/error turn: %+v %+v", result, events)
				}
			}
			if scenario == "provider-limit" {
				limits := 0
				for _, o := range events {
					if o.Kind == state.ProviderLimited {
						limits++
					}
				}
				if limits != 1 {
					t.Fatalf("provider limit was counted %d times", limits)
				}
				if !hasKind(events, state.ProviderLimited) {
					t.Fatalf("provider rest evidence missing: %+v", events)
				}
				for _, o := range events {
					if o.ProviderReset != nil {
						t.Fatal("invented reset from an unstructured provider message")
					}
				}
			}
			if calls := readInvocations(t, f.launch.Directory); len(calls) != 1 {
				t.Fatalf("failure launched another chef: %+v", calls)
			}
		})
	}
}

func TestCodexCancellationAndInterruptRetainNativeState(t *testing.T) {
	t.Parallel()
	f := setup(t, "")
	f.launch.Task = "wait-for-interrupt"
	ctx, cancel := context.WithCancel(context.Background())
	result, err := f.backend.Start(ctx, f.launch, f.events.observe)
	if err != nil || result.Acceptance != kr.Accepted || result.Process == nil {
		t.Fatalf("start: %+v %v", result, err)
	}
	t.Cleanup(func() {
		_, _ = f.backend.Stop(context.Background(), kr.StopRequest{Processes: []kr.Process{*result.Process}})
	})
	cancel()
	if kr.Inspect(*result.Process) != kr.Owned {
		t.Fatal("caller cancellation stopped an active chef")
	}
	stale := *result.Process
	stale.Identity.Boot = ""
	stop, err := f.backend.Stop(context.Background(), kr.StopRequest{Processes: []kr.Process{stale}})
	if err == nil || stop.Stage != "uncertain" || kr.Inspect(*result.Process) != kr.Owned {
		t.Fatalf("unverified stop: %+v %v", stop, err)
	}
	stop, err = f.backend.Stop(context.Background(), kr.StopRequest{NativeSession: nativeID, Processes: []kr.Process{*result.Process}})
	if err != nil || stop.Stage != "requested" {
		t.Fatalf("signal delivery claimed stopped: %+v %v", stop, err)
	}
	events := f.finish(t)
	if !hasKind(events, kr.ExecutionUncertain) || hasKind(events, state.TurnEnded) {
		t.Fatalf("interrupted exit manufactured completion: %+v", events)
	}
	if b, err := os.ReadFile(filepath.Join(f.launch.Directory, "source")); err != nil || string(b) != "retained unpublished work" {
		t.Fatal("interruption changed workspace")
	}
	if _, err := os.Stat(filepath.Join(f.launch.Environment.Home, ".codex/sessions", nativeID)); err != nil {
		t.Fatalf("native state lost: %v", err)
	}
	f.launch.NativeSession, f.launch.Task = nativeID, "Continue after interruption."
	f.events = &evidence{notify: make(chan struct{}, 1)}
	result, err = f.backend.Resume(context.Background(), f.launch, f.events.observe)
	if err != nil || result.Acceptance != kr.Accepted {
		t.Fatalf("continuation after stop: %+v %v", result, err)
	}
	f.finish(t)
}

func TestCodexUnacknowledgedSubmissionPreservesRunningProcess(t *testing.T) {
	t.Parallel()
	f := setup(t, "")
	f.launch.Task = "wait-before-ack"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type answer struct {
		result kr.Submission
		err    error
	}
	replied := make(chan answer, 1)
	go func() {
		result, err := f.backend.Start(ctx, f.launch, f.events.observe)
		replied <- answer{result, err}
	}()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(filepath.Join(f.launch.Directory, "awaiting-ack")); err == nil {
			break
		}
		select {
		case <-timer.C:
			t.Fatal("fake CLI did not reach unacknowledged submission")
		case <-tick.C:
		}
	}
	cancel()
	var result kr.Submission
	select {
	case reply := <-replied:
		result = reply.result
		if !errors.Is(reply.err, context.Canceled) || result.Acceptance != kr.Unknown || result.ResumeUnavailable || result.Process == nil {
			t.Fatalf("interrupted acknowledgement: %+v %v", result, reply.err)
		}
	case <-timer.C:
		t.Fatal("cancelled submission did not return")
	}
	t.Cleanup(func() {
		_, _ = f.backend.Stop(context.Background(), kr.StopRequest{Processes: []kr.Process{*result.Process}})
	})
	if kr.Inspect(*result.Process) != kr.Owned {
		t.Fatal("uncertain submission killed or replaced the running CLI")
	}
	stop, err := f.backend.Stop(context.Background(), kr.StopRequest{Processes: []kr.Process{*result.Process}})
	if err != nil || stop.Stage != "requested" {
		t.Fatalf("stop pending submission: %+v %v", stop, err)
	}
	events := f.finish(t)
	if hasKind(events, state.TurnEnded) || hasKind(events, state.TurnStarted) {
		t.Fatalf("invented agent turn: %+v", events)
	}
	if len(readInvocations(t, f.launch.Directory)) != 1 {
		t.Fatal("uncertain submission was replayed")
	}
}

func TestCodexObservationFailureCannotAcknowledgeSubmission(t *testing.T) {
	t.Parallel()
	f := setup(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := f.backend.Start(ctx, f.launch, func(o kr.Observation) error {
		if o.Kind == state.TurnStarted {
			return errors.New("local journal unavailable")
		}
		return f.events.observe(o)
	})
	if err != nil || result.Acceptance != kr.Unknown || result.ResumeUnavailable {
		t.Fatalf("unpersisted acknowledgement: %+v %v", result, err)
	}
	events := f.finish(t)
	if hasKind(events, state.TurnEnded) || !hasKind(events, kr.ExecutionUncertain) {
		t.Fatalf("unpersisted observation claimed completion: %+v", events)
	}
	if len(readInvocations(t, f.launch.Directory)) != 1 {
		t.Fatal("observation failure replayed input")
	}
}

func TestCodexAuthenticationAndCancelledPreflightStartNoProcess(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"auth", "cancelled", "missing-executable"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := setup(t, "")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch scenario {
			case "auth":
				if err := os.Remove(filepath.Join(f.launch.Environment.Home, ".codex/auth.json")); err != nil {
					t.Fatal(err)
				}
			case "missing-executable":
				if err := os.Remove(filepath.Join(f.root, "bin/codex")); err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				cancel()
			}
			result, err := f.backend.Start(ctx, f.launch, f.events.observe)
			if err == nil || result.Acceptance != kr.NotStarted || result.ResumeUnavailable || result.Process != nil {
				t.Fatalf("preflight acceptance: %+v %v", result, err)
			}
			if len(readInvocations(t, f.launch.Directory)) != 0 {
				t.Fatal("preflight failure executed a chef")
			}
		})
	}
}

type invocation struct {
	Directory, Input, Home, CodexHome, ClaudeHome, Credential, Index, Skill, ServiceToken, APIKey, SSH string
	Args                                                                                               []string
}

func readInvocations(t *testing.T, dir string) []invocation {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "invocations"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []invocation
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var call invocation
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

func TestCodexShellHelpersUsePreparedClientEnvironment(t *testing.T) {
	t.Parallel()
	app := filepath.Join(t.TempDir(), "osmia")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", app, "../../../../cmd/osmia")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build kitchen helper launcher: %v\n%s", err, out)
	}
	f := setup(t, app)
	for _, dest := range []string{".codex/AGENTS.md", ".claude/CLAUDE.md"} {
		put(t, filepath.Join(f.launch.Environment.Home, dest), "copied ordinary index", 0600)
	}
	for _, dest := range []string{".agents/skills/example/SKILL.md", ".claude/skills/example/SKILL.md"} {
		put(t, filepath.Join(f.launch.Environment.Home, dest), "copied ordinary guidance", 0600)
	}
	personal := filepath.Join(f.root, "personal")
	put(t, filepath.Join(f.launch.Environment.Home, ".codex/config.toml"), "[shell_environment_policy.set]\nHOME="+fmt.Sprintf("%q", personal)+"\nCODEX_HOME="+fmt.Sprintf("%q", personal)+"\nCLAUDE_CONFIG_DIR="+fmt.Sprintf("%q", personal)+"\nPATH=\"/wrong\"\nBASH_ENV="+fmt.Sprintf("%q", filepath.Join(personal, "startup"))+"\n", 0600)
	f.launch.Task = "run-helpers"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := f.backend.Start(ctx, f.launch, f.events.observe)
	if err != nil || result.Acceptance != kr.Accepted {
		t.Fatalf("helper lead: %+v %v", result, err)
	}
	events := f.finish(t)
	for _, backend := range []string{"codex", "claude"} {
		b, err := os.ReadFile(filepath.Join(f.launch.Directory, "helper-"+backend))
		if err != nil {
			t.Fatal(err)
		}
		var call invocation
		if err := json.Unmarshal(b, &call); err != nil {
			t.Fatal(err)
		}
		shared := f.launch.Environment.Home
		if call.Home != shared || call.CodexHome != filepath.Join(shared, ".codex") || call.ClaudeHome != filepath.Join(shared, ".claude") ||
			call.Index != "copied ordinary index" || call.Skill != "copied ordinary guidance" || call.SSH != filepath.Join(f.root, "ssh-agent") ||
			call.ServiceToken != "" || call.APIKey != "" || call.Credential != "local-"+backend+"-login" {
			t.Fatalf("%s helper discovery: %+v", backend, call)
		}
		if backend == "claude" && (!slices.Contains(call.Args, "--strict-mcp-config") || !slices.Contains(call.Args, `{"autoMemoryEnabled":false}`)) {
			t.Fatalf("Claude helper defaults missing: %+v", call)
		}
	}
	if !hasKind(events, state.TurnEnded) {
		t.Fatalf("lead turn end missing: %+v", events)
	}
}

func TestFakeKitchenCLI(t *testing.T) {
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		return
	}
	backend := os.Args[separator+1]
	args := os.Args[separator+2:]
	dir, _ := os.Getwd()
	read := func(path string) string { b, _ := os.ReadFile(path); return string(b) }
	call := invocation{Directory: dir, Args: args, Home: os.Getenv("HOME"), CodexHome: os.Getenv("CODEX_HOME"), ClaudeHome: os.Getenv("CLAUDE_CONFIG_DIR"),
		ServiceToken: os.Getenv("OSMIA_TOKEN"), APIKey: os.Getenv("OPENAI_API_KEY"), SSH: os.Getenv("SSH_AUTH_SOCK")}
	if backend == "codex" {
		call.Credential = read(filepath.Join(call.CodexHome, "auth.json"))
		call.Index = read(filepath.Join(call.CodexHome, "AGENTS.md"))
		call.Skill = read(filepath.Join(call.Home, ".agents/skills/example/SKILL.md"))
	} else {
		call.Credential = read(filepath.Join(call.ClaudeHome, "local-login"))
		call.Index = read(filepath.Join(call.ClaudeHome, "CLAUDE.md"))
		call.Skill = read(filepath.Join(call.ClaudeHome, "skills/example/SKILL.md"))
	}
	if slices.Contains(args, "helper") {
		b, _ := json.Marshal(call)
		_ = os.WriteFile(filepath.Join(dir, "helper-"+backend), b, 0600)
		os.Exit(0)
	}
	input, _ := io.ReadAll(os.Stdin)
	call.Input = string(input)
	b, _ := json.Marshal(call)
	f, _ := os.OpenFile(filepath.Join(dir, "invocations"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
	if strings.Contains(call.Input, "arbitrary-failure") {
		fmt.Fprintln(os.Stderr, "unclassified native storage failure")
		os.Exit(7)
	}
	if strings.Contains(call.Input, "malformed") {
		fmt.Println("{invalid")
		os.Exit(8)
	}
	if strings.Contains(call.Input, "wait-before-ack") {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT)
		_ = os.WriteFile(filepath.Join(dir, "awaiting-ack"), []byte("ready"), 0600)
		<-signals
		os.Exit(130)
	}
	thread := nativeID
	if strings.Contains(call.Input, "wrong-thread") {
		thread = "019b3834-614e-7000-9000-000000000099"
	}
	fmt.Printf("{\"type\":\"thread.started\",\"thread_id\":%q}\n", thread)
	fmt.Println(`{"type":"turn.started"}`)
	_ = os.MkdirAll(filepath.Join(call.CodexHome, "sessions"), 0700)
	_ = os.WriteFile(filepath.Join(call.CodexHome, "sessions", nativeID), []byte(dir), 0600)
	if strings.Contains(call.Input, "wait-for-interrupt") {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT)
		<-signals
		os.Exit(130)
	}
	if strings.Contains(call.Input, "provider-limit") {
		fmt.Println(`{"type":"error","message":"You've hit your usage limit. Try again later."}`)
		fmt.Println(`{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again later."}}`)
		os.Exit(1)
	}
	if strings.Contains(call.Input, "run-helpers") {
		var base struct {
			Policy struct {
				Set map[string]string `toml:"set"`
			} `toml:"shell_environment_policy"`
		}
		_, _ = toml.Decode(read(filepath.Join(call.CodexHome, "config.toml")), &base)
		var policy struct {
			Policy struct {
				Inherit               string            `toml:"inherit"`
				IgnoreDefaultExcludes bool              `toml:"ignore_default_excludes"`
				Set                   map[string]string `toml:"set"`
			} `toml:"shell_environment_policy"`
		}
		for _, arg := range args {
			if strings.HasPrefix(arg, "shell_environment_policy=") {
				if _, err := toml.Decode(arg, &policy); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(9)
				}
			}
		}
		if policy.Policy.Inherit != "all" || !policy.Policy.IgnoreDefaultExcludes {
			os.Exit(9)
		}
		variables := map[string]string{}
		for _, entry := range os.Environ() {
			k, v, _ := strings.Cut(entry, "=")
			variables[k] = v
		}
		for k, v := range base.Policy.Set {
			variables[k] = v
		}
		for k, v := range policy.Policy.Set {
			variables[k] = v
		}
		cmd := exec.Command("/bin/bash", "--noprofile", "--norc", "-c", "codex helper && claude helper")
		for k, v := range variables {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintln(os.Stderr, string(output), err)
			os.Exit(10)
		}
	}
	if !strings.Contains(call.Input, "empty-end") {
		fmt.Println(`{"type":"item.updated","item":{"id":"one","type":"agent_message","text":"Should the filters"}}`)
		fmt.Println(`{"type":"item.completed","item":{"id":"one","type":"agent_message","text":"Should the filters stay inline?"}}`)
		fmt.Println(`{"type":"item.completed","item":{"id":"one","type":"agent_message","text":"Should the filters stay inline?"}}`)
		fmt.Println(`{"type":"item.completed","item":{"id":"two","type":"agent_message","text":"I can continue after review."}}`)
	}
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":300,"cached_input_tokens":100,"output_tokens":20}}`)
	os.Exit(0)
}
