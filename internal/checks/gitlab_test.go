package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/pulls"
)

// gitlabStatus renders one entry of the commit statuses response.
func gitlabStatus(id int, name, status, target string, allowFailure bool, pipeline int) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"target_url":%q,"allow_failure":%t,"pipeline_id":%d}`, id, name, status, target, allowFailure, pipeline)
}

// gitlabStatusFake serves the commit statuses of acme/widgets@abc123 from the
// given entries, paging at perPage, and records every request path.
func gitlabStatusFake(t *testing.T, entries []string, perPage int, requests *[]string) GitLabStatuses {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "secret" || r.Method != http.MethodGet {
			t.Errorf("request %s with token %q", r.Method, r.Header.Get("PRIVATE-TOKEN"))
		}
		*requests = append(*requests, r.URL.RequestURI())
		if r.URL.EscapedPath() != "/api/v4/projects/acme%2Fwidgets/repository/commits/abc123/statuses" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"404 Commit Not Found"}`)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		var chunk []string
		for i := (page - 1) * perPage; i < page*perPage && i < len(entries); i++ {
			chunk = append(chunk, entries[i])
		}
		fmt.Fprintf(w, "[%s]", strings.Join(chunk, ","))
	}))
	t.Cleanup(server.Close)
	return GitLabStatuses{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
}

func TestGitLabStatusesReportNoneWhenNothingIsPosted(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, nil, 100, &requests)
	result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "none" || len(result.Failed) != 0 || result.URL != "" {
		t.Fatalf("result %+v", result)
	}
	if len(requests) != 1 || !strings.Contains(requests[0], "per_page=100") {
		t.Fatalf("requests %v", requests)
	}
}

func TestGitLabStatusesReportPendingWhileAPipelineRuns(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, []string{
		gitlabStatus(1, "build", "success", "", false, 42),
		gitlabStatus(2, "test", "running", "", false, 42),
		gitlabStatus(3, "deploy", "created", "", false, 42),
	}, 100, &requests)
	result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "pending" || len(result.Failed) != 0 {
		t.Fatalf("result %+v", result)
	}
}

func TestGitLabStatusesReportPassedWhenEverythingSettles(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, []string{
		gitlabStatus(1, "build", "success", "", false, 42),
		gitlabStatus(2, "lint", "skipped", "", false, 42),
		gitlabStatus(3, "optional", "failed", "", true, 42), // allowed failure does not fail the pipeline
	}, 100, &requests)
	result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "passed" || len(result.Failed) != 0 {
		t.Fatalf("result %+v", result)
	}
	if want := g.base() + "/acme/widgets/-/pipelines/42"; result.URL != want {
		t.Fatalf("url %q, want %q", result.URL, want)
	}
}

func TestGitLabStatusesReportFailedAndNameFailingContexts(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, []string{
		gitlabStatus(1, "build", "success", "", false, 42),
		gitlabStatus(2, "unit", "failed", "https://gitlab.example/job/2", false, 42),
		gitlabStatus(3, "integration", "canceled", "", false, 42),
		gitlabStatus(4, "optional", "failed", "", true, 42), // allowed failure is not reported
	}, 100, &requests)
	result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "failed" {
		t.Fatalf("result %+v", result)
	}
	if want := []string{"integration", "unit"}; !equalStrings(result.Failed, want) {
		t.Fatalf("failed %v, want %v", result.Failed, want)
	}
}

func TestGitLabStatusesFollowEveryPageAndKeepTheLatestPerContext(t *testing.T) {
	t.Parallel()
	var entries []string
	for i := 1; i <= 230; i++ {
		entries = append(entries, gitlabStatus(i, fmt.Sprintf("check/%03d", i), "success", "", false, 7))
	}
	// A stale earlier posting of check/230 that must lose to the id-230 success.
	entries = append(entries, gitlabStatus(5, "check/230", "failed", "", false, 7))
	var requests []string
	g := gitlabStatusFake(t, entries, gitlabStatusPageSize, &requests)
	result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "passed" {
		t.Fatalf("result %+v", result)
	}
	if len(requests) != 3 {
		t.Fatalf("requests %v", requests)
	}
}

