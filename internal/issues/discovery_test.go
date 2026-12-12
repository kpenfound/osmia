package issues

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

func TestGitHubIssueSearchAndDiscussion(t *testing.T) {
	const report = `{"number":7,"title":"Timeout","state":"open","body":"Fails on reload",
		"user":{"login":"sam"},"labels":[{"name":"bug"},{"name":"checkout"}],
		"repository_url":"https://api.github.com/repos/Acme/Shop","html_url":"https://github.com/Acme/Shop/issues/7",
		"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-05T00:00:00Z"}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("expected authenticated GET for %s", request.URL)
		}
		switch request.URL.Path {
		case "/api/search/issues":
			query := request.URL.Query().Get("q")
			for _, term := range []string{"repo:acme/shop", "is:issue", "is:open", "checkout & reload"} {
				if !strings.Contains(query, term) {
					t.Errorf("search %q missing %q", query, term)
				}
			}
			fmt.Fprintf(writer, `{"total_count":4,"items":[%s,
				{"number":8,"title":"PR","state":"open","pull_request":{}},
				{"number":9,"title":"Other repo","state":"open","repository_url":"https://api.github.com/repos/acme/api"},
				{"number":10,"title":"Resolved","state":"closed"}]}`, report)
		case "/api/repos/acme/shop/issues/7":
			io.WriteString(writer, report)
		case "/api/repos/acme/shop/issues/7/comments":
			io.WriteString(writer, `[{"user":{"login":"alex"},"body":"Confirmed","created_at":"2026-01-03T00:00:00Z","updated_at":"2026-01-04T00:00:00Z"}]`)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := GitHub{BaseURL: server.URL + "/api/", Token: "secret", HTTP: server.Client()}
	var logs bytes.Buffer
	ctx := ghlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil)))
	opened := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	want := Summary{Number: 7, Title: "Timeout", State: "open", Labels: []string{"bug", "checkout"}, Author: "sam",
		CreatedAt: opened, UpdatedAt: opened.AddDate(0, 0, 4), URL: "https://github.com/Acme/Shop/issues/7"}
	matches, err := client.Search(ctx, "acme/shop", "checkout & reload", "open")
	if err != nil || !reflect.DeepEqual(matches, []Summary{want}) {
		t.Fatalf("search: %+v, %v", matches, err)
	}
	issue, err := client.Read(ctx, Ref{Owner: "acme", Repo: "shop", Number: 7})
	comment := Comment{Author: "alex", Body: "Confirmed", CreatedAt: opened.AddDate(0, 0, 2), UpdatedAt: opened.AddDate(0, 0, 3)}
	if err != nil || !reflect.DeepEqual(issue, Issue{Summary: want, Body: "Fails on reload", Comments: []Comment{comment}}) {
		t.Fatalf("issue: %+v, %v", issue, err)
	}
	if strings.Count(logs.String(), `"access":"read"`) != 3 || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "reload") {
		t.Errorf("expected three reads without credentials or content: %s", logs.String())
	}
}

func TestGitHubClosedIssueSearchAndReadErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search/issues":
			if !strings.Contains(request.URL.Query().Get("q"), "is:closed") {
				t.Errorf("expected closed issues: %s", request.URL)
			}
			io.WriteString(writer, `{"items":[{"number":2,"title":"Resolved","state":"closed"}]}`)
		case "/repos/acme/shop/issues/2":
			io.WriteString(writer, `{"number":2,"title":"Resolved","state":"closed"}`)
		case "/repos/acme/shop/issues/2/comments":
			http.Error(writer, "private response", http.StatusForbidden)
		case "/repos/acme/shop/issues/3":
			io.WriteString(writer, `{"title":"PR","pull_request":{}}`)
		default:
			t.Errorf("unexpected request: %s", request.URL)
		}
	}))
	defer server.Close()
	client := GitHub{BaseURL: server.URL}
	ctx := context.Background()
	matches, err := client.Search(ctx, "acme/shop", "", "closed")
	if err != nil || len(matches) != 1 || matches[0].Number != 2 {
		t.Fatalf("search: %+v, %v", matches, err)
	}
	if _, err := client.Search(ctx, "acme/shop", "", "all"); err == nil {
		t.Error("accepted a state other than open or closed")
	}
	for number, reason := range map[int]string{2: "403", 3: "pull request"} {
		_, err := client.Read(ctx, Ref{Owner: "acme", Repo: "shop", Number: number})
		if err == nil || !strings.Contains(err.Error(), "acme/shop") || !strings.Contains(err.Error(), reason) || strings.Contains(err.Error(), "private response") {
			t.Errorf("read #%d: %v", number, err)
		}
	}
}
