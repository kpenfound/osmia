package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	kitchenhome "github.com/kpenfound/osmia/internal/kitchen/home"
)

func putKitchenFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestKitchenHomeClientPreparationRepairAndHelpers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := filepath.Join(root, "osmia")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", app, "../../cmd/osmia")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build operator entry: %v\n%s", err, out)
	}
	personal := filepath.Join(root, "personal")
	putKitchenFile(t, filepath.Join(personal, ".claude/settings.json"), "personal settings", 0600)
	startup := filepath.Join(personal, "startup")
	putKitchenFile(t, startup, "printf startup-leaked > \"$HOME/startup-leaked\"\nexport HOME=/wrong\n", 0600)
	home := filepath.Join(root, "home with ' quote")
	bin := filepath.Join(root, "bin")
	for _, name := range []string{"claude", "codex"} {
		script := `#!/bin/sh
backend=` + name + `
case "$*" in
--version)
  if [ "$backend" = claude ]; then printf '2.1.321 (Claude Code)\n'; else printf 'codex-cli 0.120.0\n'; fi
  exit 0;;
--help)
  printf '%s\n' --config --strict-mcp-config --mcp-config --settings
  exit 0;;
'login --help')
  printf 'status\n'
  exit 0;;
'auth status')
  if [ -f "$HOME/.claude/logged-in" ]; then printf '{"loggedIn":true,"token":"DO-NOT-REPORT-SECRET"}'; exit 0; fi
  printf '{"loggedIn":false,"token":"DO-NOT-REPORT-SECRET"}'
  exit 1;;
'login status')
  if [ -f "$HOME/.codex/logged-in" ]; then printf 'DO-NOT-REPORT-SECRET'; exit 0; fi
  printf 'DO-NOT-REPORT-SECRET'; exit 1;;
'auth login')
  printf local-login > "$HOME/.claude/logged-in"
  exit 0;;
login)
  printf local-login > "$HOME/.codex/logged-in"
  exit 0;;
'--config mcp_servers={} mcp list --json')
  if [ -f "$PWD/mcp-block" ]; then printf '[{"name":"DO-NOT-REPORT-SECRET"}]'; else printf '[]'; fi
  exit 0;;
esac
if [ "$backend" = codex ]; then
  project="$PWD"
  profile=default
  codex_context() {
    while [ "$#" -gt 0 ]; do
      case "$1" in
      --) break;;
      --cd|-C) project="$2"; shift;;
      --cd=*) project="${1#--cd=}";;
      -C=*) project="${1#-C=}";;
      -C*) project="${1#-C}";;
      --profile|-p) profile="$2"; shift;;
      --profile=*) profile="${1#--profile=}";;
      -p=*) profile="${1#-p=}";;
      -p*) profile="${1#-p}";;
      esac
      shift
    done
  }
  codex_context "$@"
  printf '%s\n' "$project" "$profile" > "$HOME/context-codex"
fi
printf '%s\n' "$HOME" "$CODEX_HOME" "$CLAUDE_CONFIG_DIR" "$XDG_CONFIG_HOME" "$XDG_CACHE_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME" "$CLAUDE_CODE_DISABLE_AUTO_MEMORY" "$ENABLE_CLAUDEAI_MCP_SERVERS" "$SSH_AUTH_SOCK" "$PATH" > "$HOME/seen-$backend"
printf '%s\n' "$@" > "$HOME/args-$backend"
if [ "$backend" = claude ]; then
  [ "$1" = --strict-mcp-config ] && [ "$2" = --mcp-config ] && [ "$3" = '{"mcpServers":{}}' ] && [ "$4" = --settings ] && [ "$5" = '{"autoMemoryEnabled":false}' ] || exit 81
  shift 5
else
  [ "$1" = --config ] && [ "$2" = 'mcp_servers={}' ] || exit 82
  shift 2
  [ "$1" = --config ] || exit 83
  case "$2" in shell_environment_policy=*) ;; *) exit 84;; esac
  shift 2
fi
case "$1" in
to-claude) claude helper;;
to-codex) codex helper;;
to-codex-context) shift; codex "$@";;
*) printf 'ordinary turn\n';;
esac
`
		putKitchenFile(t, filepath.Join(bin, name), script, 0700)
	}
	for _, name := range []string{"git", "gh", "docker", "ssh-add", "secret-tool"} {
		putKitchenFile(t, filepath.Join(bin, name), "#!/bin/sh\nprintf 'DO-NOT-REPORT-SECRET'\nexit 1\n", 0700)
	}
	putKitchenFile(t, filepath.Join(bin, "ssh"), "#!/bin/sh\nprintf 'OpenSSH_9.2p1, OpenSSL 3.0.17\\n'\n", 0700)
	inherited := []string{
		"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + personal, "CODEX_HOME=" + personal, "CLAUDE_CONFIG_DIR=" + personal,
		"XDG_CONFIG_HOME=" + personal, "XDG_DATA_HOME=" + personal, "XDG_CACHE_HOME=" + personal, "XDG_STATE_HOME=" + personal,
		"XDG_CONFIG_DIRS=" + personal, "BASH_ENV=" + startup, "ENV=" + startup, "ZDOTDIR=" + personal,
		"GIT_CONFIG_GLOBAL=" + personal + "/private-git", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=secret",
		"NODE_OPTIONS=--require=" + personal + "/startup.js", "CLAUDE_CODE_OAUTH_TOKEN=DO-NOT-REPORT-SECRET",
		"OPENAI_API_KEY=DO-NOT-REPORT-SECRET", "OSMIA_TOKEN=DO-NOT-REPORT-SECRET", "MCP_CONFIG=DO-NOT-REPORT-SECRET",
		"SSH_AUTH_SOCK=" + root + "/local-agent", "DBUS_SESSION_BUS_ADDRESS=local-keyring", "LANG=C",
	}
	run := func(dir string, args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(app, append([]string{"client", "kitchen"}, args...)...)
		cmd.Env = inherited
		cmd.Dir = dir
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		code := 0
		if err != nil {
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			code = cmd.ProcessState.ExitCode()
		}
		return code, out.String(), errOut.String()
	}
	code, out, errOut := run(root, "prepare", "--home", home, "--json")
	var report kitchenhome.Report
	if code != 1 || errOut != "" || json.Unmarshal([]byte(out), &report) != nil || report.Home != home {
		t.Fatalf("missing login preparation: %d %s %s", code, out, errOut)
	}
	sshVersion := ""
	for _, c := range report.Capabilities {
		if c.Name == "ssh" {
			sshVersion = c.Version
		}
	}
	if sshVersion != "9.2p1" {
		t.Fatalf("SSH inventory reported a dependency version: %q", sshVersion)
	}
	for _, b := range report.Backends {
		if !b.Controls || b.Authenticated || !strings.Contains(b.Repair, "login") {
			t.Fatalf("login hold: %+v", b)
		}
	}
	if strings.Contains(out, "DO-NOT-REPORT-SECRET") {
		t.Fatal("diagnostics leaked auth output")
	}
	for _, target := range []string{"notes/general.md", ".claude/session.log", ".codex/sessions/one", ".cache/tool-cache", "orders/clone/file", ".gitconfig", ".claude/settings.json", ".codex/config.toml", ".agents/skills/custom/SKILL.md"} {
		putKitchenFile(t, filepath.Join(home, target), "retained "+target, 0600)
	}
	code, _, errOut = run(root, "shell", "--home", home, "--", "/bin/bash", "--noprofile", "--norc", "-c", "claude auth login && codex login")
	if code != 0 {
		t.Fatalf("repair shell login: %d %s", code, errOut)
	}
	code, out, errOut = run(root, "prepare", "--home", home, "--json")
	if code != 0 || json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("preparation after repair: %d %s %s", code, out, errOut)
	}
	for _, b := range report.Backends {
		if !b.Authenticated || !b.Controls || report.ExecutionBlock(b.Backend) != "" {
			t.Fatalf("repaired backend: %+v", b)
		}
	}
	for _, target := range []string{"notes/general.md", ".claude/session.log", ".codex/sessions/one", ".cache/tool-cache", "orders/clone/file", ".gitconfig", ".claude/settings.json", ".codex/config.toml", ".agents/skills/custom/SKILL.md"} {
		b, err := os.ReadFile(filepath.Join(home, target))
		if err != nil || string(b) != "retained "+target {
			t.Fatalf("preparation destroyed %s: %s %v", target, b, err)
		}
	}
	for _, lead := range []string{"claude", "codex"} {
		for _, helper := range []string{"claude", "codex"} {
			code, out, errOut = run(root, "shell", "--home", home, "--", lead, "to-"+helper)
			if code != 0 || out != "ordinary turn\n" {
				t.Fatalf("%s leading %s: %d %s %s", lead, helper, code, out, errOut)
			}
			for _, name := range []string{lead, helper} {
				seen, err := os.ReadFile(filepath.Join(home, "seen-"+name))
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(string(seen), "\n")
				want := []string{home, home + "/.codex", home + "/.claude", home + "/.config", home + "/.cache", home + "/.local/share", home + "/.local/state", "1", "false", root + "/local-agent"}
				for i, expected := range want {
					if len(lines) <= i || lines[i] != expected {
						t.Fatalf("effective %s environment: %q", name, seen)
					}
				}
				if !strings.HasPrefix(lines[10], home+"/.kitchen-env/bin:"+bin+":") {
					t.Fatalf("tool PATH not preserved: %s", lines[10])
				}
			}
		}
	}
	code, out, errOut = run(root, "shell", "--home", home, "--", "/bin/bash", "--noprofile", "--norc", "-c", `printf '%s|%s|%s|%s|%s' "${BASH_ENV-unset}" "${ENV-unset}" "${NODE_OPTIONS-unset}" "${GIT_CONFIG_COUNT-unset}" "${OPENAI_API_KEY-unset}"`)
	if code != 0 || out != "unset|unset|unset|unset|unset" {
		t.Fatalf("startup/config redirects: %d %s %s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "startup-leaked")); !os.IsNotExist(err) {
		t.Fatal("personal startup file ran")
	}
	repo := filepath.Join(root, "repository")
	putKitchenFile(t, filepath.Join(repo, "AGENTS.md"), "repository instructions", 0600)
	putKitchenFile(t, filepath.Join(root, "CLAUDE.md"), "ancestor instructions", 0600)
	putKitchenFile(t, filepath.Join(repo, "mcp-block"), "default MCP", 0600)
	code, out, errOut = run(repo, "prepare", "--home", home, "--workdir", repo, "--json")
	if code != 1 || !strings.Contains(out, repo+"/AGENTS.md") || !strings.Contains(out, root+"/CLAUDE.md") || !strings.Contains(out, "administrator") || !strings.Contains(out, "bundled") || strings.Contains(out, "DO-NOT-REPORT-SECRET") {
		t.Fatalf("effective repository inspection: %d %s %s", code, out, errOut)
	}
	code, out, errOut = run(repo, "tool", "--home", home, "--backend", "codex", "--", "exec", "do work")
	if code != 1 || out != "" || !strings.Contains(errOut, "MCP") || strings.Contains(errOut, "DO-NOT-REPORT-SECRET") {
		t.Fatalf("unsafe effective MCP admitted: %d %s %s", code, out, errOut)
	}
	emptyRepo := filepath.Join(root, "empty project")
	putKitchenFile(t, filepath.Join(emptyRepo, ".codex/config.toml"), "", 0600)
	for _, selection := range []struct {
		name string
		args func(string) []string
	}{
		{"long", func(dir string) []string { return []string{"--cd", dir, "exec", "do work"} }},
		{"short", func(dir string) []string { return []string{"-C", dir, "exec", "do work"} }},
		{"long equals", func(dir string) []string { return []string{"--cd=" + dir, "exec", "do work"} }},
		{"short attached", func(dir string) []string { return []string{"-C" + dir, "exec", "do work"} }},
		{"short equals", func(dir string) []string { return []string{"-C=" + dir, "exec", "do work"} }},
		{"subcommand", func(dir string) []string { return []string{"exec", "-C", dir, "do work"} }},
		{"relative", func(dir string) []string {
			rel, err := filepath.Rel(home, dir)
			if err != nil {
				t.Fatal(err)
			}
			return []string{"--cd", rel, "exec", "do work"}
		}},
	} {
		t.Run(selection.name, func(t *testing.T) {
			for _, project := range []string{repo, emptyRepo} {
				if err := os.RemoveAll(filepath.Join(home, "seen-codex")); err != nil {
					t.Fatal(err)
				}
				args := append([]string{"shell", "--home", home, "--", "claude", "to-codex-context"}, selection.args(project)...)
				code, out, errOut := run(root, args...)
				if project == repo {
					if code != 1 || out != "" || !strings.Contains(errOut, "MCP") || !strings.Contains(errOut, "repair shell") || strings.Contains(errOut, "DO-NOT-REPORT-SECRET") {
						t.Fatalf("helper selected unsafe project: %d %s %s", code, out, errOut)
					}
					if _, err := os.Stat(filepath.Join(home, "seen-codex")); !os.IsNotExist(err) {
						t.Fatal("helper executed in unsafe MCP context")
					}
				} else {
					if code != 0 || out != "ordinary turn\n" {
						t.Fatalf("helper selected empty MCP project: %d %s %s", code, out, errOut)
					}
					observed, err := os.ReadFile(filepath.Join(home, "context-codex"))
					if err != nil || string(observed) != emptyRepo+"\ndefault\n" {
						t.Fatalf("helper used a different project: %q %v", observed, err)
					}
				}
			}
		})
	}
	for _, flags := range [][]string{
		{"--profile", "DO-NOT-REPORT-SECRET"}, {"-p", "DO-NOT-REPORT-SECRET"},
		{"--profile=DO-NOT-REPORT-SECRET"}, {"-pDO-NOT-REPORT-SECRET"}, {"-p=DO-NOT-REPORT-SECRET"},
		{"--config", "mcp_servers.secret.command=\"DO-NOT-REPORT-SECRET\""},
		{"-c", "mcp_servers.secret.command=\"DO-NOT-REPORT-SECRET\""},
		{"--config=mcp_servers.secret.command=\"DO-NOT-REPORT-SECRET\""},
		{"-cmcp_servers.secret.command=\"DO-NOT-REPORT-SECRET\""},
		{"-c=mcp_servers.secret.command=\"DO-NOT-REPORT-SECRET\""},
		{"--enable", "DO-NOT-REPORT-SECRET"}, {"--disable=DO-NOT-REPORT-SECRET"},
	} {
		if err := os.RemoveAll(filepath.Join(home, "seen-codex")); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"shell", "--home", home, "--", "claude", "to-codex-context", "--cd", emptyRepo, "exec"}, flags...)
		args = append(args, "do work")
		code, out, errOut := run(root, args...)
		if code != 1 || out != "" || !strings.Contains(errOut, "MCP") || !strings.Contains(errOut, "omit") || strings.Contains(errOut, "DO-NOT-REPORT-SECRET") {
			t.Fatalf("helper configuration context not held safely: %d %s %s", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(home, "seen-codex")); !os.IsNotExist(err) {
			t.Fatal("helper executed an uninspected configuration context")
		}
	}
	for _, flags := range [][]string{
		{"--cd"}, {"-C"}, {"--cd="}, {"-C="}, {"--cd", ""},
		{"--cd", emptyRepo, "-C", repo, "exec", "do work"},
		{"--cd", filepath.Join(root, "missing"), "exec", "do work"},
		{"--cd", filepath.Join(repo, "mcp-block"), "exec", "do work"},
	} {
		code, out, errOut = run(root, append([]string{"shell", "--home", home, "--", "codex"}, flags...)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "directory") {
			t.Fatalf("invalid helper directory selection: %d %s %s", code, out, errOut)
		}
	}
	code, out, errOut = run(root, "shell", "--home", home, "--", "codex", "exec", "--", "--profile=literal-prompt")
	if code != 0 || out != "ordinary turn\n" {
		t.Fatalf("literal prompt after argument terminator: %d %s %s", code, out, errOut)
	}
	if err := os.Remove(filepath.Join(home, ".codex/logged-in")); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run(root, "shell", "--home", home, "--", "codex", "exec", "do work")
	if code != 1 || out != "" || !strings.Contains(errOut, "codex login") || strings.Contains(errOut, "DO-NOT-REPORT-SECRET") {
		t.Fatalf("expired login execution: %d %s %s", code, out, errOut)
	}
	b, err := os.ReadFile(filepath.Join(personal, ".claude/settings.json"))
	if err != nil || string(b) != "personal settings" {
		t.Fatal("personal configuration changed")
	}
}

func TestKitchenHomeClientRejectsInvalidPreparationArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"prepare"}, {"prepare", "--home", "/tmp/x", "--home", "/tmp/y"},
		{"shell", "--home", "/tmp/x", "--json"}, {"prepare", "--home", "/tmp/x", "--", "command"},
		{"tool", "--home", "/tmp/x", "--backend", "unknown"}, {"prepare", "--home", "/tmp/x", "--unknown"},
	} {
		code, _, errOut := runClientCommand(t, append([]string{"kitchen"}, args...)...)
		if code != 2 || errOut == "" {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
	}
	code, out, _ := runClientCommand(t, "kitchen", "--help")
	if code != 0 || !strings.Contains(out, "--home") || !strings.Contains(out, "shell") {
		t.Fatalf("help: %d %s", code, out)
	}
}
