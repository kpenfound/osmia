package flow

import (
	"cmp"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/buildinfo"
	"github.com/kpenfound/osmia/internal/pulls"
)

// DeliveryHosts lists, in order, the repository hosts whose credential lets
// this service push branches and open pull requests.
func (f *Factory) DeliveryHosts() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(f.Pulls)), func(name string) bool { return !pulls.Credentialed(f.Pulls[name]) })
}

// ProjectFacts says what an agent is told of a project's settings: its
// upstream, repository host, CI and fork, and whether its work waits because
// this service has no configuration for its host.
func (f *Factory) ProjectFacts(p ProjectData) string {
	facts := fmt.Sprintf("upstream `%s`, repository host %s, CI setting %s", p.Upstream, host(p), cmp.Or(p.CI, NoCI))
	if p.Fork != "" {
		facts += fmt.Sprintf(", fork `%s`", p.Fork)
	}
	if _, err := f.GitHostOf(p); err != nil {
		facts += fmt.Sprintf("; the running service has no configuration for %s, so this project's work waits", host(p))
	}
	return facts
}

// RunningFactory is the section that tells an agent what the service running
// its turn is: the repository hosts it supports and can deliver to, its
// version, and why a project's code does not answer either.
func (f *Factory) RunningFactory() string {
	var revision, modified string
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
	}
	var b, facts strings.Builder
	facts.WriteString("These are facts about the Osmia service running this turn, taken from it when the turn was prepared. They describe no project's code.\n\n")
	fmt.Fprintf(&facts, "- Version: %s\n", describeBuild(buildinfo.Version, buildinfo.Commit, revision, modified))
	fmt.Fprintf(&facts, "- Osmia supports two repository hosts, %s and %s, and each project lives on one of them.\n", GitHubHost, GitLabHost)
	delivers := f.DeliveryHosts()
	for _, name := range []string{GitHubHost, GitLabHost} {
		_, err := f.GitHostOf(ProjectData{Host: name})
		fmt.Fprintf(&facts, "- %s: %s\n", name, describeHost(err == nil, slices.Contains(delivers, name)))
	}
	facts.WriteString(`
Code you read, in your view or through a tool, is a project's code at the commit it was taken from. It can differ from the running service even when the project is Osmia itself or a fork of it, because the service can be built from another commit or branch. So code or documentation missing there does not show that the running service lacks a capability. When you are asked what this service can do beyond the facts above, say what is not known. This applies to the running service only: what a project's own code does is still settled by reading it.`)
	section(&b, "The running factory", facts.String())
	return b.String()
}

func describeHost(configured, delivers bool) string {
	switch {
	case !configured:
		return "supported, but not configured on this service. No project on it can be registered now, and the work of a project already registered on it waits untouched."
	case !delivers:
		return "supported, but this service has no credential for it. Its projects can be registered, but nothing is pushed and no pull request is opened for them."
	default:
		return "supported, and this service can deliver to it."
	}
}

func describeBuild(version, commit, revision, modified string) string {
	if version != "" && version != "dev" {
		if commit == "" {
			return fmt.Sprintf("`%s`, with no source commit stamped.", version)
		}
		return fmt.Sprintf("`%s`, built from commit `%s`.", version, commit)
	}
	build := "an unstamped build, which is not a known release. "
	if commit != "" {
		build = "a build with no release version, which is not a known release. "
	}
	if revision == "" {
		revision, modified = commit, ""
	}
	if revision == "" {
		return build + "The source it was built from is unknown."
	}
	switch modified {
	case "true":
		return build + fmt.Sprintf("It was built from commit `%s` with uncommitted changes, so that commit is not all of its source.", revision)
	case "false":
		return build + fmt.Sprintf("It was built from commit `%s` with no uncommitted changes.", revision)
	default:
		return build + fmt.Sprintf("It was built from commit `%s`. Whether there were uncommitted changes is unknown.", revision)
	}
}
