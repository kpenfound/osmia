package flow

import (
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/workspace"
)

func TestOnlyAnUnconfiguredHostOtherThanGitHubIsUnavailable(t *testing.T) {
	gitlab := map[string]workspace.Host{GitLabHost: {BaseURL: "https://gitlab.example.com"}}
	for _, tc := range []struct {
		name    string
		hosts   map[string]workspace.Host
		project ProjectData
		missing string
	}{
		{"no selection and no entry", nil, ProjectData{}, ""},
		{"GitHub without an entry", nil, ProjectData{Host: GitHubHost}, ""},
		{"GitLab with an entry", gitlab, ProjectData{Host: GitLabHost}, ""},
		{"GitLab without an entry", nil, ProjectData{Host: GitLabHost}, GitLabHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Factory{GitHosts: tc.hosts}).RepositoryUnavailable(tc.project)
			var unavailable *HostUnavailable
			if errors.As(err, &unavailable) != (tc.missing != "") || tc.missing == "" && err != nil || tc.missing != "" && unavailable.Host != tc.missing {
				t.Fatalf("unavailable: %v", err)
			}
		})
	}
}
