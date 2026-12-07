package home

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Capability reports a bounded observation without command output or configuration values.
type Capability struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Version string `json:"version,omitempty"`
}

// BackendStatus separates required configuration controls from current login evidence.
type BackendStatus struct {
	Backend       string `json:"backend"`
	Version       string `json:"version,omitempty"`
	Controls      bool   `json:"controls"`
	Authenticated bool   `json:"authenticated"`
	Reason        string `json:"reason,omitempty"`
	Repair        string `json:"repair"`
}

// InstructionSource reports discovery locations, never the content of instructions.
type InstructionSource struct {
	Path   string `json:"path"`
	Scope  string `json:"scope"`
	Status string `json:"status"`
}

// Report describes the current environment; it is not a stored readiness certificate.
type Report struct {
	Home         string              `json:"home"`
	Backends     []BackendStatus     `json:"backends"`
	Capabilities []Capability        `json:"capabilities"`
	Instructions []InstructionSource `json:"instructions"`
	Limits       []string            `json:"limits"`
}

var versionNumber = regexp.MustCompile(`(?:^|[[:space:]])(?:v|go)?([0-9]+\.[0-9]+\.[0-9]+)(?:$|[[:space:](+-])`)

var sshVersionNumber = regexp.MustCompile(`(?:^|[[:space:]])OpenSSH_([0-9]+\.[0-9]+(?:p[0-9]+)?)(?:,|[[:space:]]|$)`)

func version(output []byte) string {
	if m := sshVersionNumber.FindSubmatch(output); len(m) > 1 {
		return string(m[1])
	}
	m := versionNumber.FindSubmatch(output)
	if len(m) < 2 {
		return ""
	}
	return string(m[1])
}

func supportedMemory(v string) bool {
	p := strings.Split(v, ".")
	if len(p) != 3 {
		return false
	}
	minor, _ := strconv.Atoi(p[1])
	patch, _ := strconv.Atoi(p[2])
	return p[0] == "2" && (minor > 1 || (minor == 1 && patch >= 63))
}

// CheckBackend checks controls and login in the actual launch directory.
// Missing authentication blocks execution only; order acceptance is independent.
func (e *Environment) CheckBackend(ctx context.Context, backend, executable, dir string) BackendStatus {
	b := BackendStatus{Backend: backend}
	switch backend {
	case "claude":
		b.Repair = "Open the kitchen repair shell and run claude auth login, then rerun preparation."
	case "codex":
		b.Repair = "Open the kitchen repair shell and run codex login, then rerun preparation."
	default:
		b.Reason = "unsupported kitchen backend"
		return b
	}
	output, ok := e.probe(ctx, dir, executable, "--version")
	b.Version = version(output)
	if !ok || b.Version == "" {
		b.Reason = "CLI missing or version unavailable; install a supported CLI on PATH and rerun preparation"
		return b
	}
	help, ok := e.probe(ctx, dir, executable, "--help")
	if !ok {
		b.Reason = "cannot inspect supported CLI controls; repair the installation and rerun preparation"
		return b
	}
	if backend == "claude" {
		if !supportedMemory(b.Version) || !strings.Contains(string(help), "--strict-mcp-config") || !strings.Contains(string(help), "--mcp-config") || !strings.Contains(string(help), "--settings") {
			b.Reason = "required Claude memory/MCP controls unavailable; install Claude Code 2.1.63 or later in major version 2 with strict MCP and settings support"
			return b
		}
		for _, path := range claudeManagedPaths() {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				b.Reason = "administrator Claude policy needs inspection; managed MCP or settings may override required defaults"
				return b
			}
		}
		b.Controls = true
		output, ok = e.probe(ctx, dir, executable, "auth", "status")
		var auth struct {
			LoggedIn       bool    `json:"loggedIn"`
			LoginExpiresAt *string `json:"loginExpiresAt"`
		}
		b.Authenticated = ok && json.Unmarshal(output, &auth) == nil && auth.LoggedIn
		if auth.LoginExpiresAt != nil {
			expires, err := time.Parse(time.RFC3339, *auth.LoginExpiresAt)
			b.Authenticated = b.Authenticated && err == nil && expires.After(time.Now())
		}
	} else {
		if !strings.Contains(string(help), "--config") {
			b.Reason = "Codex configuration override unsupported; install a CLI with --config and mcp list --json support"
			return b
		}
		output, ok = e.probe(ctx, dir, executable, "--config", "mcp_servers={}", "mcp", "list", "--json")
		var servers []json.RawMessage
		if !ok || json.Unmarshal(output, &servers) != nil || strings.TrimSpace(string(output)) == "null" || len(servers) != 0 {
			b.Reason = "Codex default MCP loading cannot be disabled in this directory; inspect codex mcp list and local/project/admin configuration in the repair shell"
			return b
		}
		b.Controls = true
		help, ok = e.probe(ctx, dir, executable, "login", "--help")
		if ok && strings.Contains(string(help), "status") {
			_, b.Authenticated = e.probe(ctx, dir, executable, "login", "status")
		}
	}
	if !b.Authenticated {
		b.Reason = "login missing, expired or not verifiable through the supported CLI status command"
	}
	return b
}

