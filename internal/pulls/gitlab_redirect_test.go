package pulls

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
	const project = "/api/v4/projects/acme%2Fwidgets"
	const open = `{"iid":7,"state":"opened","draft":true,"title":"Draft: T"}`
	for _, tc := range []struct {
		name, redirected string
		call             func(context.Context, GitLab) error
	}{
		{"find", "GET " + project, func(ctx context.Context, g GitLab) error {
			_, err := g.Find(ctx, "acme/widgets", "acme/widgets", "osmia/w")
			return err
		}},
		{"create", "POST " + project + "/merge_requests", func(ctx context.Context, g GitLab) error {
			_, err := g.Create(ctx, "acme/widgets", New{HeadRepository: "acme/widgets", Head: "osmia/w", Base: "main", Title: "T"})
			return err
		}},
		{"ready", "PUT " + project + "/merge_requests/7", func(ctx context.Context, g GitLab) error {
			_, err := g.Ready(ctx, "acme/widgets", 7)
			return err
		}},
		{"comment", "POST " + project + "/merge_requests/7/notes", func(ctx context.Context, g GitLab) error {
			_, err := g.CloseWithComment(ctx, "acme/widgets", 7, "landed")
			return err
		}},
		{"reviews", "GET " + project + "/merge_requests/7/discussions", func(ctx context.Context, g GitLab) error {
			_, err := g.RecentReviews(ctx, "acme/widgets")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				t.Errorf("the redirected address received %s %s with token %q", r.Method, r.URL, r.Header.Get("PRIVATE-TOKEN"))
			}))
			defer elsewhere.Close()
			redirected := false
			server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
				path := r.URL.EscapedPath()
				switch {
				case r.Method+" "+path == tc.redirected:
					redirected = true
					http.Redirect(w, r, elsewhere.URL+path+"?private_token=secret", http.StatusTemporaryRedirect)
				case strings.HasSuffix(path, "/7"):
					io.WriteString(w, open)
				case strings.HasSuffix(path, "/merge_requests"):
					io.WriteString(w, "["+open+"]")
				case strings.HasSuffix(path, "/approvals"):
					io.WriteString(w, `{}`)
				default:
					io.WriteString(w, `[]`)
				}
			})
			defer server.Close()
			err := tc.call(t.Context(), GitLab{BaseURL: server.URL, Token: "secret"})
			if !redirected {
				t.Fatalf("no redirect was answered: %v", err)
			}
			if err == nil || !strings.Contains(err.Error(), "GitLab redirected outside its configured address") || strings.Contains(err.Error(), "secret") {
				t.Fatalf("a redirect to another address: %v", err)
			}
		})
	}
}

func TestGitLabFollowsARedirectWithinItsAddress(t *testing.T) {
	t.Parallel()
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		switch {
		case strings.Contains(path, "/acme%2Fold"):
			http.Redirect(w, r, strings.Replace(path, "/acme%2Fold", "/3", 1)+"?"+r.URL.RawQuery, http.StatusFound)
		case path == "/api/v4/projects/3":
			io.WriteString(w, `{"id":3}`)
		case path == "/api/v4/projects/3/merge_requests":
			io.WriteString(w, `[{"iid":7,"state":"opened","source_project_id":3,"source_branch":"osmia/w"}]`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	found, err := GitLab{BaseURL: server.URL, Token: "secret"}.Find(t.Context(), "acme/old", "acme/old", "osmia/w")
	if err != nil || len(found) != 1 || found[0].Number != 7 {
		t.Fatalf("a moved project gave %+v, %v", found, err)
	}
}
