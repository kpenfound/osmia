package pulls

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubObservesHeadChecksPaginatedReviewsAndPermissions(t *testing.T) {
	t.Parallel()
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("observation must be credentialed and read-only")
		}
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"login":"owner"}`)
		case "/repos/example/web/collaborators/writer/permission":
			fmt.Fprint(w, `{"permission":"maintain"}`)
		case "/repos/example/web/collaborators/reader/permission":
			fmt.Fprint(w, `{"permission":"read"}`)
		case "/repos/example/web/pulls/7":
			fmt.Fprint(w, `{"number":7,"state":"closed","merged_at":"2026-12-06T13:00:00Z","closed_at":"2026-12-06T13:00:00Z","created_at":"2026-12-05T13:00:00Z","mergeable":false,"additions":8,"deletions":2,"head":{"ref":"feature","sha":"abc","repo":{"full_name":"example/web"}}}`)
		case "/repos/example/web/commits/abc/status":
			fmt.Fprint(w, `{"total_count":1,"statuses":[{"id":5,"context":"tests","state":"failure","updated_at":"2026-12-06T12:00:00Z"}]}`)
		case "/repos/example/web/commits/abc/check-runs":
			fmt.Fprint(w, `{"total_count":1,"check_runs":[{"id":6,"head_sha":"abc","name":"build","status":"completed","conclusion":"failure","completed_at":"2026-12-06T12:00:00Z"}]}`)
		case "/repos/example/web/pulls/7/reviews":
			pages++
			if r.URL.Query().Get("page") == "1" {
				values := []any{}
				for n := range 100 {
					values = append(values, map[string]any{"id": n + 1, "user": map[string]string{"login": "writer"}, "commit_id": "abc", "state": "APPROVED", "body": "Looks ready", "submitted_at": "2026-12-06T12:00:00Z"})
				}
				json.NewEncoder(w).Encode(values)
			} else {
				fmt.Fprint(w, `[{"id":101,"user":{"login":"reader"},"body":"Please forward","commit_id":"abc","state":"COMMENTED","submitted_at":"2026-12-06T12:00:00Z"}]`)
			}
		case "/repos/example/web/pulls/7/comments":
			fmt.Fprint(w, `[{"id":102,"user":{"login":"writer"},"body":"Inline review","commit_id":"abc","updated_at":"2026-12-06T12:00:00Z"}]`)
		case "/repos/example/web/issues/7/comments":
			fmt.Fprint(w, `[{"id":103,"user":{"login":"owner"},"body":"Continue","updated_at":"2026-12-06T12:00:00Z"}]`)
		default:
			t.Errorf("unexpected path %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := GitHub{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	got, err := g.ObservePull(context.Background(), "example/web", 7)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Pull.Merged || got.Pull.HeadCommit != "abc" || got.MergedAt == nil || got.Conflicting == nil || !*got.Conflicting || got.Additions == nil || *got.Additions != 8 {
		t.Fatalf("lost identity or resolution: %+v", got)
	}
	if len(got.Checks) != 2 || got.Checks[0].Head != "abc" || got.Checks[1].State != "failure" || !strings.HasPrefix(got.Checks[1].ID, "check:6:") {
		t.Fatalf("missing CI identity: %+v", got.Checks)
	}
	if pages != 2 || len(got.Comments) != 103 || got.Comments[100].Author != "reader" || got.Comments[102].Kind != "comment" {
		t.Fatal("pagination lost comment evidence")
	}
	viewer, err := g.Login(context.Background())
	if err != nil || viewer != "owner" {
		t.Fatal(viewer, err)
	}
	for login, want := range map[string]bool{"writer": true, "reader": false} {
		got, err := g.CanWrite(context.Background(), "example/web", login)
		if err != nil || got != want {
			t.Fatal(login, got, err)
		}
	}
}

func TestGitHubPreservesUnavailableDiffStatistics(t *testing.T) {
	for _, scenario := range []struct {
		name, stats          string
		additions, deletions *int
	}{
		{name: "unavailable"},
		{name: "empty", stats: `,"additions":0,"deletions":0`, additions: new(0), deletions: new(0)},
		{name: "partial", stats: `,"additions":9`, additions: new(9)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/app/pulls/7":
					fmt.Fprint(w, `{"number":7,"state":"open","head":{"sha":"head","repo":{"full_name":"owner/app"}}`+scenario.stats+`}`)
				case "/repos/owner/app/commits/head/status":
					fmt.Fprint(w, `{"total_count":0,"statuses":[]}`)
				case "/repos/owner/app/commits/head/check-runs":
					fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
				case "/repos/owner/app/pulls/7/reviews", "/repos/owner/app/pulls/7/comments", "/repos/owner/app/issues/7/comments":
					fmt.Fprint(w, "[]")
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			got, err := (GitHub{BaseURL: server.URL, HTTP: server.Client()}).ObservePull(context.Background(), "owner/app", 7)
			if err != nil {
				t.Fatal(err)
			}
			for name, pair := range map[string][2]*int{"additions": {got.Additions, scenario.additions}, "deletions": {got.Deletions, scenario.deletions}} {
				if (pair[0] == nil) != (pair[1] == nil) || pair[0] != nil && *pair[0] != *pair[1] {
					t.Fatalf("%s lost unavailable versus observed statistics: %+v", name, got)
				}
			}
		})
	}
}
