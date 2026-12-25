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
	"strconv"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/ghlog"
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
	result, err := g.Statuses(context.Background(), "acme/widgets", "abc123")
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
	result, err := g.Statuses(context.Background(), "acme/widgets", "abc123")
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
	result, err := g.Statuses(context.Background(), "acme/widgets", "abc123")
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
	result, err := g.Statuses(context.Background(), "acme/widgets", "abc123")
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
	result, err := g.Statuses(context.Background(), "acme/widgets", "abc123")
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
	_, err := g.Statuses(context.Background(), "acme/widgets", "missing")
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
	if _, err := g.Statuses(ctx, "acme/widgets", "abc123"); err != nil {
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
