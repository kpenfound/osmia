package pulls

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// ReviewedPull groups a pull request with the feedback on its changes.
type ReviewedPull struct {
	PullRequest
	UpdatedAt time.Time       `json:"updated_at"`
	Reviews   []Review        `json:"reviews"`
	Comments  []ReviewComment `json:"comments"`
}

// Review records a reviewer's verdict in the host's own terms and any text the
// host keeps with it. Undated marks a verdict the host gives no time for, whose
// JSON form has no submitted_at.
type Review struct {
	Reviewer    string    `json:"reviewer"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
	Body        string    `json:"body"`
	Undated     bool      `json:"-"`
}

// MarshalJSON leaves submitted_at out of an undated review.
func (review Review) MarshalJSON() ([]byte, error) {
	type dated Review
	if !review.Undated {
		return json.Marshal(dated(review))
	}
	return json.Marshal(struct {
		dated
		SubmittedAt *time.Time `json:"submitted_at,omitempty"`
	}{dated: dated(review)})
}

// ReviewComment is feedback on a file, or on the merge request as a whole when
// File is empty. Line falls back to the original line for an outdated GitHub
// diff, counts in the old file for a comment on a line GitLab shows as removed,
// and is zero for a comment without a line.
type ReviewComment struct {
	Author    string    `json:"author"`
	File      string    `json:"file"`
	Line      int       `json:"line"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// RecentReviews reads feedback on the ten most recently updated pull
// requests of repository (owner/name), including closed and merged ones.
func (github GitHub) RecentReviews(ctx context.Context, repository string) ([]ReviewedPull, error) {
	path := "/repos/" + repository + "/pulls?state=all&sort=updated&direction=desc&per_page=10"
	var pulls []struct {
		githubPull
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := github.doRead(ctx, "pulls.recent", repository, path, &pulls); err != nil {
		return nil, fmt.Errorf("read recent pull requests of %s: %w", repository, err)
	}
	results := make([]ReviewedPull, 0, len(pulls))
	for _, pull := range pulls {
		result := ReviewedPull{PullRequest: pull.pull(), UpdatedAt: pull.UpdatedAt}
		reviews, err := github.feedback(ctx, repository, pull.Number, "reviews")
		if err != nil {
			return nil, err
		}
		for _, review := range reviews {
			result.Reviews = append(result.Reviews, Review{Reviewer: review.User.Login, State: review.State,
				SubmittedAt: review.SubmittedAt, Body: review.Body})
		}
		comments, err := github.feedback(ctx, repository, pull.Number, "comments")
		if err != nil {
			return nil, err
		}
		for _, comment := range comments {
			line := comment.Line
			if line == 0 {
				line = comment.OriginalLine
			}
			result.Comments = append(result.Comments, ReviewComment{Author: comment.User.Login, File: comment.Path,
				Line: line, Body: comment.Body, CreatedAt: comment.CreatedAt})
		}
		results = append(results, result)
	}
	return results, nil
}

type githubFeedback struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body         string    `json:"body"`
	State        string    `json:"state"`
	SubmittedAt  time.Time `json:"submitted_at"`
	Path         string    `json:"path"`
	Line         int       `json:"line"`
	OriginalLine int       `json:"original_line"`
	CreatedAt    time.Time `json:"created_at"`
}

func (github GitHub) feedback(ctx context.Context, repository string, number int, kind string) ([]githubFeedback, error) {
	const pageSize = 100
	const maxPages = 50
	var all []githubFeedback
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/repos/%s/pulls/%d/%s?per_page=%d&page=%d", repository, number, kind, pageSize, page)
		var items []githubFeedback
		if err := github.doRead(ctx, "pulls."+kind, repository, path, &items); err != nil {
			return nil, fmt.Errorf("read %s of pull request %s#%d: %w", kind, repository, number, err)
		}
		all = append(all, items...)
		if len(items) < pageSize {
			return all, nil
		}
	}
	return nil, fmt.Errorf("read %s of pull request %s#%d: reached the limit of %d pages", kind, repository, number, maxPages)
}
