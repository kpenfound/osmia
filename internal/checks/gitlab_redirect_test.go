package checks

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
)

func TestGitLabStatusesRefuseARedirectToAnotherAddress(t *testing.T) {
	t.Parallel()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirected address received %s %s with token %q", r.Method, r.URL, r.Header.Get("PRIVATE-TOKEN"))
	}))
	defer elsewhere.Close()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Redirect(w, r, elsewhere.URL+r.URL.EscapedPath()+"?private_token=secret", http.StatusFound)
	}))
	defer server.Close()
	got, err := GitLabStatuses{BaseURL: server.URL, Token: "secret"}.Statuses(t.Context(), flow.PushedCommit{Repository: "me/widgets", Upstream: "acme/widgets", Commit: "abc123"})
	if err == nil || requests != 1 || !strings.Contains(err.Error(), "GitLab redirected outside its configured address") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("a redirect to another address after %d requests: %+v, %v", requests, got, err)
	}
}

func TestGitLabStatusesFollowARedirectWithinTheAddress(t *testing.T) {
	t.Parallel()
	const moved = "/api/v4/projects/3/repository/commits/abc123/statuses"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "secret" {
			t.Errorf("%s arrived without the token", r.URL)
		}
		if r.URL.Path == moved {
			io.WriteString(w, "["+gitlabStatus(1, "unit", "success", "", false, 9)+"]")
			return
		}
		http.Redirect(w, r, moved, http.StatusFound)
	}))
	defer server.Close()
	got, err := GitLabStatuses{BaseURL: server.URL, Token: "secret"}.Statuses(t.Context(), flow.PushedCommit{Repository: "acme/old", Upstream: "acme/old", Commit: "abc123"})
	if err != nil || got.State != "passed" {
		t.Fatalf("a moved project gave %+v, %v", got, err)
	}
}
