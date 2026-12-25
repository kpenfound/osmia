package workspace

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBasicAuthUsernamePerHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		host Host
		want string
	}{
		{"github default", Host{BaseURL: "https://github.com", Token: "secret"}, "x-access-token:secret"},
		{"empty base url", Host{Token: "secret"}, "x-access-token:secret"},
		{"gitlab", Host{BaseURL: "https://gitlab.com", Token: "secret", User: GitLabUser}, "oauth2:secret"},
		{"self-managed gitlab", Host{BaseURL: "https://gitlab.example.com", Token: "secret", User: GitLabUser}, "oauth2:secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded := tc.host.basicAuth()
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				t.Fatalf("basicAuth %q: %v", encoded, err)
			}
			if string(decoded) != tc.want {
				t.Fatalf("basicAuth decoded to %q, want %q", decoded, tc.want)
			}
		})
	}
	if got := (Host{User: GitLabUser}).basicAuth(); got != "" {
		t.Fatalf("basicAuth without a token is %q, want empty", got)
	}
}

func TestNetworkEnvironmentAuthHeaderKeyedOnBaseURL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		host     Host
		wantKey  string
		wantUser string
	}{
		{"github default", Host{Token: "secret"}, "GIT_CONFIG_KEY_1=http.https://github.com/.extraHeader", "x-access-token"},
		{"gitlab", Host{BaseURL: "https://gitlab.example.com", Token: "secret", User: GitLabUser}, "GIT_CONFIG_KEY_1=http.https://gitlab.example.com/.extraHeader", "oauth2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.host.Project(t.TempDir(), "p_widgets", "acme/widgets", "owner/widgets")
			env, err := g.networkEnvironment(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(env, tc.wantKey) {
				t.Fatalf("env %v does not key the extraHeader on the base URL (want %q)", env, tc.wantKey)
			}
			decoded, _ := base64.StdEncoding.DecodeString(g.host.basicAuth())
			want := "GIT_CONFIG_VALUE_1=Authorization: Basic " + g.host.basicAuth()
			if !slices.Contains(env, want) {
				t.Fatalf("env %v is missing the Authorization header %q", env, want)
			}
			if user, _, _ := strings.Cut(string(decoded), ":"); user != tc.wantUser {
				t.Fatalf("auth username %q, want %q", user, tc.wantUser)
			}
		})
	}
}

func TestAnEmptyBaseURLKeepsEachHostOnItsOwnInstance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		host Host
		want string
	}{
		{"github", Host{Token: "secret"}, "https://github.com"},
		{"github by user", Host{Token: "secret", User: GitHubUser}, "https://github.com"},
		{"gitlab", Host{Token: "secret", User: GitLabUser}, "https://gitlab.com"},
		{"gitlab slash", Host{BaseURL: "/", Token: "secret", User: GitLabUser}, "https://gitlab.com"},
		{"gitlab default", Host{BaseURL: "https://gitlab.com", Token: "secret", User: GitLabUser}, "https://gitlab.com"},
		{"self-managed gitlab", Host{BaseURL: "https://git.example.com/gitlab/", Token: "secret", User: GitLabUser}, "https://git.example.com/gitlab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.host.Project(t.TempDir(), "p_widgets", "acme/widgets", "owner/widgets")
			if err := g.Setup(t.Context()); err != nil {
				t.Fatal(err)
			}
			for remote, repository := range map[string]string{"upstream": "acme/widgets", "fork": "owner/widgets"} {
				if got, want := git(t, "-C", g.Repository, "remote", "get-url", remote), tc.want+"/"+repository+".git"; got != want {
					t.Errorf("%s is %q, want %q", remote, got, want)
				}
			}
			env, err := g.networkEnvironment(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if key := "GIT_CONFIG_KEY_1=http." + tc.want + "/.extraHeader"; !slices.Contains(env, key) {
				t.Errorf("env %v does not hold the token to %s", env, tc.want)
			}
		})
	}
}

func TestOnlyGitLabGitCommandsRefuseRedirects(t *testing.T) {
	t.Parallel()
	settings := func(h Host) map[string]string {
		env, err := h.Project(t.TempDir(), "p_widgets", "acme/widgets", "").networkEnvironment(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for _, entry := range env {
			key, value, _ := strings.Cut(entry, "=")
			values[key] = value
		}
		out := map[string]string{}
		count, err := strconv.Atoi(values["GIT_CONFIG_COUNT"])
		if err != nil {
			t.Fatal(err)
		}
		for i := range count {
			out[values[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)]] = values[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)]
		}
		return out
	}
	header := func(h Host) string { return "Authorization: Basic " + h.basicAuth() }
	github, gitlab := Host{Token: "secret"}, Host{BaseURL: "https://gitlab.example.com", Token: "secret", User: GitLabUser}
	for _, tc := range []struct {
		name string
		host Host
		want map[string]string
	}{
		{"github", github, map[string]string{"credential.helper": "", "http.https://github.com/.extraHeader": header(github)}},
		{"github without a token", Host{}, map[string]string{"credential.helper": ""}},
		{"gitlab", gitlab, map[string]string{"credential.helper": "", "http.https://gitlab.example.com/.extraHeader": header(gitlab), "http.https://gitlab.example.com/.followRedirects": "false"}},
	} {
		if got := settings(tc.host); !maps.Equal(got, tc.want) {
			t.Errorf("%s: git settings %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestGitLabGitCommandsSendNothingToARedirectedAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	git(t, "-C", f.upstream, "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: filepath.Join(git(t, "--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(filepath.Dir(f.upstream)), "GIT_HTTP_EXPORT_ALL=1"}}
	var redirected atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		backend.ServeHTTP(w, r)
	}))
	defer elsewhere.Close()
	var moved atomic.Bool
	var refused atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != GitLabUser || password != "secret" {
			t.Errorf("%s arrived as %q", r.URL, user)
		}
		if moved.Load() {
			refused.Add(1)
			http.Redirect(w, r, elsewhere.URL+r.URL.String(), http.StatusFound)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer server.Close()

	g := Host{BaseURL: server.URL, Token: "secret", User: GitLabUser}.Project(t.TempDir(), "p_widgets", "acme/widgets", "")
	commit, err := g.Fetch(t.Context(), "upstream", "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Push(t.Context(), "upstream", commit, "direct", ""); err != nil {
		t.Fatal(err)
	}

	moved.Store(true)
	_, fetchErr := g.Fetch(t.Context(), "upstream", "main")
	_, _, readErr := g.RemoteBranch(t.Context(), "upstream", "main")
	pushErr := g.Push(t.Context(), "upstream", commit, "redirected", "")
	for name, err := range map[string]error{"fetch": fetchErr, "ls-remote": readErr, "push": pushErr} {
		if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), g.host.basicAuth()) {
			t.Errorf("a redirected %s answered %v", name, err)
		}
	}
	if refused.Load() != 3 || redirected.Load() != 0 {
		t.Errorf("GitLab answered %d redirects and the redirected address received %d requests", refused.Load(), redirected.Load())
	}
}
