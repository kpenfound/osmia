package pulls

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

// Check is a commit-bound CI result with a stable provider identity.
type Check struct {
	ID    string    `json:"id"`
	Head  string    `json:"head"`
	Name  string    `json:"name"`
	State string    `json:"state"`
	URL   string    `json:"url,omitempty"`
	At    time.Time `json:"at"`
}

// Comment is supplied review or comment text, never a completion verdict.
type Comment struct {
	ID     string    `json:"id"`
	Author string    `json:"author"`
	Kind   string    `json:"kind"`
	Head   string    `json:"head,omitempty"`
	Text   string    `json:"text"`
	State  string    `json:"state,omitempty"`
	URL    string    `json:"url,omitempty"`
	At     time.Time `json:"at"`
}

// PullObservation holds remote PR facts and evidence for its current head.
// Nil additions or deletions mean those statistics were not supplied.
type PullObservation struct {
	Pull        PullRequest `json:"pull"`
	Conflicting *bool       `json:"conflicting,omitempty"`
	Checks      []Check     `json:"checks"`
	Comments    []Comment   `json:"comments"`
	CreatedAt   *time.Time  `json:"created_at,omitempty"`
	MergedAt    *time.Time  `json:"merged_at,omitempty"`
	ClosedAt    *time.Time  `json:"closed_at,omitempty"`
	Additions   *int        `json:"additions,omitempty"`
	Deletions   *int        `json:"deletions,omitempty"`
}

// Observer reads kitchen PR evidence without publication or resolution authority.
type Observer interface {
	Find(context.Context, string, string, string) ([]PullRequest, error)
	ObservePull(context.Context, string, int) (PullObservation, error)
	CanWrite(context.Context, string, string) (bool, error)
	Login(context.Context) (string, error)
}

// CanWrite checks current repository permission rather than trusting comment author association.
func (g GitHub) CanWrite(ctx context.Context, repository, login string) (bool, error) {
	var v struct {
		Permission string `json:"permission"`
	}
	err := g.do(ctx, "collaborators.permission", ghlog.Read, repository, http.MethodGet, "/repos/"+repository+"/collaborators/"+url.PathEscape(login)+"/permission", nil, http.StatusOK, &v)
	return v.Permission == "admin" || v.Permission == "maintain" || v.Permission == "write", err
}

func readPages[T any](ctx context.Context, g GitHub, repository, path string) ([]T, error) {
	out := []T{}
	for page := 1; page <= maxStatusPages; page++ {
		var batch []T
		if err := g.doStatusRead(ctx, "pulls.news", repository, path+"?per_page=100&page="+strconv.Itoa(page), &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			return out, nil
		}
	}
	return nil, fmt.Errorf("PR news exceeds %d pages", maxStatusPages)
}

type githubReviewComment struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	Commit      string    `json:"commit_id"`
	URL         string    `json:"html_url"`
	UpdatedAt   time.Time `json:"updated_at"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// ObservePull reads identity, resolution, conflicts, checks and paginated review/comment evidence.
func (g GitHub) ObservePull(ctx context.Context, repository string, number int) (PullObservation, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repository, number)
	var raw struct {
		githubPull
		Mergeable    *bool      `json:"mergeable"`
		CreatedAt    *time.Time `json:"created_at"`
		MergedAtTime *time.Time `json:"merged_at"`
		ClosedAt     *time.Time `json:"closed_at"`
		Additions    *int       `json:"additions"`
		Deletions    *int       `json:"deletions"`
	}
	if err := g.doStatusRead(ctx, "pulls.observe", repository, path, &raw); err != nil {
		return PullObservation{}, err
	}
	out := PullObservation{Pull: raw.pull(), Checks: []Check{}, Comments: []Comment{}, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAtTime, ClosedAt: raw.ClosedAt, Additions: raw.Additions, Deletions: raw.Deletions}
	out.Pull.Merged = raw.MergedAtTime != nil
	if raw.Mergeable != nil {
		conflict := !*raw.Mergeable
		out.Conflicting = &conflict
	}
	statuses, err := g.CommitStatuses(ctx, repository, out.Pull.HeadCommit)
	if err != nil {
		return out, err
	}
	for _, s := range statuses.Statuses {
		out.Checks = append(out.Checks, Check{ID: fmt.Sprintf("status:%d:%s:%s", s.ID, s.State, s.UpdatedAt.Format(time.RFC3339Nano)), Head: out.Pull.HeadCommit, Name: s.Context, State: s.State, URL: s.TargetURL, At: s.UpdatedAt})
	}
	for page := 1; page <= maxStatusPages; page++ {
		var checks struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID          int64     `json:"id"`
				Head        string    `json:"head_sha"`
				Name        string    `json:"name"`
				Status      string    `json:"status"`
				Conclusion  string    `json:"conclusion"`
				URL         string    `json:"html_url"`
				CompletedAt time.Time `json:"completed_at"`
			} `json:"check_runs"`
		}
		if err := g.doStatusRead(ctx, "checks.list", repository, "/repos/"+repository+"/commits/"+url.PathEscape(out.Pull.HeadCommit)+"/check-runs?per_page=100&page="+strconv.Itoa(page), &checks); err != nil {
			return out, err
		}
		for _, c := range checks.Runs {
			state := c.Conclusion
			if state == "" {
				state = c.Status
			}
			out.Checks = append(out.Checks, Check{ID: fmt.Sprintf("check:%d:%s:%s", c.ID, state, c.CompletedAt.Format(time.RFC3339Nano)), Head: c.Head, Name: c.Name, State: state, URL: c.URL, At: c.CompletedAt})
		}
		if len(checks.Runs) < 100 || page*100 >= checks.Total {
			break
		}
		if page == maxStatusPages {
			return out, fmt.Errorf("check runs exceed page limit")
		}
	}
	for _, source := range []struct{ path, kind string }{
		{path + "/reviews", "review"},
		{path + "/comments", "review-comment"},
		{fmt.Sprintf("/repos/%s/issues/%d/comments", repository, number), "comment"},
	} {
		comments, err := readPages[githubReviewComment](ctx, g, repository, source.path)
		if err != nil {
			return out, err
		}
		for _, c := range comments {
			at := c.UpdatedAt
			if at.IsZero() {
				at = c.SubmittedAt
			}
			out.Comments = append(out.Comments, Comment{ID: fmt.Sprintf("%s:%d:%s", source.kind, c.ID, at.Format(time.RFC3339Nano)), Author: c.User.Login, Kind: source.kind, Head: c.Commit, Text: c.Body, State: c.State, URL: c.URL, At: at})
		}
	}
	return out, nil
}
