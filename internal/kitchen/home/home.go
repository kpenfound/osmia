// Package home prepares the persistent local environment shared by kitchen chefs.
package home

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Options selects a persistent home and the operator's inherited tool environment.
type Options struct {
	Home         string
	PersonalHome string
	Environ      []string
	Launcher     string
}

// Environment supplies identical tool settings to repair shells, leads and helpers.
type Environment struct {
	Home   string
	vars   []string
	native map[string]string
}

var configurationPaths = []string{".claude.json", ".claude/settings.json", ".claude/settings.local.json", ".claude/.credentials.json", ".codex/config.toml", ".codex/auth.json", ".gitconfig", ".config/git/config", ".config/gh/hosts.yml", ".docker/config.json"}

var directories = []string{".claude", ".codex", ".agents", ".config", ".cache", ".local/share", ".local/state", ".docker", ".gnupg", ".ssh", ".kitchen-env/bin"}

// Prepare preserves existing home contents and installs only reserved launch wrappers.
// It refuses redirected destinations and unmanaged wrapper collisions before writing.
func Prepare(o Options) (*Environment, error) {
	if !filepath.IsAbs(o.Home) || o.Home == string(filepath.Separator) {
		return nil, errors.New("choose an absolute persistent kitchen home other than the filesystem root")
	}
	designated := filepath.Clean(o.Home)
	personal, err := filepath.Abs(o.PersonalHome)
	if err != nil || o.PersonalHome == "" {
		return nil, errors.New("cannot establish the personal home; choose a separate kitchen home")
	}
	personal, err = filepath.EvalSymlinks(personal)
	if err != nil {
		return nil, errors.New("cannot resolve the personal home")
	}
	rel, err := filepath.Rel(designated, personal)
	if err != nil || rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return nil, errors.New("the kitchen home must be separate from, and must not contain, the personal home")
	}
	if err := refuseLinks(designated); err != nil {
		return nil, err
	}
	for _, dir := range append(slices.Clone(directories), configurationPaths...) {
		if err := refuseLinks(filepath.Join(designated, dir)); err != nil {
			return nil, err
		}
	}
	e := &Environment{Home: designated, native: make(map[string]string)}
	e.vars = environment(designated, o.Environ)
	for _, name := range []string{"claude", "codex"} {
		e.native[name] = findTool(name, e.vars, designated)
	}
	if !filepath.IsAbs(o.Launcher) {
		return nil, errors.New("the kitchen launcher must be an absolute executable path")
	}
	wrappers := map[string]string{}
	for _, name := range []string{"claude", "codex"} {
		wrappers[".kitchen-env/bin/"+name] = "#!/bin/sh\nexec " + quote(o.Launcher) + " client kitchen tool --home " + quote(designated) + " --backend " + name + " -- \"$@\"\n"
	}
	for path, content := range wrappers {
		full := filepath.Join(designated, path)
		if err := refuseLinks(full); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(full)
		if err == nil && string(b) != content {
			return nil, errors.New("reserved kitchen launcher collision; inspect .kitchen-env/bin and move conflicting files aside, then rerun preparation")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("cannot inspect reserved kitchen launchers")
		}
	}
	if err := makeHome(designated); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(designated)
	if err != nil {
		return nil, errors.New("cannot open the designated kitchen home")
	}
	defer root.Close()
	for _, dir := range directories {
		if err := root.MkdirAll(dir, 0700); err != nil {
			return nil, errors.New("cannot create kitchen tool directories; inspect permissions and redirects")
		}
	}
	for path, content := range wrappers {
		f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if errors.Is(err, os.ErrExist) {
			b, readErr := root.ReadFile(path)
			if readErr == nil && string(b) == content {
				continue
			}
		}
		if err != nil {
			return nil, errors.New("cannot install kitchen launcher; inspect reserved files and rerun preparation")
		}
		_, writeErr := f.WriteString(content)
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			return nil, errors.New("kitchen launcher write interrupted; inspect .kitchen-env/bin and rerun preparation")
		}
	}
	for i, entry := range e.vars {
		if strings.HasPrefix(entry, "PATH=") {
			e.vars[i] = "PATH=" + filepath.Join(designated, ".kitchen-env/bin") + string(os.PathListSeparator) + strings.TrimPrefix(entry, "PATH=")
		}
	}
	return e, nil
}

