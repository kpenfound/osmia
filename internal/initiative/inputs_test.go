package initiative

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/issues"
)

// gitlabBase is the configured GitLab web base a hosted fake reports, standing
// in for a self-managed instance so the canonical URL is visibly not github.com.
const gitlabBase = "https://gitlab.example.com"

// fakeIssues records the calls the advocate's issue read makes so the
// per-project resolution and the Ref it builds can be asserted. It satisfies
// flow.Issues (issues.Client plus issues.Discovery) and, deliberately, does not
// implement issues.Hosted, so it stands for a GitHub client.
type fakeIssues struct {
	searched    bool
	searchRepo  string
	searchText  string
	searchState string
	summaries   []issues.Summary

	read    bool
	readRef issues.Ref
	issue   issues.Issue
}

func (f *fakeIssues) Fetch(context.Context, issues.Ref) (string, error) { return "", nil }

func (f *fakeIssues) Search(_ context.Context, repository, text, state string) ([]issues.Summary, error) {
	f.searched, f.searchRepo, f.searchText, f.searchState = true, repository, text, state
	return f.summaries, nil
}

func (f *fakeIssues) Read(_ context.Context, ref issues.Ref) (issues.Issue, error) {
	f.read, f.readRef = true, ref
	return f.issue, nil
}

// hostedIssues adds the issues.Hosted capability to a fake, standing for a
// GitLab client whose configured base becomes the Ref host.
type hostedIssues struct {
	*fakeIssues
	base string
}

func (h hostedIssues) IssueHost() string { return h.base }

// bothHosts resolves a GitHub client under GitHubHost and a GitLab client
// (carrying issues.Hosted) under GitLabHost, so a project's read resolves one
// host while the other stays untouched.
func bothHosts() (*flow.Factory, *fakeIssues, *fakeIssues) {
	github := &fakeIssues{}
	gitlab := &fakeIssues{}
	factory := &flow.Factory{Issues: map[string]flow.Issues{
		flow.GitHubHost: github,
		flow.GitLabHost: hostedIssues{fakeIssues: gitlab, base: gitlabBase},
	}}
	return factory, github, gitlab
}

func run(factory *flow.Factory, project flow.ProjectData) *activation {
	return &activation{service: service{factory: factory}, project: project}
}

func TestAdvocateReadsIssueThroughTheProjectHost(t *testing.T) {
	const number = 5
	opened := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		name     string
		host     string
		upstream string
		wantHost string
		wantURL  string
		owner    string
		repo     string
	}{
		{
			name:     "gitlab nested path carries the configured base",
			host:     flow.GitLabHost,
			upstream: "group/subgroup/widget",
			wantHost: gitlabBase,
			wantURL:  gitlabBase + "/group/subgroup/widget/-/issues/5",
			owner:    "group",
			repo:     "subgroup/widget",
		},
		{
			name:     "github by default leaves the host unset",
			host:     "",
			upstream: "acme/shop",
			wantHost: "",
			wantURL:  "https://github.com/acme/shop/issues/5",
			owner:    "acme",
			repo:     "shop",
		},
		{
			name:     "github named explicitly leaves the host unset",
			host:     flow.GitHubHost,
			upstream: "acme/shop",
			wantHost: "",
			wantURL:  "https://github.com/acme/shop/issues/5",
			owner:    "acme",
			repo:     "shop",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			factory, github, gitlab := bothHosts()
			mine, other := github, gitlab
			if tc.host == flow.GitLabHost {
				mine, other = gitlab, github
			}
			mine.issue = issues.Issue{
				Summary:  issues.Summary{Number: number, Title: "Flaky checkout", URL: "https://host/web", CreatedAt: opened},
				Body:     "steps",
				Comments: []issues.Comment{{Author: "sam", Body: "seen it", CreatedAt: opened.Add(time.Hour)}},
			}
			out, err := run(factory, flow.ProjectData{Host: tc.host, Upstream: tc.upstream}).
				read(context.Background(), "issues", query{Number: number})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !mine.read {
				t.Fatalf("the project's host client did not receive the read")
			}
			if other.read || other.searched {
				t.Errorf("the other host was consulted: read=%v searched=%v", other.read, other.searched)
			}
			ref := mine.readRef
			if ref.Owner != tc.owner || ref.Repo != tc.repo || ref.Number != number {
				t.Errorf("ref address = %q/%q #%d, want %q/%q #%d", ref.Owner, ref.Repo, ref.Number, tc.owner, tc.repo, number)
			}
			if ref.Host != tc.wantHost {
				t.Errorf("ref host = %q, want %q", ref.Host, tc.wantHost)
			}
			if got := ref.URL(); got != tc.wantURL {
				t.Errorf("canonical URL = %q, want %q", got, tc.wantURL)
			}
			// One observation for the issue, then one per comment.
			if len(out) != 2 {
				t.Fatalf("observations = %d, want 2 (issue + comment)", len(out))
			}
			if _, ok := out[0].Data.(map[string]any)["issue"]; !ok {
				t.Errorf("first observation is not the issue body: %+v", out[0].Data)
			}
		})
	}
}

func TestAdvocateSearchesIssuesThroughTheProjectHost(t *testing.T) {
	cases := []struct {
		name string
		host string
	}{
		{name: "gitlab", host: flow.GitLabHost},
		{name: "github", host: flow.GitHubHost},
		{name: "github default", host: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			factory, github, gitlab := bothHosts()
			mine, other := github, gitlab
			if tc.host == flow.GitLabHost {
				mine, other = gitlab, github
			}
			const upstream = "group/widget"
			_, err := run(factory, flow.ProjectData{Host: tc.host, Upstream: upstream}).
				read(context.Background(), "issues", query{State: "open", Text: "timeout"})
			if err != nil {
				t.Fatalf("search: %v", err)
			}
			if !mine.searched {
				t.Fatalf("the project's host client did not receive the search")
			}
			if other.searched || other.read {
				t.Errorf("the other host was consulted: searched=%v read=%v", other.searched, other.read)
			}
			if mine.read {
				t.Errorf("a state search must not read an issue by number")
			}
			if mine.searchRepo != upstream || mine.searchState != "open" || mine.searchText != "timeout" {
				t.Errorf("search args = %q/%q/%q, want %q/open/timeout", mine.searchRepo, mine.searchState, mine.searchText, upstream)
			}
		})
	}
}
