package home

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
)

func codexShellPolicy(environ []string) string {
	protected := []string{"HOME", "PATH", "SHELL", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CONFIG_DIRS", "XDG_DATA_DIRS", "GH_CONFIG_DIR", "GIT_CONFIG_GLOBAL", "DOCKER_CONFIG", "GNUPGHOME", "CLAUDE_CODE_DISABLE_AUTO_MEMORY", "ENABLE_CLAUDEAI_MCP_SERVERS", "SSH_AUTH_SOCK", "SSH_AGENT_PID", "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR"}
	values := map[string]string{"BASH_ENV": "", "ENV": "", "ZDOTDIR": "", "NODE_OPTIONS": "", "PYTHONPATH": "", "PYTHONSTARTUP": ""}
	for _, key := range protected {
		values[key] = ""
	}
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		if slices.Contains(protected, key) {
			values[key] = value
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]string, 0, len(keys))
	for _, key := range keys {
		value, _ := json.Marshal(values[key])
		entries = append(entries, key+"="+string(value))
	}
	return `shell_environment_policy={inherit="all",ignore_default_excludes=true,exclude=[],include_only=[],set={` + strings.Join(entries, ",") + `}}`
}