func refuseLinks(path string) error {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err == nil && (info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && current != path)) {
			return errors.New("unsafe kitchen destination indirection; remove the redirect or choose a direct absolute home")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot inspect kitchen destination; check permissions")
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	return nil
}

func makeHome(path string) error {
	parent := filepath.Dir(path)
	if _, err := os.Stat(parent); errors.Is(err, os.ErrNotExist) {
		if err := makeHome(parent); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return errors.New("cannot open kitchen home parent")
	}
	defer root.Close()
	err = root.Mkdir(filepath.Base(path), 0700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot create designated kitchen home")
	}
	return refuseLinks(path)
}

func environment(home string, inherited []string) []string {
	allowed := []string{"PATH", "TERM", "COLORTERM", "LANG", "LANGUAGE", "TZ", "USER", "LOGNAME", "SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_TTY", "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR", "DISPLAY", "WAYLAND_DISPLAY", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "NVM_DIR", "VOLTA_HOME", "ASDF_DATA_DIR", "MISE_DATA_DIR", "RUSTUP_HOME", "CARGO_HOME", "GOPATH", "JAVA_HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"}
	values := map[string]string{}
	for _, entry := range inherited {
		k, v, ok := strings.Cut(entry, "=")
		if ok && (slices.Contains(allowed, k) || strings.HasPrefix(k, "LC_")) {
			values[k] = v
		}
	}
	parts := []string{}
	for _, part := range filepath.SplitList(values["PATH"]) {
		if filepath.IsAbs(part) && filepath.Clean(part) != filepath.Join(home, ".kitchen-env/bin") {
			parts = append(parts, part)
		}
	}
	values["PATH"] = strings.Join(parts, string(os.PathListSeparator))
	if values["PATH"] == "" {
		values["PATH"] = "/usr/local/bin:/usr/bin:/bin"
	}
	for k, v := range map[string]string{
		"HOME": home, "CODEX_HOME": filepath.Join(home, ".codex"), "CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"),
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"XDG_DATA_HOME": filepath.Join(home, ".local/share"), "XDG_STATE_HOME": filepath.Join(home, ".local/state"),
		"XDG_CONFIG_DIRS": "/etc/xdg", "XDG_DATA_DIRS": "/usr/local/share:/usr/share",
		"DOCKER_CONFIG": filepath.Join(home, ".docker"), "GNUPGHOME": filepath.Join(home, ".gnupg"),
		"GIT_CONFIG_GLOBAL": filepath.Join(home, ".gitconfig"), "GH_CONFIG_DIR": filepath.Join(home, ".config/gh"),
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1", "ENABLE_CLAUDEAI_MCP_SERVERS": "false", "SHELL": "/bin/bash",
	} {
		values[k] = v
	}
	result := make([]string, 0, len(values))
	for k, v := range values {
		result = append(result, k+"="+v)
	}
	sort.Strings(result)
	return result
}

