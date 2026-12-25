package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/gitlab"
)

// GitLab reads issues through the GitLab REST API (v4). Token, when set, is sent
// as the PRIVATE-TOKEN header. BaseURL is the GitLab web base (defaulting to
// https://gitlab.com); the v4 API lives under its /api/v4 path, so a
// self-managed instance works by pointing BaseURL at it. Repository arguments
// are namespace/project path strings, which GitLab identifies by their
// URL-encoded form, and a GitLab project path may nest groups.
type GitLab struct {
	BaseURL string // defaults to https://gitlab.com
	Token   string
	HTTP    *http.Client
}

type gitlabUser struct {
	Username string `json:"username"`
}

type gitlabIssue struct {
	IID         int        `json:"iid"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"` // opened or closed
	WebURL      string     `json:"web_url"`
	Author      gitlabUser `json:"author"`
	Labels      []string   `json:"labels"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (issue gitlabIssue) summary() Summary {
	state := "closed"
	if issue.State == "opened" {
		state = "open"
	}
	return Summary{Number: issue.IID, Title: issue.Title, State: state, Labels: issue.Labels,
		Author: issue.Author.Username, CreatedAt: issue.CreatedAt, UpdatedAt: issue.UpdatedAt, URL: issue.WebURL}
}

// gitlabNote is one entry in an issue's discussion. A system note records an
// automated event (a label change, a close) rather than a comment, so Read skips
// it to match the discussion the GitHub client returns.
type gitlabNote struct {
	Body      string     `json:"body"`
	System    bool       `json:"system"`
	Author    gitlabUser `json:"author"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

func gitlabProject(repository string) string { return url.PathEscape(repository) }

func gitlabIssuePath(repository string, number int) string {
	return "/projects/" + gitlabProject(repository) + "/issues/" + strconv.Itoa(number)
}

func (g GitLab) repository(ref Ref) string { return ref.Owner + "/" + ref.Repo }

// Hosted is an optional issue-client capability: it reports the GitLab web base
// URL the client addresses, so a Ref built for a read carries that host and
// renders its canonical URL against the GitLab instance rather than github.com.
// The GitHub client does not implement it, and an unset Ref.Host means github.com.
type Hosted interface {
	IssueHost() string
}

// IssueHost reports the GitLab web base this client addresses.
func (g GitLab) IssueHost() string { return g.BaseURL }

// Fetch returns the title and body of an issue as a Markdown brief, matching the
// GitHub client (which renders the title and body, not the discussion).
func (g GitLab) Fetch(ctx context.Context, ref Ref) (string, error) {
	repository := g.repository(ref)
	var issue gitlabIssue
	if err := g.get(ctx, "issues.fetch", repository, gitlabIssuePath(repository, ref.Number), "fetch "+ref.URL(), &issue); err != nil {
		return "", err
	}
	return Render(issue.Title, issue.Description), nil
}

// Search finds open or closed issues matching text in repository
// (namespace/project), up to the gitlabMaxPages page limit. Empty text selects
// by state alone.
func (g GitLab) Search(ctx context.Context, repository, text, state string) ([]Summary, error) {
	gitlabState := ""
	switch state {
	case "open":
		gitlabState = "opened"
	case "closed":
		gitlabState = "closed"
	default:
		return nil, fmt.Errorf("search issues of %s: state must be open or closed", repository)
	}
	text = strings.TrimSpace(text)
	var matches []Summary
	for page := 1; page <= gitlabMaxPages; page++ {
		params := url.Values{"state": {gitlabState}, "per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}
		if text != "" {
			params.Set("search", text)
		}
		path := "/projects/" + gitlabProject(repository) + "/issues?" + params.Encode()
		var issues []gitlabIssue
		if err := g.get(ctx, "issues.search", repository, path, "search issues of "+repository, &issues); err != nil {
			return nil, err
		}
		for _, issue := range issues {
			matches = append(matches, issue.summary())
		}
		if len(issues) < pageSize {
			break
		}
	}
	return matches, nil
}

// Read returns an issue and its comments (excluding GitLab's system notes).
func (g GitLab) Read(ctx context.Context, ref Ref) (Issue, error) {
	repository := g.repository(ref)
	var report gitlabIssue
	if err := g.get(ctx, "issues.read", repository, gitlabIssuePath(repository, ref.Number), "read "+ref.URL(), &report); err != nil {
		return Issue{}, err
	}
	issue := Issue{Summary: report.summary(), Body: report.Description}
	for page := 1; page <= gitlabMaxCommentPages; page++ {
		params := url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}, "sort": {"asc"}, "order_by": {"created_at"}}
		path := gitlabIssuePath(repository, ref.Number) + "/notes?" + params.Encode()
		var notes []gitlabNote
		if err := g.get(ctx, "issues.comments", repository, path, "read comments of "+ref.URL(), &notes); err != nil {
			return Issue{}, err
		}
		for _, note := range notes {
			if note.System {
				continue
			}
			issue.Comments = append(issue.Comments, Comment{Author: note.Author.Username, Body: note.Body,
				CreatedAt: note.CreatedAt, UpdatedAt: note.UpdatedAt})
		}
		if len(notes) < pageSize {
			return issue, nil
		}
	}
	return Issue{}, fmt.Errorf("read comments of %s: reached the limit of %d pages", ref.URL(), gitlabMaxCommentPages)
}

const (
	// gitlabMaxPages bounds how many pages of search results Search reads, so a
	// repository with very many issues cannot make it read without end.
	gitlabMaxPages = 10
	// gitlabMaxCommentPages bounds how many pages of notes Read reads.
	gitlabMaxCommentPages = 50
)

func (g GitLab) get(ctx context.Context, action, repository, path, target string, out any) (err error) {
	start := time.Now()
	var status int
	defer func() {
		endpoint, _, _ := strings.Cut(path, "?")
		ghlog.Log(ctx, start, ghlog.Entry{Action: action, Access: ghlog.Read, Repository: repository, Method: http.MethodGet, Path: endpoint, Status: status, NoResponse: status == 0, Err: err})
	}()
	base := g.BaseURL
	if base == "" {
		base = "https://gitlab.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/api/v4"+path, nil)
	if err != nil {
		return fmt.Errorf("%s: invalid request", target)
	}
	req.Header.Set("Accept", "application/json")
	if g.Token != "" {
		req.Header.Set("PRIVATE-TOKEN", g.Token)
	}
	resp, err := gitlab.Do(g.HTTP, req)
	if errors.Is(err, gitlab.ErrRedirect) {
		return fmt.Errorf("%s: %w", target, err)
	}
	if err != nil {
		return fmt.Errorf("%s: request failed", target)
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != http.StatusOK {
		return fmt.Errorf("%s: GitLab answered %d", target, status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil || len(data) > MaxResponse {
		return fmt.Errorf("%s: unreadable or oversized response", target)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s: invalid response", target)
	}
	return nil
}
