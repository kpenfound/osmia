package home

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func writeFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestHomeRefusesRedirectsAndCollisionsBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, dest := range []string{"home", "home/.claude", "home/.codex", "home/.config", "home/.local", "home/.kitchen-env", "home/.kitchen-env/bin/codex", "home/.claude/settings.json", "home/.codex/auth.json", "home/.claude.json"} {
		t.Run(dest, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			personal := filepath.Join(root, "personal")
			if err := os.Mkdir(personal, 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, dest)
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(personal, target); err != nil {
				t.Fatal(err)
			}
			_, err := Prepare(Options{Home: filepath.Join(root, "home"), PersonalHome: personal, Launcher: "/bin/false"})
			if err == nil || !strings.Contains(err.Error(), "indirection") {
				t.Fatalf("redirect admitted: %v", err)
			}
			entries, err := os.ReadDir(personal)
			if err != nil || len(entries) != 0 {
				t.Fatalf("wrote outside designated home: %v %v", entries, err)
			}
			if dest != "home" {
				if _, err := os.Stat(filepath.Join(root, "home/.cache")); !os.IsNotExist(err) {
					t.Fatalf("preflight wrote before rejection: %v", err)
				}
			}
		})
	}
	root := t.TempDir()
	personal := filepath.Join(root, "personal")
	if err := os.Mkdir(personal, 0700); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{personal, root, "relative"} {
		if _, err := Prepare(Options{Home: target, PersonalHome: personal, Launcher: "/bin/false"}); err == nil {
			t.Fatalf("unsafe home admitted: %s", target)
		}
	}
	home := filepath.Join(root, "home")
	collision := filepath.Join(home, ".kitchen-env/bin/claude")
	writeFixture(t, collision, "personal launcher", 0700)
	if _, err := Prepare(Options{Home: home, PersonalHome: personal, Launcher: "/bin/false"}); err == nil {
		t.Fatal("unmanaged collision admitted")
	}
	data, _ := os.ReadFile(collision)
	if string(data) != "personal launcher" {
		t.Fatal("unmanaged launcher overwritten")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !os.IsNotExist(err) {
		t.Fatal("collision preflight wrote other configuration")
	}
}

func TestHomeDiagnosticsHoldUnsupportedControlsAndPreserveAcceptedOrders(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	personal := filepath.Join(root, "personal")
	if err := os.Mkdir(personal, 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	script := "#!/bin/sh\ncase \"$*\" in\n'--version') printf 'codex-cli 0.120.0\\n';;\n'--help') printf '%s\\n' --config;;\n'--config mcp_servers={} mcp list --json') printf '[{\"name\":\"DO-NOT-REPORT-SECRET\"}]';;\n*) printf 'DO-NOT-REPORT-SECRET'; exit 1;;\nesac\n"
	writeFixture(t, filepath.Join(bin, "codex"), script, 0700)
	e, err := Prepare(Options{Home: filepath.Join(root, "home"), PersonalHome: personal, Launcher: "/bin/false", Environ: []string{"PATH=" + bin}})
	if err != nil {
		t.Fatal(err)
	}
	r := e.Inspect(context.Background(), e.Home)
	if r.ExecutionBlock("codex") == "" || !strings.Contains(r.ExecutionBlock("codex"), "MCP") {
		t.Fatalf("MCP did not hold: %+v", r.Backends)
	}
	if r.ExecutionBlock("claude") == "" {
		t.Fatal("missing CLI admitted")
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "DO-NOT-REPORT-SECRET") {
		t.Fatalf("diagnostics leaked probe output: %s %v", data, err)
	}
	storeRoot, err := config.ResolveRoot(filepath.Join(root, "server"), "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(context.Background(), storeRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Register(context.Background(), "ki_home", "Home"); err != nil {
		t.Fatal(err)
	}
	order, err := store.CreateOrder(context.Background(), "submit", "ki_home", state.Request{Text: "Build an application", Projects: []state.ProjectSelection{{Project: "p_11111111111111111111111111111111", Repository: "https://github.com/example/app", SettingsRevision: 1}}})
	if err != nil {
		t.Fatalf("preparation blocked acceptance: %v", err)
	}
	if _, err := Prepare(Options{Home: e.Home, PersonalHome: personal, Launcher: "/bin/false", Environ: []string{"PATH=" + bin}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.View(context.Background(), order.ID); err != nil {
		t.Fatalf("repair discarded accepted order: %v", err)
	}
}

func TestHomeUnsupportedClaudeMemoryAndExpiredLoginHoldExecution(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct{ name, version, auth, reason string }{
		{"memory unsupported", "2.1.58", `{"loggedIn":true}`, "memory/MCP"},
		{"expired login", "2.1.321", `{"loggedIn":true,"loginExpiresAt":"2000-01-01T00:00:00Z"}`, "expired"},
		{"missing login", "2.1.321", `{"loggedIn":false,"token":"DO-NOT-REPORT-SECRET"}`, "login"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			personal := filepath.Join(root, "personal")
			if err := os.Mkdir(personal, 0700); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(root, "bin")
			script := "#!/bin/sh\ncase \"$*\" in\n'--version') printf 'claude " + scenario.version + "\\n';;\n'--help') printf '%s\\n' --strict-mcp-config --mcp-config --settings;;\n'auth status') printf '%s' '" + scenario.auth + "';;\n*) exit 1;;\nesac\n"
			writeFixture(t, filepath.Join(bin, "claude"), script, 0700)
			e, err := Prepare(Options{Home: filepath.Join(root, "home"), PersonalHome: personal, Launcher: "/bin/false", Environ: []string{"PATH=" + bin}})
			if err != nil {
				t.Fatal(err)
			}
			status := e.CheckBackend(context.Background(), "claude", filepath.Join(bin, "claude"), e.Home)
			if !strings.Contains(status.Reason, scenario.reason) || status.Authenticated {
				t.Fatalf("incorrect preparation status: %+v", status)
			}
			if _, err := e.BackendCommand(context.Background(), "claude", e.Home, []string{"-p", "do work"}); err == nil {
				t.Fatal("execution admitted despite incomplete preparation")
			}
			if _, err := e.BackendCommand(context.Background(), "claude", e.Home, []string{"auth", "login"}); err != nil {
				t.Fatalf("normal login repair blocked: %v", err)
			}
		})
	}
}