func envValue(env []string, key string) string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func findTool(name string, env []string, home string) string {
	for _, dir := range filepath.SplitList(envValue(env, "PATH")) {
		if filepath.Clean(dir) == filepath.Join(home, ".kitchen-env/bin") {
			continue
		}
		path := filepath.Join(dir, name)
		if stat, err := os.Stat(path); err == nil && !stat.IsDir() && stat.Mode()&0111 != 0 {
			return path
		}
	}
	return ""
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// Environ returns a copy of the effective environment without exposing it in diagnostics.
func (e *Environment) Environ() []string {
	return slices.Clone(e.vars)
}

// Command resolves tools through the effective PATH, including both helper wrappers.
func (e *Environment) Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	path := name
	if !strings.ContainsRune(name, filepath.Separator) {
		path = findTool(name, e.vars, "")
	}
	if path == "" {
		path = filepath.Join(e.Home, ".kitchen-env", "missing-executable")
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = e.Environ()
	cmd.Dir = e.Home
	return cmd
}

// Shell opens bash without user or system startup files in the chef environment.
// Arguments run a command through bash; no arguments open an ordinary interactive shell.
func (e *Environment) Shell(ctx context.Context, args []string) *exec.Cmd {
	flags := []string{"--noprofile", "--norc"}
	if len(args) == 0 {
		flags = append(flags, "-i")
	} else {
		flags = append(flags, "-c", "exec \"$@\"", "kitchen-shell")
		flags = append(flags, args...)
	}
	return e.Command(ctx, "/bin/bash", flags...)
}

type limitedOutput struct{ bytes.Buffer }

func (b *limitedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if b.Len() < 65536 {
		b.Buffer.Write(p[:min(len(p), 65536-b.Len())])
	}
	return n, nil
}

func (e *Environment) probe(ctx context.Context, dir, path string, args ...string) ([]byte, bool) {
	if path == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := e.Command(ctx, path, args...)
	cmd.Dir = dir
	var out limitedOutput
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err == nil && out.Len() < 65536
}

// BackendCommand checks effective defaults and login before a chef or helper launch.
// CLI maintenance commands retain their ordinary login and inspection behavior.
func (e *Environment) BackendCommand(ctx context.Context, backend, dir string, args []string) (*exec.Cmd, error) {
	executable, exists := e.native[backend]
	if !exists || executable == "" {
		return nil, errors.New("CLI unavailable; install it on PATH and rerun preparation")
	}
	if len(args) > 0 && slices.Contains([]string{"--version", "--help", "-h", "login", "logout", "auth", "mcp", "doctor", "update", "completion", "completions"}, args[0]) {
		cmd := e.Command(ctx, executable, args...)
		cmd.Dir = dir
		return cmd, nil
	}
	if backend == "codex" {
		var err error
		dir, args, err = codexDirectory(dir, args)
		if err != nil {
			return nil, err
		}
	}
	if backend == "claude" {
		for _, arg := range args {
			if arg == "--" {
				break
			}
			key, _, _ := strings.Cut(arg, "=")
			if slices.Contains([]string{"--settings", "--mcp-config", "--strict-mcp-config", "--bare", "--safe-mode", "--restricted"}, key) {
				return nil, errors.New("the Claude configuration overrides or minimal modes cannot preserve inspected memory, MCP and instruction discovery; omit these switches, configure ordinary defaults in the kitchen repair shell and rerun preparation")
			}
		}
	}
	status := e.CheckBackend(ctx, backend, executable, dir)
	if !status.Controls || !status.Authenticated {
		return nil, fmt.Errorf("%s; %s", status.Reason, status.Repair)
	}
	switch backend {
	case "claude":
		args = append([]string{"--strict-mcp-config", "--mcp-config", "{\"mcpServers\":{}}", "--settings", "{\"autoMemoryEnabled\":false}"}, args...)
	case "codex":
		args = append([]string{"--config", "mcp_servers={}", "--config", codexShellPolicy(e.vars)}, args...)
	}
	cmd := e.Command(ctx, executable, args...)
	cmd.Dir = dir
	return cmd, nil
}

func codexDirectory(dir string, args []string) (string, []string, error) {
	selected := ""
	launchArgs := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			launchArgs = append(launchArgs, args[i:]...)
			break
		}
		key, value, hasValue := strings.Cut(arg, "=")
		if strings.HasPrefix(arg, "-C") {
			key = "-C"
			value = strings.TrimPrefix(strings.TrimPrefix(arg, "-C"), "=")
			hasValue = len(arg) > len("-C")
		}
		switch {
		case key == "--cd" || key == "-C":
			if !hasValue {
				i++
				if i == len(args) {
					return "", nil, errors.New("codex directory selection needs an existing directory; supply --cd PATH or -C PATH")
				}
				value = args[i]
			}
			if value == "" || selected != "" {
				return "", nil, errors.New("codex directory selection must name exactly one existing directory; use one --cd PATH or -C PATH")
			}
			selected = value
		case key == "--profile" || key == "--config" || key == "--enable" || key == "--disable" ||
			strings.HasPrefix(arg, "-p") || strings.HasPrefix(arg, "-c"):
			return "", nil, errors.New("codex MCP inspection cannot verify profile, configuration or feature overrides; omit --profile/-p, --config/-c and --enable/--disable, configure the selected project's defaults in the repair shell, then rerun preparation")
		default:
			launchArgs = append(launchArgs, arg)
		}
	}
	if selected == "" {
		return dir, launchArgs, nil
	}
	if !filepath.IsAbs(selected) {
		selected = filepath.Join(dir, selected)
	}
	resolved, err := filepath.Abs(selected)
	if err == nil {
		resolved, err = filepath.EvalSymlinks(resolved)
	}
	if err != nil {
		return "", nil, errors.New("cannot resolve the Codex directory selection; choose an existing accessible directory with --cd PATH or -C PATH")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", nil, errors.New("codex directory selection must be an existing accessible directory; repair the path supplied to --cd or -C")
	}
	return resolved, launchArgs, nil
}
