package workspace

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Git HTTPS basic-auth usernames that pair with a host token. GitHub App
// installation tokens use x-access-token; GitLab personal access tokens use
// oauth2. These differ only in the username; the token is the password.
const (
	GitHubUser = "x-access-token"
	GitLabUser = "oauth2"
)

// Host supplies a repository host's credential and the remote URL prefix.
// An empty BaseURL uses GitHub over HTTPS. User is the HTTPS basic-auth
// username paired with Token; an empty User uses GitHubUser.
type Host struct {
	BaseURL string
	Token   string
	User    string
}

// Project returns the provider for one project's bare repository. The first
// Git command sets up the repository and its remotes.
func (h Host) Project(root, id, upstream, fork string) *Git {
	h.BaseURL = strings.TrimRight(h.BaseURL, "/")
	if h.BaseURL == "" {
		h.BaseURL = "https://github.com"
	}
	return &Git{
		Repository: filepath.Join(root, "repositories", id+".git"),
		Directory:  filepath.Join(root, "workspaces", id),
		host:       h,
		upstream:   upstream,
		fork:       fork,
	}
}

// Setup initializes the bare repository if needed and reconciles remote URLs
// without fetching or changing any refs or worktrees.
func (g *Git) Setup(ctx context.Context) error {
	if g.Unavailable {
		return errors.New("project storage is being upgraded")
	}
	head := filepath.Join(g.Repository, "HEAD")
	if _, err := os.Stat(head); err == nil {
		if changes, err := g.remoteChanges(ctx); err == nil && len(changes) == 0 {
			g.ready.Store(true)
			return nil
		}
	}
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Stat(head); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(g.Repository, 0700); err != nil {
			return err
		}
		if _, err := g.execute(ctx, g.Repository, nil, nil, "init", "--quiet", "--bare"); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	changes, err := g.remoteChanges(ctx)
	if err != nil {
		return err
	}
	for _, args := range changes {
		if _, err := g.execute(ctx, g.Repository, nil, nil, append([]string{"config", "--local"}, args...)...); err != nil {
			return err
		}
	}
	g.ready.Store(true)
	return nil
}

func (g *Git) remoteChanges(ctx context.Context) ([][]string, error) {
	out, err := g.execute(ctx, g.Repository, nil, nil, "config", "--local", "--null", "--get-regexp", `^(remote\.(upstream|fork)\.(url|pushurl)|url\..*\.(push)?insteadof)$`)
	if err != nil && !exitCode(err, 1) {
		return nil, err
	}
	values := map[string][]string{}
	for entry := range strings.SplitSeq(out, "\x00") {
		if key, value, ok := strings.Cut(entry, "\n"); ok {
			values[key] = append(values[key], value)
		}
	}
	var changes [][]string
	for key := range values {
		if strings.HasPrefix(key, "url.") {
			changes = append(changes, []string{"--unset-all", key})
		}
	}
	for name, repo := range map[string]string{"upstream": g.upstream, "fork": g.fork} {
		prefix := "remote." + name
		if repo == "" {
			if len(values[prefix+".url"])+len(values[prefix+".pushurl"]) > 0 {
				changes = append(changes, []string{"--remove-section", prefix})
			}
			continue
		}
		url := g.host.BaseURL + "/" + repo + ".git"
		if current := values[prefix+".url"]; len(current) != 1 || current[0] != url {
			changes = append(changes, []string{"--replace-all", prefix + ".url", url})
		}
		if len(values[prefix+".pushurl"]) > 0 {
			changes = append(changes, []string{"--unset-all", prefix + ".pushurl"})
		}
	}
	return changes, nil
}

func (h Host) basicAuth() string {
	if h.Token == "" {
		return ""
	}
	user := h.User
	if user == "" {
		user = GitHubUser
	}
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + h.Token))
}

func (g *Git) networkEnvironment(ctx context.Context) ([]string, error) {
	var env []string
	if strings.HasPrefix(g.host.BaseURL, "https://") {
		env = []string{"GIT_ALLOW_PROTOCOL=https"}
	} else {
		var err error
		env, err = g.sshEnvironment(ctx)
		if err != nil {
			return nil, err
		}
	}
	if g.upstream != "" {
		env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	}
	env = append(env, "GIT_ASKPASS=", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=")
	if g.host.Token == "" {
		return append(env, "GIT_CONFIG_COUNT=1"), nil
	}
	return append(env, "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_1=http."+g.host.BaseURL+"/.extraHeader",
		"GIT_CONFIG_VALUE_1=Authorization: Basic "+g.host.basicAuth()), nil
}

// Keep protects a recorded commit from garbage collection after a branch
// moves or is deleted.
func (g *Git) Keep(ctx context.Context, commit string) error {
	_, err := g.run(ctx, "update-ref", "--no-deref", "refs/osmia/keep/"+commit, commit)
	return err
}