func TestGitLabStatusesFailWithoutLeakingTheToken(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, nil, 100, &requests)
	_, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "missing"})
	if err == nil || !strings.Contains(err.Error(), "GitLab answered 404") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("an unknown commit: %v", err)
	}
}

func TestGitLabStatusesAreLoggedAsReads(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, []string{gitlabStatus(1, "build", "success", "", false, 1)}, 100, &requests)
	var buf bytes.Buffer
	ctx := ghlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&buf, nil)))
	if _, err := g.Statuses(ctx, flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"}); err != nil {
		t.Fatal(err)
	}
	var record struct {
		Action, Access, Method, Repository string
		Status                             int
	}
	line := strings.TrimSpace(buf.String())
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatalf("decode %q: %v", buf.String(), err)
	}
	if record.Action != "gitlab.statuses" || record.Access != ghlog.Read || record.Method != http.MethodGet || record.Status != http.StatusOK || record.Repository != "acme/widgets" {
		t.Fatalf("record %+v", record)
	}
}

func TestGitLabStatusesLinkAFailureToItsOwnPipeline(t *testing.T) {
	t.Parallel()
	var requests []string
	g := gitlabStatusFake(t, []string{
		gitlabStatus(1, "unit", "failed", "", false, 42),
		gitlabStatus(2, "deploy", "success", "", false, 43),
	}, 100, &requests)
	result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if want := g.base() + "/acme/widgets/-/pipelines/42"; result.State != "failed" || result.URL != want || len(requests) != 1 {
		t.Fatalf("result %+v from %v, want the link %s", result, requests, want)
	}
}

type gitlabAnswer struct {
	code    int
	entries []string
}

