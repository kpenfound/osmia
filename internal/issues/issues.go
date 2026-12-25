// Package issues finds and reads GitHub issues for the service. Credentials stay in
// the service process: callers hold them in a Client and no session receives
// them.
package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

// Ref names one issue. Host, when set, is the GitLab web base URL (such as
// https://gitlab.com or a self-managed instance) the issue lives on; an empty
// Host means GitHub (github.com). Host governs both the canonical URL shape and
// the repository path: a GitLab project path may nest groups, so Owner holds
// the first path segment and Repo the rest, and Owner+"/"+Repo is the full
// namespaced project path.
type Ref struct {
	Owner, Repo string
	Number      int
	Host        string
}

// URL returns the canonical web address of the issue, on github.com for a
// GitHub reference or against the GitLab base URL for a GitLab one.
func (r Ref) URL() string {
	if r.Host == "" {
		return fmt.Sprintf("https://github.com/%s/%s/issues/%d", r.Owner, r.Repo, r.Number)
	}
	return fmt.Sprintf("%s/%s/%s/-/issues/%d", strings.TrimSuffix(r.Host, "/"), r.Owner, r.Repo, r.Number)
}

var name = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// Parse accepts https://github.com/OWNER/REPO/issues/NUMBER.
func Parse(raw string) (Ref, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Ref{}, errors.New("issue URL must be https://github.com/OWNER/REPO/issues/NUMBER")
	}
	parts := strings.Split(u.Path, "/")
	if len(parts) != 5 || parts[0] != "" || parts[3] != "issues" || !name.MatchString(parts[1]) || !name.MatchString(parts[2]) || parts[1] == "." || parts[1] == ".." || parts[2] == "." || parts[2] == ".." {
		return Ref{}, errors.New("issue URL must be https://github.com/OWNER/REPO/issues/NUMBER")
	}
	n, err := strconv.Atoi(parts[4])
	if err != nil || n < 1 || strconv.Itoa(n) != parts[4] {
		return Ref{}, errors.New("issue URL must end with a positive issue number")
	}
	return Ref{Owner: parts[1], Repo: parts[2], Number: n}, nil
}

// ParseGitLab accepts a GitLab issue URL against baseURL (the GitLab web base,
// defaulting to https://gitlab.com), of the form
// <baseURL>/NAMESPACE/PROJECT/-/issues/NUMBER or
// <baseURL>/NAMESPACE/PROJECT/-/work_items/NUMBER, where NAMESPACE/PROJECT may
// nest groups. GitLab serves an issue under both forms with the same number, so
// both give the same reference. A group's work item, under
// <baseURL>/groups/GROUP, belongs to no project and is refused. The returned
// reference carries baseURL as its Host, so its canonical URL points back to
// the same GitLab instance.
func ParseGitLab(raw, baseURL string) (Ref, error) {
	if baseURL == "" {
		baseURL = "https://gitlab.com"
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return Ref{}, errors.New("GitLab base URL must be an https URL")
	}
	invalid := fmt.Errorf("issue URL must be %[1]s/NAMESPACE/PROJECT/-/issues/NUMBER or %[1]s/NAMESPACE/PROJECT/-/work_items/NUMBER", baseURL)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != base.Host || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Ref{}, invalid
	}
	path := u.Path
	if prefix := strings.TrimSuffix(base.Path, "/"); prefix != "" {
		if !strings.HasPrefix(path, prefix+"/") {
			return Ref{}, invalid
		}
		path = strings.TrimPrefix(path, prefix)
	}
	project, item, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/-/")
	form, number, found := strings.Cut(item, "/")
	groupItem := form == "work_items" && strings.HasPrefix(project, "groups/")
	if !found || form != "issues" && form != "work_items" || groupItem {
		return Ref{}, invalid
	}
	segments := strings.Split(project, "/")
	if len(segments) < 2 {
		return Ref{}, invalid
	}
	for _, segment := range segments {
		if !name.MatchString(segment) || segment == "." || segment == ".." {
			return Ref{}, invalid
		}
	}
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || strconv.Itoa(n) != number {
		return Ref{}, errors.New("issue URL must end with a positive issue number")
	}
	owner, repo, _ := strings.Cut(project, "/")
	return Ref{Owner: owner, Repo: repo, Number: n, Host: baseURL}, nil
}

// Client returns an issue's text as Markdown: its title as a heading, then its
// body.
type Client interface {
	Fetch(ctx context.Context, ref Ref) (string, error)
}

// Render is the Markdown text of an issue with the given title and body.
func Render(title, body string) string {
	text := "# " + title + "\n"
	if body != "" {
		text += "\n" + body
		if !strings.HasSuffix(body, "\n") {
			text += "\n"
		}
	}
	return text
}

// MaxResponse bounds each API response GitHub reads.
const MaxResponse = 4 << 20

// GitHub reads issues through the GitHub REST API. Token, when set, is sent
// as a bearer token.
type GitHub struct {
	BaseURL string // defaults to https://api.github.com
	Token   string
	HTTP    *http.Client
}

func (ref Ref) path() string {
	return fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
}

// Fetch returns the title and body of an issue as a Markdown brief.
func (g GitHub) Fetch(ctx context.Context, ref Ref) (string, error) {
	var issue issueText
	if err := g.get(ctx, "issues.fetch", ref.Owner+"/"+ref.Repo, ref.path(), ref.URL(), &issue); err != nil {
		return "", err
	}
	return Render(*issue.Title, issue.Body), nil
}

type issueText struct {
	Title       *string         `json:"title"`
	Body        string          `json:"body"`
	PullRequest json.RawMessage `json:"pull_request"`
}

func (issue issueText) validate() error {
	if issue.Title == nil {
		return errors.New("invalid response")
	}
	if issue.PullRequest != nil {
		return errors.New("the number is a pull request, not an issue")
	}
	return nil
}

func (github GitHub) get(ctx context.Context, action, repository, path, target string, out any) (err error) {
	start := time.Now()
	var status int
	defer func() {
		endpoint, _, _ := strings.Cut(path, "?")
		ghlog.Log(ctx, start, ghlog.Entry{Action: action, Access: ghlog.Read, Repository: repository, Method: http.MethodGet, Path: endpoint, Status: status, NoResponse: status == 0, Err: err})
	}()
	base := github.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+path, nil)
	if err != nil {
		return fmt.Errorf("fetch %s: invalid request", target)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if github.Token != "" {
		req.Header.Set("Authorization", "Bearer "+github.Token)
	}
	client := github.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: request failed", target)
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != http.StatusOK {
		return fmt.Errorf("fetch %s: GitHub answered %d", target, status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil || len(data) > MaxResponse {
		return fmt.Errorf("fetch %s: unreadable or oversized response", target)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("fetch %s: invalid response", target)
	}
	if issue, ok := out.(interface{ validate() error }); ok {
		if err := issue.validate(); err != nil {
			return fmt.Errorf("fetch %s: %w", target, err)
		}
	}
	return nil
}
