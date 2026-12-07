package claude_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
)

func TestClaudeExternalCLI(t *testing.T) {
	at := slices.Index(os.Args, "--")
	if at < 0 || len(os.Args) <= at+1 {
		return
	}
	backend, args := os.Args[at+1], os.Args[at+2:]
	dir, _ := os.Getwd()
	var config fixtureConfig
	b, _ := os.ReadFile(filepath.Join(dir, ".fixture.json"))
	_ = json.Unmarshal(b, &config)
	if len(args) == 1 && args[0] == "--version" {
		v := config.Version
		if v == "" {
			v = "2.1.337"
		}
		fmt.Println(v)
		os.Exit(0)
	}
	if len(args) > 0 && args[len(args)-1] == "--help" {
		fmt.Println(strings.ReplaceAll(cliHelp, config.Missing, ""))
		fmt.Println("status")
		os.Exit(0)
	}
	if slices.Contains(args, "auth") && slices.Contains(args, "status") {
		fmt.Println("{\"loggedIn\":true}")
		os.Exit(0)
	}
	if slices.Contains(args, "login") && slices.Contains(args, "status") {
		os.Exit(0)
	}
	if slices.Contains(args, "mcp") && slices.Contains(args, "list") {
		fmt.Println("[]")
		os.Exit(0)
	}
	seen := inspectLaunch(backend, dir, args)
	if slices.Contains(args, "helper-check") {
		writeJSON(filepath.Join(os.Getenv("HOME"), "helper-"+backend+".json"), seen)
		fmt.Print("ordinary helper")
		os.Exit(0)
	}
	writeJSON(filepath.Join(os.Getenv("HOME"), "lead.json"), seen)
	launches, openErr := os.OpenFile(filepath.Join(os.Getenv("HOME"), "launches.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if openErr != nil {
		os.Exit(91)
	}
	fmt.Fprintln(launches, "launch")
	launches.Close()
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	var input struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Session string `json:"session_id"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		os.Exit(84)
	}
	if input.Type != "user" || input.Message.Role != "user" || input.UUID == "" {
		os.Exit(85)
	}
	_ = os.WriteFile(filepath.Join(os.Getenv("HOME"), "received.txt"), []byte(input.Message.Content), 0600)
	session := input.Session
	if config.Mode == "wrong-session" {
		session = "b9f1ddfc-b856-4310-a348-e6dcfbe871ca"
	}
	send := func(v any) {
		if err := json.NewEncoder(os.Stdout).Encode(v); err != nil {
			os.Exit(86)
		}
	}
	if config.Mode == "crash" || config.Mode == "missing-session" {
		fmt.Fprintln(os.Stderr, "No conversation found with session ID; arbitrary runtime failure")
		os.Exit(7)
	}
	send(map[string]any{"type": "system", "subtype": "init", "session_id": session, "model": "fixture-model"})
	if config.Mode == "init-only" || config.Mode == "wrong-session" {
		os.Exit(0)
	}
	if config.Mode == "malformed" {
		fmt.Println("{broken-json")
		os.Exit(3)
	}
	if config.Mode == "wait-before-ack" {
		<-interrupt
		os.Exit(0)
	}
	if config.Mode != "result-only" {
		ackUUID := input.UUID
		if config.Mode == "wrong-ack" {
			ackUUID = "other-message"
		}
		send(map[string]any{"type": "user", "session_id": session, "uuid": ackUUID, "isReplay": true, "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": []any{map[string]string{"type": "text", "text": input.Message.Content}}}})
	}
	if config.Mode == "wrong-ack" {
		os.Exit(0)
	}
	sessionFile := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", session)
	_ = os.MkdirAll(filepath.Dir(sessionFile), 0700)
	_ = os.WriteFile(sessionFile, []byte("retained"), 0600)
	if config.Mode == "wait" {
		<-interrupt
		os.Exit(0)
	}
	if config.Helpers {
		for _, name := range []string{"claude", "codex"} {
			cmd := exec.Command(name, "helper-check")
			cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
			if err := cmd.Run(); err != nil {
				os.Exit(87)
			}
		}
		for _, arg := range []string{"--settings=SECRET-OVERRIDE", "--mcp-config=SECRET-OVERRIDE", "--bare", "--safe-mode", "--restricted"} {
			out, err := exec.Command("claude", arg, "helper-check").CombinedOutput()
			if err == nil || strings.Contains(string(out), "SECRET-OVERRIDE") {
				os.Exit(88)
			}
		}
	}
	if config.Mode == "limited" || config.Mode == "rate-warning" {
		status := "rejected"
		if config.Mode == "rate-warning" {
			status = "allowed_warning"
		}
		send(map[string]any{"type": "rate_limit_event", "session_id": session, "rate_limit_info": map[string]any{"status": status, "resetsAt": config.Reset}})
	}
	if config.Mode != "empty" && config.Mode != "error" && config.Mode != "result-only" {
		send(map[string]any{"type": "assistant", "session_id": session, "parent_tool_use_id": "helper-tool", "message": map[string]any{"content": []any{map[string]string{"type": "text", "text": "helper prose"}}}})
		send(map[string]any{"type": "assistant", "session_id": session, "message": map[string]any{"model": "fixture-model", "content": []any{map[string]string{"type": "text", "text": "Here is the observed answer."}, map[string]string{"type": "tool_use", "name": "Read"}}}})
	}
	result := map[string]any{"type": "result", "subtype": "success", "session_id": session, "is_error": false, "total_cost_usd": config.Cost, "result": "Here is the observed answer.", "user_message_uuid": input.UUID}
	if config.Mode == "empty" {
		result["result"] = ""
	}
	if config.Mode == "error" {
		result["is_error"] = true
		result["subtype"] = "error_during_execution"
		result["errors"] = []string{"provider authentication failed"}
		result["result"] = ""
	}
	if config.Mode == "cost-missing" {
		delete(result, "total_cost_usd")
	}
	send(result)
	os.Exit(0)
}

func inspectLaunch(backend, dir string, args []string) seenLaunch {
	index, skill := ".claude/CLAUDE.md", ".claude/skills/check/SKILL.md"
	if backend == "codex" {
		index, skill = ".codex/AGENTS.md", ".agents/skills/check/SKILL.md"
	}
	indexText, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), index))
	skillText, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), skill))
	repository, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	return seenLaunch{Args: args, Directory: dir, Home: os.Getenv("HOME"), CodexHome: os.Getenv("CODEX_HOME"), ClaudeHome: os.Getenv("CLAUDE_CONFIG_DIR"), Memory: os.Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY"), MCP: os.Getenv("ENABLE_CLAUDEAI_MCP_SERVERS"), SSH: os.Getenv("SSH_AUTH_SOCK"), Index: string(indexText), Skill: string(skillText), Repository: string(repository), Factory: os.Getenv("OSMIA_TOKEN")}
}

func writeJSON(path string, value any) {
	b, err := json.Marshal(value)
	if err != nil {
		os.Exit(89)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		os.Exit(90)
	}
}

func TestClaudeLeadHelpersUseClientEnvironment(t *testing.T) {
	t.Parallel()
	app := filepath.Join(t.TempDir(), "osmia")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", app, "../../../../cmd/osmia")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ordinary client: %s %v", out, err)
	}
	b, l, c := launch(t, fixtureConfig{Helpers: true, Cost: 0.5}, app)
	s, err := b.Start(context.Background(), l, c.observe)
	cleanup(t, b, s)
	if err != nil || s.Acceptance != kr.Accepted {
		t.Fatalf("lead: %+v %v", s, err)
	}
	events := c.wait(t, kr.ProcessExited)
	for _, event := range events {
		if event.Kind == kr.ProcessExited && event.Error != "" {
			t.Fatalf("helper launch failed: %s; stdout=%s; stderr=%s", event.Error, read(t, s.Process.Stdout), read(t, s.Process.Stderr))
		}
	}
	assertTurn(t, events, "Here is the observed answer.", 0.5)
	for _, backend := range []string{"claude", "codex"} {
		var seen seenLaunch
		if err := json.Unmarshal([]byte(read(t, filepath.Join(l.Environment.Home, "helper-"+backend+".json"))), &seen); err != nil {
			t.Fatal(err)
		}
		if seen.Home != l.Environment.Home || seen.CodexHome != filepath.Join(seen.Home, ".codex") || seen.ClaudeHome != filepath.Join(seen.Home, ".claude") ||
			seen.Directory != l.Directory || seen.Memory != "1" || seen.MCP != "false" || seen.SSH != "/local-agent" || seen.Factory != "" ||
			seen.Index != "curated kitchen index" || seen.Skill != "chef chooses verification" || seen.Repository != "repository instructions" {
			t.Fatalf("%s helper environment/discovery: %+v", backend, seen)
		}
		if backend == "claude" && (!slices.Contains(seen.Args, "--strict-mcp-config") || !slices.Contains(seen.Args, "{\"autoMemoryEnabled\":false}")) {
			t.Fatalf("Claude helper controls: %+v", seen.Args)
		}
	}
	report := l.Environment.Inspect(context.Background(), l.Directory)
	homeSource, repoSource, adminSource := false, false, false
	for _, source := range report.Instructions {
		if source.Scope == "designated home" {
			homeSource = true
		}
		if strings.HasPrefix(source.Scope, "repository/ancestor") {
			repoSource = true
		}
		if strings.HasPrefix(source.Scope, "administrator") {
			adminSource = true
		}
	}
	if !homeSource || !repoSource || !adminSource {
		t.Fatal("instruction sources were flattened into a curated-only claim")
	}
}

func TestClaudeControlsHoldIncompatibleInstalledCLI(t *testing.T) {
	t.Parallel()
	for _, config := range []fixtureConfig{{Version: "2.1.62"}, {Missing: "--strict-mcp-config"}, {Missing: "--settings"}} {
		t.Run(config.Version+config.Missing, func(t *testing.T) {
			t.Parallel()
			b, l, c := launch(t, config, "")
			s, err := b.Start(context.Background(), l, c.observe)
			if err == nil || s.Acceptance != kr.NotStarted || s.ResumeUnavailable || !strings.Contains(err.Error(), "memory/MCP") {
				t.Fatalf("control incompatibility: %+v %v", s, err)
			}
			if _, err := os.Stat(filepath.Join(l.Environment.Home, "lead.json")); !os.IsNotExist(err) {
				t.Fatal("incompatible controls launched a chef")
			}
			if len(c.all()) != 0 {
				t.Fatal("failed preparation falsely observed a running chef")
			}
		})
	}
}
