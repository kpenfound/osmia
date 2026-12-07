package config

import (
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent"
)

const daggerReviewerProfile = "\n[profiles.dagger_review]\nagent = 'dagger'\nmodel = 'openai-codex/gpt-6.2-sol'\n"

func TestDaggerReviewProfileSelectsBrokeredExecution(t *testing.T) {
	cfg, err := load(fixture(t, topConfig+daggerReviewerProfile+"[roles.reviewer]\nprofile = 'dagger_review'\n", projectConfig))
	if err != nil {
		t.Fatal(err)
	}
	p, settings, err := cfg.Execution("reviewer", "dagger_review")
	if err != nil || p.Backend != agent.AgentDagger || p.Effort != "" || !settings.BrokeredReview || settings.Mode != agent.SandboxNone {
		t.Fatalf("review profile %+v and execution %+v: %v", p, settings, err)
	}
	if cfg.RoleExecution("mason").BrokeredReview {
		t.Fatal("mason received the reviewer execution mode")
	}
}

func TestDaggerReviewProfileRejectsIncompatibleRolesAndSettings(t *testing.T) {
	for name, tc := range map[string]struct{ config, reason string }{
		"mason":              {"[roles.mason]\nprofile = 'dagger_review'\n", "reviewer role"},
		"sbx":                {"[roles.reviewer]\nprofile = 'dagger_review'\nsandbox = 'sbx'\n", "sandbox none"},
		"fallback":           {"fallback = 'default'\n", "cannot fall back"},
		"effort":             {"effort = 'high'\n", "provider configuration sets effort"},
		"committee override": {"[committee]\nprofiles = ['dagger_review']\n", "only to the reviewer"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(fixture(t, topConfig+daggerReviewerProfile+tc.config, projectConfig))
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("config error: %v; want %q", err, tc.reason)
			}
		})
	}
}