func TestGitLabStatusesOfAForkedProjectCombineBothProjects(t *testing.T) {
	t.Parallel()
	const fork, upstream = "me/team/widgets", "group/widgets"
	unknown, empty := gitlabAnswer{code: http.StatusNotFound}, gitlabAnswer{code: http.StatusOK}
	holding := func(entries ...string) gitlabAnswer { return gitlabAnswer{http.StatusOK, entries} }
	passed := func(pipeline int) string { return gitlabStatus(pipeline*10, "unit", "success", "", false, pipeline) }
	failed := func(name string, pipeline int) string {
		return gitlabStatus(pipeline*10+1, name, "failed", "", false, pipeline)
	}
	running := func(pipeline int) string { return gitlabStatus(pipeline*10+2, "slow", "running", "", false, pipeline) }
	for _, tc := range []struct {
		name           string
		fork, upstream gitlabAnswer
		state          string
		failed         []string
		link           string
		errors         []string
	}{
		{name: "pending in the fork, unknown upstream", fork: holding(passed(7), running(7)), upstream: unknown, state: "pending"},
		{name: "passed in the fork, unknown upstream", fork: holding(passed(7)), upstream: unknown, state: "passed", link: fork + "/-/pipelines/7"},
		{name: "failed in the fork, unknown upstream", fork: holding(failed("unit", 7)), upstream: unknown, state: "failed", failed: []string{"unit"}, link: fork + "/-/pipelines/7"},
		{name: "pending in the fork, nothing upstream", fork: holding(running(7)), upstream: empty, state: "pending"},
		{name: "passed in the fork, nothing upstream", fork: holding(passed(7)), upstream: empty, state: "passed", link: fork + "/-/pipelines/7"},
		{name: "failed in the fork, nothing upstream", fork: holding(failed("unit", 7)), upstream: empty, state: "failed", failed: []string{"unit"}, link: fork + "/-/pipelines/7"},
		{name: "passed upstream, nothing in the fork", fork: empty, upstream: holding(passed(8)), state: "passed", link: upstream + "/-/pipelines/8"},
		{name: "failed upstream, unknown in the fork", fork: unknown, upstream: holding(failed("unit", 8)), state: "failed", failed: []string{"unit"}, link: upstream + "/-/pipelines/8"},
		{name: "passed in both", fork: holding(passed(7)), upstream: holding(passed(8)), state: "passed", link: upstream + "/-/pipelines/8"},
		{name: "a later pass upstream does not hide the fork's failure", fork: holding(failed("unit", 7)), upstream: holding(passed(8)), state: "failed", failed: []string{"unit"}, link: fork + "/-/pipelines/7"},
		{name: "a later pass in the fork does not hide the upstream failure", fork: holding(passed(9)), upstream: holding(failed("unit", 8)), state: "failed", failed: []string{"unit"}, link: upstream + "/-/pipelines/8"},
		{name: "failed in both", fork: holding(failed("unit", 9), failed("lint", 9)), upstream: holding(failed("unit", 8)), state: "failed", failed: []string{"lint", "unit"}, link: fork + "/-/pipelines/9"},
		{name: "failed in the fork, pending upstream", fork: holding(failed("unit", 7)), upstream: holding(running(8)), state: "pending"},
		{name: "pending in the fork, passed upstream", fork: holding(running(7)), upstream: holding(passed(8)), state: "pending"},
		{name: "nothing in either", fork: empty, upstream: empty, state: "none"},
		{name: "unknown upstream, nothing in the fork", fork: empty, upstream: unknown, state: "none"},
		{name: "unknown in both", fork: unknown, upstream: unknown, errors: []string{fork, upstream, "GitLab answered 404"}},
		{name: "refused upstream", fork: holding(passed(7)), upstream: gitlabAnswer{code: http.StatusForbidden}, errors: []string{upstream, "GitLab answered 403"}},
		{name: "broken fork", fork: gitlabAnswer{code: http.StatusInternalServerError}, upstream: holding(passed(8)), errors: []string{fork, "GitLab answered 500"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer, ok := map[string]gitlabAnswer{
					"/api/v4/projects/me%2Fteam%2Fwidgets/repository/commits/abc123/statuses": tc.fork,
					"/api/v4/projects/group%2Fwidgets/repository/commits/abc123/statuses":     tc.upstream,
				}[r.URL.EscapedPath()]
				if !ok {
					t.Errorf("request for %s", r.URL)
					answer.code = http.StatusBadRequest
				}
				w.WriteHeader(answer.code)
				fmt.Fprintf(w, "[%s]", strings.Join(answer.entries, ","))
			}))
			t.Cleanup(server.Close)
			g := GitLabStatuses{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
			result, err := g.Statuses(context.Background(), flow.PushedCommit{Repository: fork, Upstream: upstream, Commit: "abc123"})
			if len(tc.errors) != 0 {
				if err == nil {
					t.Fatalf("result %+v, want an error", result)
				}
				for _, want := range tc.errors {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q lacks %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			url := ""
			if tc.link != "" {
				url = server.URL + "/" + tc.link
			}
			if result.State != tc.state || !slices.Equal(result.Failed, tc.failed) || result.URL != url {
				t.Fatalf("result %+v, want %s, failed %v, url %q", result, tc.state, tc.failed, url)
			}
		})
	}
}

type upstreamReader struct{ asked []string }

func (r *upstreamReader) CommitStatuses(_ context.Context, repository, commit string) (pulls.CommitStatuses, error) {
	r.asked = append(r.asked, repository+"@"+commit)
	return pulls.CommitStatuses{Statuses: []pulls.CommitStatus{{Context: loadContext, State: "success"}, {Context: runContext, State: "success"}}}, nil
}

func TestPullStatusesReadTheUpstreamRepositoryOfAFork(t *testing.T) {
	t.Parallel()
	reader := &upstreamReader{}
	result, err := PullStatuses{Reader: reader}.Statuses(context.Background(), flow.PushedCommit{Repository: "me/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err != nil || result.State != "passed" || !slices.Equal(reader.asked, []string{"acme/widgets@abc123"}) {
		t.Fatalf("result %+v, %v from %v", result, err, reader.asked)
	}
}

func TestGitLabStatusesDefaultTheBaseURL(t *testing.T) {
	t.Parallel()
	if got := (GitLabStatuses{}).base(); got != "https://gitlab.com" {
		t.Fatalf("base %q", got)
	}
	if got := (GitLabStatuses{BaseURL: "https://gitlab.example/"}).base(); got != "https://gitlab.example" {
		t.Fatalf("trimmed base %q", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