// Inspect observes installed tools in the effective home and reports instruction sources.
func (e *Environment) Inspect(ctx context.Context, dir string) Report {
	r := Report{Home: e.Home, Limits: []string{
		"Configuration separation only; chefs retain ordinary local filesystem and tool access.",
		"Repository and ancestor instructions remain authoritative. Custom instruction filenames, external files and hooks configured in CLI settings need local inspection. Administrator, managed, plugin and bundled instructions or skills may also load; this inventory is not exhaustive.",
		"PATH wrappers apply defaults to ordinary same-backend and cross-backend helper launches. Absolute executable paths, explicit environment changes and login shells can bypass them.",
		"Authentication status is a local CLI observation, not proof of refresh, model access, publication or signing. No personal authentication files are copied or linked; use ordinary local login when reuse is not demonstrated.",
		"Skills synchronization and execution admission are separate checks. Recheck controls and login in each actual project directory before launch.",
	}}
	for _, backend := range []string{"claude", "codex"} {
		r.Backends = append(r.Backends, e.CheckBackend(ctx, backend, e.native[backend], dir))
	}
	for _, tool := range []struct {
		name string
		args []string
	}{
		{"git", []string{"--version"}}, {"gh", []string{"--version"}}, {"bash", []string{"--version"}},
		{"ssh", []string{"-V"}}, {"gpg", []string{"--version"}}, {"docker", []string{"--version"}},
		{"node", []string{"--version"}}, {"python3", []string{"--version"}}, {"go", []string{"version"}},
		{"mise", []string{"--version"}}, {"asdf", []string{"--version"}}, {"volta", []string{"--version"}},
		{"fnm", []string{"--version"}}, {"secret-tool", []string{"--version"}}, {"security", []string{"help"}},
	} {
		path := findTool(tool.name, e.vars, e.Home)
		c := Capability{Name: tool.name, Status: "unavailable", Reason: "not found on the effective PATH"}
		if path != "" {
			out, ok := e.probe(ctx, dir, path, tool.args...)
			c.Status, c.Reason = "installed", "version probe failed or unsupported; command output withheld"
			if ok {
				c.Version, c.Reason = version(out), "command responds; operational access not established"
			}
		}
		r.Capabilities = append(r.Capabilities, c)
	}
	for _, check := range []struct {
		name, tool string
		args       []string
	}{
		{"github-auth", "gh", []string{"auth", "status"}},
		{"docker-engine", "docker", []string{"info", "--format", "{{.ServerVersion}}"}},
		{"ssh-agent", "ssh-add", []string{"-l"}},
		{"git-signing-configured", "git", []string{"config", "--get", "user.signingkey"}},
		{"git-signing-enabled", "git", []string{"config", "--bool", "--get", "commit.gpgsign"}},
	} {
		out, ok := e.probe(ctx, dir, findTool(check.tool, e.vars, e.Home), check.args...)
		if check.name == "git-signing-enabled" {
			ok = ok && strings.TrimSpace(string(out)) == "true"
		}
		c := Capability{Name: check.name, Status: "unavailable", Reason: "capability probe failed; configure in the kitchen repair shell"}
		if ok {
			c.Status, c.Reason = "observed", "probe succeeded; secret values withheld; actual publication/signing remains untested"
		}
		r.Capabilities = append(r.Capabilities, c)
	}
	for _, name := range []string{"NVM_DIR", "VOLTA_HOME", "ASDF_DATA_DIR", "MISE_DATA_DIR", "SSH_AUTH_SOCK", "DBUS_SESSION_BUS_ADDRESS"} {
		status := "absent"
		if envValue(e.vars, name) != "" {
			status = "inherited"
		}
		r.Capabilities = append(r.Capabilities, Capability{Name: name, Status: status, Reason: "location/value withheld; useful tool or same-machine agent access only"})
	}
	r.Instructions = instructionSources(e.Home, dir)
	return r
}

