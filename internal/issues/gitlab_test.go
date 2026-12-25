package issues

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

func TestParseGitLab(t *testing.T) {
	ref, err := ParseGitLab("https://gitlab.com/group/sub/proj/-/issues/42", "")
	want := Ref{Owner: "group", Repo: "sub/proj", Number: 42, Host: "https://gitlab.com"}
	if err != nil || ref != want || ref.URL() != "https://gitlab.com/group/sub/proj/-/issues/42" {
		t.Fatalf("nested: %+v %v %q", ref, err, ref.URL())
	}
	ref, err = ParseGitLab("https://git.example.com/base/acme/shop/-/issues/7", "https://git.example.com/base/")
	want = Ref{Owner: "acme", Repo: "shop", Number: 7, Host: "https://git.example.com/base"}
	if err != nil || ref != want || ref.URL() != "https://git.example.com/base/acme/shop/-/issues/7" {
		t.Fatalf("self-managed: %+v %v %q", ref, err, ref.URL())
	}
	for _, raw := range []string{
		"http://gitlab.com/a/b/-/issues/1", "https://github.com/a/b/-/issues/1",
		"https://gitlab.com/a/-/issues/1", "https://gitlab.com/a/b/issues/1",
		"https://gitlab.com/a/b/-/issues/0", "https://gitlab.com/a/b/-/issues/01",
		"https://gitlab.com/a/b/-/issues/x", "https://gitlab.com/a/b/-/issues/1/",
		"https://gitlab.com/a/b/-/issues/1?x=1", "https://gitlab.com/a/b/-/issues/1#c",
		"https://user@gitlab.com/a/b/-/issues/1", "https://gitlab.com/../b/-/issues/1",
		"https://git.example.com/other/a/b/-/issues/1", "design.md", "",
	} {
		if _, err := ParseGitLab(raw, "https://gitlab.com"); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
	// A different self-managed host than the one configured is rejected.
	if _, err := ParseGitLab("https://gitlab.com/a/b/-/issues/1", "https://git.example.com"); err == nil {
		t.Error("accepted a URL on a host other than the configured base")
	}
}

func TestParseGitLabReadsBothIssueLinkForms(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		base, project string
		want          Ref
	}{
		{"", "https://gitlab.com/acme/shop", Ref{Owner: "acme", Repo: "shop", Number: 42, Host: "https://gitlab.com"}},
		{"https://gitlab.com", "https://gitlab.com/group/sub/proj", Ref{Owner: "group", Repo: "sub/proj", Number: 42, Host: "https://gitlab.com"}},
		{"https://git.example.com", "https://git.example.com/group/sub/proj", Ref{Owner: "group", Repo: "sub/proj", Number: 42, Host: "https://git.example.com"}},
		{"https://git.example.com/base/", "https://git.example.com/base/acme/shop", Ref{Owner: "acme", Repo: "shop", Number: 42, Host: "https://git.example.com/base"}},
		{"https://git.example.com/base", "https://git.example.com/base/group/sub/proj", Ref{Owner: "group", Repo: "sub/proj", Number: 42, Host: "https://git.example.com/base"}},
	} {
		for _, form := range []string{"issues", "work_items"} {
			raw := test.project + "/-/" + form + "/42"
			ref, err := ParseGitLab(raw, test.base)
			if err != nil || ref != test.want || ref.URL() != test.project+"/-/issues/42" {
				t.Errorf("%s against %q gave %+v, %q, %v", raw, test.base, ref, ref.URL(), err)
			}
		}
	}
}

func TestParseGitLabRefusesOtherWorkItemLinks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ base, path string }{
		{"https://gitlab.com", "/groups/acme/-/work_items/1"},
		{"https://gitlab.com", "/groups/acme/sub/-/work_items/1"},
		{"https://git.example.com/base", "/groups/acme/-/work_items/1"},
		{"https://gitlab.com", "/a/-/work_items/1"},
		{"https://gitlab.com", "/a/b/work_items/1"},
		{"https://gitlab.com", "/a/b/-/work_items/1?x=1"},
		{"https://gitlab.com", "/a/b/-/work_items/1#note_2"},
		{"https://gitlab.com", "/../b/-/work_items/1"},
		{"https://gitlab.com", "/a/b/-/merge_requests/1"},
	} {
		_, err := ParseGitLab(test.base+test.path, test.base)
		want := "issue URL must be " + test.base + "/NAMESPACE/PROJECT/-/issues/NUMBER or " + test.base + "/NAMESPACE/PROJECT/-/work_items/NUMBER"
		if err == nil || err.Error() != want {
			t.Errorf("%s%s answered %v", test.base, test.path, err)
		}
	}
	for _, number := range []string{"0", "01", "x", "", "1/", "1/-/issues/2"} {
		if ref, err := ParseGitLab("https://gitlab.com/a/b/-/work_items/"+number, ""); err == nil {
			t.Errorf("work item number %q gave %+v", number, ref)
		}
	}
	if _, err := ParseGitLab("https://gitlab.com/a/b/-/work_items/1", "https://git.example.com"); err == nil {
		t.Error("accepted a work item on a host other than the configured base")
	}
}

