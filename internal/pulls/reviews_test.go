package pulls

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

func TestRecentReviewsGroupFeedbackByPullRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("expected authenticated GET for %s", request.URL)
		}
		switch request.URL.Path {
		case "/api/repos/acme/shop/pulls":
			query := request.URL.Query()
			if query.Get("state") != "all" || query.Get("sort") != "updated" || query.Get("direction") != "desc" {
				t.Errorf("expected most recently updated PRs: %s", request.URL)
			}
			io.WriteString(writer, `[{"number":3,"title":"Cache","state":"closed","html_url":"https://github.com/acme/shop/pull/3","updated_at":"2026-02-03T00:00:00Z"},
				{"number":5,"title":"Retries","state":"open"}]`)
		case "/api/repos/acme/shop/pulls/3/reviews":
			io.WriteString(writer, `[{"user":{"login":"lee"},"state":"CHANGES_REQUESTED","submitted_at":"2026-02-02T00:00:00Z","body":"Add a timeout"}]`)
		case "/api/repos/acme/shop/pulls/3/comments":
			io.WriteString(writer, `[{"user":{"login":"sam"},"path":"cache.go","line":21,"original_line":19,"body":"Bound the wait","created_at":"2026-02-01T00:00:00Z"}]`)
		case "/api/repos/acme/shop/pulls/5/reviews":
			io.WriteString(writer, `[]`)
		case "/api/repos/acme/shop/pulls/5/comments":
			io.WriteString(writer, `[{"user":{"login":"alex"},"path":"retry.go","line":null,"original_line":12,"body":"Cap retries"}]`)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := GitHub{BaseURL: server.URL + "/api/", Token: "secret", HTTP: server.Client()}
	var logs bytes.Buffer
	ctx := ghlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil)))
	got, err := client.RecentReviews(ctx, "acme/shop")
	if err != nil || len(got) != 2 {
		t.Fatalf("recent pulls: %+v, %v", got, err)
	}
	created := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	review := Review{Reviewer: "lee", State: "CHANGES_REQUESTED", Body: "Add a timeout", SubmittedAt: created.AddDate(0, 0, 1)}
	comment := ReviewComment{Author: "sam", File: "cache.go", Line: 21, Body: "Bound the wait", CreatedAt: created}
	first, second := got[0], got[1]
	if first.Number != 3 || first.Title != "Cache" || first.URL != "https://github.com/acme/shop/pull/3" || first.State != "closed" ||
		!first.UpdatedAt.Equal(created.AddDate(0, 0, 2)) || len(first.Reviews) != 1 || first.Reviews[0] != review || len(first.Comments) != 1 || first.Comments[0] != comment {
		t.Errorf("feedback for #3: %+v", first)
	}
	if second.Number != 5 || len(second.Reviews) != 0 || len(second.Comments) != 1 || second.Comments[0].Line != 12 {
		t.Errorf("feedback for #5: %+v", second)
	}
	if strings.Count(logs.String(), `"access":"read"`) != 5 || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "Bound the wait") {
		t.Errorf("expected five reads without credentials or content: %s", logs.String())
	}
}

func TestRecentReviewsReportFailureOnLaterPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/repos/acme/shop/pulls":
			io.WriteString(writer, `[{"number":7}]`)
		case "/repos/acme/shop/pulls/7/reviews":
			if request.URL.Query().Get("page") == "2" {
				http.Error(writer, "private response", http.StatusForbidden)
				return
			}
			io.WriteString(writer, "["+strings.Repeat(`{"state":"COMMENTED"},`, 99)+`{"state":"APPROVED"}]`)
		default:
			t.Errorf("unexpected request: %s", request.URL)
		}
	}))
	defer server.Close()
	client := GitHub{BaseURL: server.URL}
	_, err := client.RecentReviews(context.Background(), "acme/shop")
	if err == nil || !strings.Contains(err.Error(), "acme/shop") || !strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "private response") {
		t.Fatalf("review failure: %v", err)
	}
}