// ExecutionBlock returns the current reason execution must wait for this backend.
func (r Report) ExecutionBlock(backend string) string {
	for _, b := range r.Backends {
		if b.Backend == backend {
			if b.Controls && b.Authenticated {
				return ""
			}
			return b.Reason + "; " + b.Repair
		}
	}
	return "backend has not been inspected"
}

func claudeManagedPaths() []string {
	return []string{"/etc/claude-code/managed-mcp.json", "/etc/claude-code/managed-settings.json", "/etc/claude-code/managed-settings.d", "/Library/Application Support/ClaudeCode/managed-mcp.json", "/Library/Application Support/ClaudeCode/managed-settings.json"}
}

func instructionSources(home, dir string) []InstructionSource {
	var result []InstructionSource
	add := func(path, scope string) {
		status := "absent"
		if _, err := os.Stat(path); err == nil {
			status = "present; content not read"
		} else if !os.IsNotExist(err) {
			status = "inspection unavailable"
		}
		result = append(result, InstructionSource{Path: path, Scope: scope, Status: status})
	}
	for _, path := range []string{".claude/CLAUDE.md", ".claude/rules", ".claude/skills", ".claude/agents", ".claude/commands", ".claude/plugins", ".claude/settings.json", ".claude/settings.local.json", ".claude.json", ".codex/AGENTS.md", ".codex/AGENTS.override.md", ".codex/config.toml", ".codex/skills", ".codex/skills/.system", ".agents/skills"} {
		add(filepath.Join(home, path), "designated home")
	}
	for current := filepath.Clean(dir); ; current = filepath.Dir(current) {
		for _, path := range []string{"AGENTS.md", "AGENTS.override.md", "CLAUDE.md", "CLAUDE.local.md", ".claude/CLAUDE.md", ".claude/rules", ".claude/settings.json", ".mcp.json", ".codex/config.toml", ".agents/skills"} {
			add(filepath.Join(current, path), "repository/ancestor; effective discovery depends on CLI and trust settings")
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	for _, path := range append(claudeManagedPaths(), "/etc/claude-code/CLAUDE.md", "/etc/codex/config.toml", "/etc/codex/requirements.toml") {
		add(path, "administrator; may not be excludable")
	}
	return result
}

// String renders bounded capability observations without raw subprocess output.
func (b BackendStatus) String() string {
	return fmt.Sprintf("%s %s: controls=%t authenticated=%t %s %s", b.Backend, b.Version, b.Controls, b.Authenticated, b.Reason, b.Repair)
}
