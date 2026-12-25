package pulls

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

const (
	gitlabReviewedMRs      = 10
	gitlabReviewReaders    = 5
	gitlabFeedbackPageSize = 100
	gitlabFeedbackMaxPages = 50
)

type gitlabUser struct {
	Username string `json:"username"`
}

type gitlabDiscussion struct {
	Notes []struct {
		Body      string          `json:"body"`
		Author    gitlabUser      `json:"author"`
		CreatedAt time.Time       `json:"created_at"`
		System    bool            `json:"system"`
		Position  *gitlabPosition `json:"position"`
	} `json:"notes"`
}

type gitlabPosition struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	OldLine int    `json:"old_line"`
	NewLine int    `json:"new_line"`
}

func (p *gitlabPosition) place() (file string, line int) {
	switch {
	case p == nil:
		return "", 0
	case p.NewLine == 0 && p.OldLine != 0:
		return p.OldPath, p.OldLine
	default:
		return cmp.Or(p.NewPath, p.OldPath), p.NewLine
	}
}

type gitlabApprovals struct {
	ApprovedBy []struct {
		User       gitlabUser `json:"user"`
		ApprovedAt time.Time  `json:"approved_at"`
	} `json:"approved_by"`
}

type gitlabReviewer struct {
	User  gitlabUser `json:"user"`
	State string     `json:"state"`
}

// RecentReviews reads feedback on the ten most recently updated merge requests
// of repository (namespace/project), including closed and merged ones. Comments
// are the notes of every thread except GitLab's system notes. Reviews hold one
// verdict per person: an approval with the time GitLab records for it, or the
// state GitLab keeps for a reviewer who has finished a review, which is Undated
// because GitLab gives no time for it. GitLab's own pagination decides whether
// more feedback follows, since GitLab drops threads the token cannot see from a
// page and a short one need not be the last. Any failed read fails the whole.
func (g GitLab) RecentReviews(ctx context.Context, repository string) ([]ReviewedPull, error) {
	query := url.Values{"state": {"all"}, "order_by": {"updated_at"}, "sort": {"desc"}, "per_page": {strconv.Itoa(gitlabReviewedMRs)}}
	path := "/projects/" + gitlabProject(repository) + "/merge_requests?" + query.Encode()
	var mrs []struct {
		gitlabMR
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := g.do(ctx, "pulls.recent", ghlog.Read, repository, http.MethodGet, path, nil, http.StatusOK, &mrs); err != nil {
		return nil, fmt.Errorf("read recent merge requests of %s: %w", repository, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		readers sync.WaitGroup
		once    sync.Once
		failure error
	)
	slots := make(chan struct{}, gitlabReviewReaders)
	results := make([]ReviewedPull, len(mrs))
	for index, mr := range mrs {
		results[index] = ReviewedPull{PullRequest: mr.pull(""), UpdatedAt: mr.UpdatedAt}
		readers.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := g.readFeedback(ctx, repository, &results[index]); err != nil {
				once.Do(func() { failure = err })
				cancel()
			}
		})
	}
	readers.Wait()
	if failure != nil {
		return nil, failure
	}
	return results, nil
}

func (g GitLab) readFeedback(ctx context.Context, repository string, pull *ReviewedPull) error {
	discussions, err := gitlabFeedback[gitlabDiscussion](ctx, g, repository, pull.Number, "discussions")
	if err != nil {
		return err
	}
	for _, discussion := range discussions {
		for _, note := range discussion.Notes {
			if note.System {
				continue
			}
			file, line := note.Position.place()
			pull.Comments = append(pull.Comments, ReviewComment{Author: note.Author.Username, File: file, Line: line,
				Body: note.Body, CreatedAt: note.CreatedAt})
		}
	}
	var approvals gitlabApprovals
	path := mergeRequestPath(repository, pull.Number) + "/approvals"
	if err := g.do(ctx, "pulls.approvals", ghlog.Read, repository, http.MethodGet, path, nil, http.StatusOK, &approvals); err != nil {
		return fmt.Errorf("read approvals of merge request %s!%d: %w", repository, pull.Number, err)
	}
	approved := map[string]bool{}
	for _, approval := range approvals.ApprovedBy {
		approved[approval.User.Username] = true
		pull.Reviews = append(pull.Reviews, Review{Reviewer: approval.User.Username, State: "approved",
			SubmittedAt: approval.ApprovedAt, Undated: approval.ApprovedAt.IsZero()})
	}
	reviewers, err := gitlabFeedback[gitlabReviewer](ctx, g, repository, pull.Number, "reviewers")
	if err != nil {
		return err
	}
	for _, reviewer := range reviewers {
		switch reviewer.State {
		case "", "unreviewed", "review_started", "review_failed":
			continue
		}
		if !approved[reviewer.User.Username] {
			pull.Reviews = append(pull.Reviews, Review{Reviewer: reviewer.User.Username, State: reviewer.State, Undated: true})
		}
	}
	return nil
}

func gitlabFeedback[Item any](ctx context.Context, g GitLab, repository string, number int, kind string) ([]Item, error) {
	var all []Item
	for page := 1; page <= gitlabFeedbackMaxPages; page++ {
		path := fmt.Sprintf("%s/%s?per_page=%d&page=%d", mergeRequestPath(repository, number), kind, gitlabFeedbackPageSize, page)
		var items []Item
		header, err := g.exchange(ctx, "pulls."+kind, ghlog.Read, repository, http.MethodGet, path, nil, http.StatusOK, &items)
		if err != nil {
			return nil, fmt.Errorf("read %s of merge request %s!%d: %w", kind, repository, number, err)
		}
		all = append(all, items...)
		if !gitlabHasNextPage(header, len(items) == gitlabFeedbackPageSize) {
			return all, nil
		}
	}
	return nil, fmt.Errorf("read %s of merge request %s!%d: there are more than %d pages", kind, repository, number, gitlabFeedbackMaxPages)
}

func gitlabHasNextPage(header http.Header, full bool) bool {
	if next, reported := header["X-Next-Page"]; reported {
		return strings.TrimSpace(strings.Join(next, "")) != ""
	}
	if links := header.Values("Link"); len(links) != 0 {
		return strings.Contains(strings.Join(links, ","), `rel="next"`)
	}
	return full
}
