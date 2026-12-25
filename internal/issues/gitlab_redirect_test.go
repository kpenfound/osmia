package issues

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitLabRefusesARedirectToAnotherAddress(t *testing.T) {
	t.Parallel()
	ref := Ref{Owner: "acme", Repo: "shop", Number: 7}
	for name, call := range map[string]func(context.Context, GitLab) error{
		"fetch": func(ctx context.Context, g GitLab) error {
			_, err := g.Fetch(ctx, ref)
			return err
		},
		"search": func(ctx context.Context, g GitLab) error {
			_, err := g.Search(ctx, "acme/shop", "crash", "open")
			return err
		},
		"read": func(ctx context.Context, g GitLab) error {
			_, err := g.Read(ctx, ref)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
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
			err := call(t.Context(), GitLab{BaseURL: server.URL, Token: "secret"})
			if err == nil || requests != 1 || !strings.Contains(err.Error(), "GitLab redirected outside its configured address") || strings.Contains(err.Error(), "secret") {
				t.Fatalf("a redirect to another address after %d requests: %v", requests, err)
			}
		})
	}
}

func TestGitLabFollowsARedirectWithinItsAddress(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "secret" {
			t.Errorf("%s arrived without the token", r.URL)
		}
		if r.URL.EscapedPath() == "/api/v4/projects/3/issues/7" {
			io.WriteString(w, gitlabIssueJSON(7, "opened"))
			return
		}
		http.Redirect(w, r, "/api/v4/projects/3/issues/7", http.StatusFound)
	}))
	defer server.Close()
	text, err := GitLab{BaseURL: server.URL, Token: "secret"}.Fetch(t.Context(), Ref{Owner: "acme", Repo: "old", Number: 7})
	if err != nil || text == "" {
		t.Fatalf("a moved project gave %q, %v", text, err)
	}
}