func gitlabIssueJSON(iid int, state string) string {
	n := strconv.Itoa(iid)
	return `{"iid":` + n + `,"title":"Timeout","description":"Fails on reload","state":"` + state + `",
		"web_url":"https://gitlab.com/acme/shop/-/issues/` + n + `","author":{"username":"sam"},
		"labels":["bug","checkout"],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-05T00:00:00Z"}`
}

func TestGitLabSearchAndRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("PRIVATE-TOKEN") != "secret" {
			t.Errorf("expected authenticated GET for %s", r.URL)
		}
		if !strings.HasPrefix(r.URL.Path, "/api/v4/") {
			t.Errorf("request did not target /api/v4: %s", r.URL)
		}
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/acme%2Fshop/issues":
			q := r.URL.Query()
			if q.Get("state") != "opened" || q.Get("search") != "checkout & reload" {
				t.Errorf("unexpected search query %s", r.URL.RawQuery)
			}
			io.WriteString(w, "["+gitlabIssueJSON(7, "opened")+"]")
		case "/api/v4/projects/acme%2Fshop/issues/7":
			io.WriteString(w, gitlabIssueJSON(7, "opened"))
		case "/api/v4/projects/acme%2Fshop/issues/7/notes":
			io.WriteString(w, `[{"body":"Confirmed","system":false,"author":{"username":"alex"},
				"created_at":"2026-01-03T00:00:00Z","updated_at":"2026-01-04T00:00:00Z"},
				{"body":"closed","system":true,"author":{"username":"bot"},
				"created_at":"2026-01-06T00:00:00Z","updated_at":"2026-01-06T00:00:00Z"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	var logs bytes.Buffer
	ctx := ghlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil)))
	opened := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	want := Summary{Number: 7, Title: "Timeout", State: "open", Labels: []string{"bug", "checkout"}, Author: "sam",
		CreatedAt: opened, UpdatedAt: opened.AddDate(0, 0, 4), URL: "https://gitlab.com/acme/shop/-/issues/7"}
	matches, err := client.Search(ctx, "acme/shop", "checkout & reload", "open")
	if err != nil || !reflect.DeepEqual(matches, []Summary{want}) {
		t.Fatalf("search: %+v, %v", matches, err)
	}
	issue, err := client.Read(ctx, Ref{Owner: "acme", Repo: "shop", Number: 7, Host: server.URL})
	comment := Comment{Author: "alex", Body: "Confirmed", CreatedAt: opened.AddDate(0, 0, 2), UpdatedAt: opened.AddDate(0, 0, 3)}
	if err != nil || !reflect.DeepEqual(issue, Issue{Summary: want, Body: "Fails on reload", Comments: []Comment{comment}}) {
		t.Fatalf("issue: %+v, %v", issue, err)
	}
	if strings.Count(logs.String(), `"access":"read"`) != 3 || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "reload") {
		t.Errorf("expected three reads without credentials or content: %s", logs.String())
	}
}

func TestGitLabFetch(t *testing.T) {
	var auth, path string
	answer := gitlabIssueJSON(7, "opened")
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("PRIVATE-TOKEN"), r.URL.EscapedPath()
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer server.Close()
	ctx := context.Background()
	ref := Ref{Owner: "acme", Repo: "shop", Number: 7, Host: server.URL}
	g := GitLab{BaseURL: server.URL + "/", Token: "secret", HTTP: server.Client()}
	text, err := g.Fetch(ctx, ref)
	if err != nil || text != "# Timeout\n\nFails on reload\n" || auth != "secret" || path != "/api/v4/projects/acme%2Fshop/issues/7" {
		t.Fatalf("%q %v %q %q", text, err, auth, path)
	}
	if text, err := (GitLab{BaseURL: server.URL, HTTP: server.Client()}).Fetch(ctx, ref); err != nil || auth != "" {
		t.Fatalf("unauthenticated fetch: %q %v %q", text, err, auth)
	}
	status = http.StatusNotFound
	answer = `{"message":"404 Not found"}`
	if _, err := g.Fetch(ctx, ref); err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), ref.URL()) {
		t.Fatalf("expected a 404 naming the issue without the token: %v", err)
	}
}

func TestGitLabSearchStateAndErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != "closed" {
			t.Errorf("expected closed state: %s", r.URL)
		}
		io.WriteString(w, "["+gitlabIssueJSON(2, "closed")+"]")
	}))
	defer server.Close()
	client := GitLab{BaseURL: server.URL, HTTP: server.Client()}
	ctx := context.Background()
	matches, err := client.Search(ctx, "acme/shop", "", "closed")
	if err != nil || len(matches) != 1 || matches[0].Number != 2 || matches[0].State != "closed" {
		t.Fatalf("search: %+v, %v", matches, err)
	}
	if _, err := client.Search(ctx, "acme/shop", "", "all"); err == nil {
		t.Error("accepted a state other than open or closed")
	}
}

func TestGitLabImplementsDiscoveryAndClient(t *testing.T) {
	var _ Client = GitLab{}
	var _ Discovery = GitLab{}
}
