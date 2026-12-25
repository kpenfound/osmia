package checks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
)

func TestTraceReadRequiresTheProjectAndDaggerAttribution(t *testing.T) {
	bin := t.TempDir()
	const secret = "service-only-trace-credential"
	if err := os.WriteFile(filepath.Join(bin, "dagger"), []byte(`#!/bin/sh
test "$*" = "trace 1234567890abcdef1234567890abcdef --test TestUpload --log" || exit 1
test -z "$GITHUB_TOKEN" || exit 1
printf "TestUpload: missing offset. %s" "$DAGGER_CLOUD_TOKEN"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "not-for-the-cli")
	t.Setenv("PATH", bin)
	for _, tc := range []struct {
		label, repo, token string
		author             int
		allowed            bool
	}{
		{"linked", "widgets", secret, 129233714, true},
		{"different project", "other", secret, 129233714, false},
		{"different author", "widgets", secret, 555, false},
		{"permission absent", "widgets", "", 129233714, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer github" || r.Method != "GET" {
					t.Errorf("unexpected status request")
				}
				switch r.URL.Path {
				case "/repos/acme/widgets/commits/abc/status":
					fmt.Fprintf(w, `{"total_count":1,"statuses":[{"id":17,"state":"failure","context":"build","description":"Run dagger trace 1234567890abcdef1234567890abcdef","target_url":"https://dagger.cloud/acme/checks/github.com/acme/%s@abc"}]}`, tc.repo)
				case "/repos/acme/widgets/commits/abc/statuses":
					fmt.Fprintf(w, `[{"id":19,"creator":{"id":129233714}},{"id":17,"creator":{"id":%d}}]`, tc.author)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			reader := PullStatuses{Reader: pulls.GitHub{BaseURL: server.URL, HTTP: server.Client(), Token: "github"}, TraceToken: tc.token}
			got, err := reader.Evidence(t.Context(), flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: "abc"}, "build", "TestUpload")
			if (err == nil) != tc.allowed || strings.Contains(got, secret) || strings.Contains(got, "missing offset") != tc.allowed {
				t.Fatalf("evidence %q, error %v", got, err)
			}
		})
	}
}
