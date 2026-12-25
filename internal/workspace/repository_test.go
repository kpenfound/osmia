package workspace

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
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
