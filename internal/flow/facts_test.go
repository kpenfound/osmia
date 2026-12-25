package flow

import (
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/workspace"
)

func TestTheRunningFactoryAlwaysNamesBothHostsAndWhatEachCanDo(t *testing.T) {
	const (
		delivers       = "supported, and this service can deliver to it."
		uncredentialed = "supported, but this service has no credential for it. Its projects can be registered, but nothing is pushed and no pull request is opened for them."
		unconfigured   = "supported, but not configured on this service. No project on it can be registered now, and the work of a project already registered on it waits untouched."
	)
	for _, tc := range []struct {
		name                     string
		githubToken, gitlabToken string
		github, gitlab           string
		waits                    bool
	}{
		{"both", "github-token", "gitlab-token", delivers, delivers, false},
		{"GitHub only", "github-token", "", delivers, unconfigured, true},
		{"GitLab only", "", "gitlab-token", uncredentialed, delivers, false},
		{"neither", "", "", uncredentialed, unconfigured, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &Factory{GitHosts: map[string]workspace.Host{GitHubHost: {Token: tc.githubToken}}, Pulls: map[string]pulls.Client{GitHubHost: pulls.GitHub{Token: tc.githubToken}}}
			if tc.gitlabToken != "" {
				const base = "https://gitlab.example.com"
				f.GitHosts[GitLabHost] = workspace.Host{BaseURL: base, Token: tc.gitlabToken}
				f.Pulls[GitLabHost] = pulls.GitLab{BaseURL: base, Token: tc.gitlabToken}
			}
			said := f.RunningFactory()
			for _, want := range []string{"- github: " + tc.github + "\n", "- gitlab: " + tc.gitlab + "\n"} {
				if !strings.Contains(said, want) {
					t.Errorf("the section lacks %q", want)
				}
			}
			project := f.ProjectFacts(ProjectData{Host: GitLabHost, Upstream: "labs/uploads"})
			if !strings.HasPrefix(project, "upstream `labs/uploads`, repository host gitlab, CI setting none") || strings.Contains(project, "work waits") != tc.waits {
				t.Errorf("the GitLab project is described as %q", project)
			}
			if got := f.ProjectFacts(ProjectData{Upstream: "acme/widgets", Fork: "owner/widgets", CI: "dagger-cloud"}); got != "upstream `acme/widgets`, repository host github, CI setting dagger-cloud, fork `owner/widgets`" {
				t.Errorf("a project stored without a host is described as %q", got)
			}
			for _, secret := range []string{"-token", "https://", "example.com"} {
				if strings.Contains(said+project, secret) {
					t.Errorf("the text holds %q:\n%s\n%s", secret, said, project)
				}
			}
		})
	}
}

func TestABuildIsDescribedOnlyByWhatIsKnownOfIt(t *testing.T) {
	const (
		unstamped = "an unstamped build, which is not a known release. "
		noVersion = "a build with no release version, which is not a known release. "
	)
	for _, tc := range []struct{ name, version, commit, revision, modified, want string }{
		{"stamped", "v0.1.0", "abc123", "", "", "`v0.1.0`, built from commit `abc123`."},
		{"stamped in a checkout with changes", "v0.1.0", "abc123", "def456", "true", "`v0.1.0`, built from commit `abc123`."},
		{"stamped without a commit", "v0.1.0", "", "", "", "`v0.1.0`, with no source commit stamped."},
		{"unstamped", "dev", "", "def456", "false", unstamped + "It was built from commit `def456` with no uncommitted changes."},
		{"unstamped with changes", "dev", "", "def456", "true", unstamped + "It was built from commit `def456` with uncommitted changes, so that commit is not all of its source."},
		{"unstamped with changes unrecorded", "dev", "", "def456", "", unstamped + "It was built from commit `def456`. Whether there were uncommitted changes is unknown."},
		{"unstamped with no record", "dev", "", "", "", unstamped + "The source it was built from is unknown."},
		{"commit stamped without a version", "dev", "abc123", "", "", noVersion + "It was built from commit `abc123`. Whether there were uncommitted changes is unknown."},
		{"commit stamped without a version in a checkout with changes", "dev", "abc123", "def456", "true", noVersion + "It was built from commit `def456` with uncommitted changes, so that commit is not all of its source."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describeBuild(tc.version, tc.commit, tc.revision, tc.modified); got != tc.want {
				t.Errorf("described as %q, want %q", got, tc.want)
			}
		})
	}
}
