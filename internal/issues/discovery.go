package issues

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Discovery reads a repository's issues for the advocate/initiative feature on
// whichever host the project lives on: Search finds its open or closed issues as
// summaries, and Read returns one issue by number with its body and comments.
// Both the GitHub and GitLab issue clients satisfy it, so the advocate's issues
// boundary can resolve per project.
type Discovery interface {
	Search(ctx context.Context, repository, text, state string) ([]Summary, error)
	Read(ctx context.Context, ref Ref) (Issue, error)
}

var (
	_ Discovery = GitHub{}
	_ Discovery = GitLab{}
)

// Summary identifies an issue and distinguishes when it opened from its latest update.
type Summary struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Labels    []string  `json:"labels"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	URL       string    `json:"url"`
}

// Issue includes the discussion as well as the original report.
type Issue struct {
	Summary
	Body     string    `json:"body"`
	Comments []Comment `json:"comments"`
}

// Comment is one entry in an issue's discussion.
type Comment struct {
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type githubUser struct {
	Login string `json:"login"`
}

type githubIssue struct {
	issueText
	Number        int        `json:"number"`
	State         string     `json:"state"`
	User          githubUser `json:"user"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	HTMLURL       string     `json:"html_url"`
	RepositoryURL string     `json:"repository_url"`
	Labels        []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (issue githubIssue) summary() Summary {
	labels := make([]string, len(issue.Labels))
	for index, label := range issue.Labels {
		labels[index] = label.Name
	}
	return Summary{Number: issue.Number, Title: *issue.Title, State: issue.State, Labels: labels,
		Author: issue.User.Login, CreatedAt: issue.CreatedAt, UpdatedAt: issue.UpdatedAt, URL: issue.HTMLURL}
}

const pageSize = 100

// Search finds open or closed issues matching text in repository (owner/name),
// up to GitHub's search limit of 1,000 matches. Empty text selects by state alone.
func (github GitHub) Search(ctx context.Context, repository, text, state string) ([]Summary, error) {
	if state != "open" && state != "closed" {
		return nil, fmt.Errorf("search issues of %s: state must be open or closed", repository)
	}
	query := "repo:" + repository + " is:issue is:" + state
	if text = strings.TrimSpace(text); text != "" {
		query += " " + strconv.Quote(text)
	}
	var matches []Summary
	for page := 1; page <= 1000/pageSize; page++ {
		params := url.Values{"q": {query}, "per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}
		var result struct {
			Total int           `json:"total_count"`
			Items []githubIssue `json:"items"`
		}
		if err := github.get(ctx, "issues.search", repository, "/search/issues?"+params.Encode(), repository, &result); err != nil {
			return nil, err
		}
		for _, issue := range result.Items {
			if issue.PullRequest != nil || issue.State != state {
				continue
			}
			if issue.RepositoryURL != "" && !strings.HasSuffix(strings.ToLower(issue.RepositoryURL), "/repos/"+strings.ToLower(repository)) {
				continue
			}
			if issue.Title == nil {
				return nil, fmt.Errorf("search issues of %s: invalid response", repository)
			}
			matches = append(matches, issue.summary())
		}
		if len(result.Items) < pageSize || page*pageSize >= result.Total {
			break
		}
	}
	return matches, nil
}

// Read returns an issue and its comments. A pull request number is not an issue.
func (github GitHub) Read(ctx context.Context, ref Ref) (Issue, error) {
	const maxPages = 50
	repository := ref.Owner + "/" + ref.Repo
	var report githubIssue
	if err := github.get(ctx, "issues.read", repository, ref.path(), ref.URL(), &report); err != nil {
		return Issue{}, err
	}
	issue := Issue{Summary: report.summary(), Body: report.Body}
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("%s/comments?per_page=%d&page=%d", ref.path(), pageSize, page)
		var comments []struct {
			User      githubUser `json:"user"`
			Body      string     `json:"body"`
			CreatedAt time.Time  `json:"created_at"`
			UpdatedAt time.Time  `json:"updated_at"`
		}
		if err := github.get(ctx, "issues.comments", repository, path, ref.URL(), &comments); err != nil {
			return Issue{}, err
		}
		for _, comment := range comments {
			issue.Comments = append(issue.Comments, Comment{Author: comment.User.Login, Body: comment.Body,
				CreatedAt: comment.CreatedAt, UpdatedAt: comment.UpdatedAt})
		}
		if len(comments) < pageSize {
			return issue, nil
		}
	}
	return Issue{}, fmt.Errorf("read comments of %s: reached the limit of %d pages", ref.URL(), maxPages)
}
