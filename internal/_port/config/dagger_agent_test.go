package config

import (
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent"
)

const daggerProfile = "\n[profiles.dagger_agent]\nagent = 'dagger'\nmodel = 'openai-codex/gpt-6.2-sol'\n"

func TestAllFactoryRolesCanSelectDaggerProfiles(t *testing.T) {
	cfg, err := load(fixture(t, "version = 1\n[profiles.default]\nagent = 'dagger'\nmodel = 'openai-codex/gpt-6.2-sol'\n"+managedDagger, projectConfig))
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range roleNames {
		p, settings, err := cfg.Execution(role, "default")
		if err != nil || p.Backend != agent.AgentDagger || p.Effort != "" || settings.DaggerAgent == nil || settings.DaggerAgent.Engine != cfg.Dagger.Resolve().Address || settings.Mode != agent.SandboxNone {
			t.Fatalf("%s profile %+v and execution %+v: %v", role, p, settings, err)
		}
	}
}

func TestDaggerProfileRejectsIncompatibleSettings(t *testing.T) {
	for name, tc := range map[string]struct{ config, reason string }{
		"sbx":              {"[roles.mason]\nprofile = 'dagger_agent'\nsandbox = 'sbx'\n", "sandbox none"},
		"fallback":         {"fallback = 'default'\n", "cannot fall back"},
		"effort":           {"effort = 'high'\n", "provider configuration sets effort"},
		"committee on sbx": {"[committee]\nprofiles = ['dagger_agent']\n[roles.committee]\nsandbox = 'sbx'\n", "sandbox none"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(fixture(t, topConfig+daggerProfile+tc.config+managedDagger, projectConfig))
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("config error: %v; want %q", err, tc.reason)
			}
		})
	}
}
