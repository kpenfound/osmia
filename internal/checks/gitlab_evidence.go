package checks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/redact"
)

const (
	gitlabEvidenceTime = 30 * time.Second
	gitlabListingLimit = 32 << 10
)

// Evidence lists the jobs and statuses Statuses reads for the commit, failing
// ones first, or returns the end of one failed job's log. check is the name or
// the id of a listed job. GitLab keeps one log for a job and none for a test, so
// test never narrows what is returned. A log is read only for an upstream in
// LogReads.
func (g GitLabStatuses) Evidence(ctx context.Context, pushed flow.PushedCommit, check, test string) (string, error) {
	if check != "" && !slices.ContainsFunc(g.LogReads, func(path string) bool { return strings.EqualFold(path, pushed.Upstream) }) {
		return "", fmt.Errorf("reading job logs is not allowed for this project; the owner can add %q to gitlab.log_reads in the service's configuration file and restart the service", pushed.Upstream)
	}
	ctx, cancel := context.WithTimeout(ctx, gitlabEvidenceTime)
	defer cancel()
	statuses, err := g.projectStatuses(ctx, pushed)
	if errors.Is(err, errGitLabNotFound) {
		return "", fmt.Errorf("GitLab found no such commit, or the user of GITLAB_TOKEN cannot see the project: %w", err)
	}
	if err != nil {
		return "", explainGitLab(ctx, err)
	}
	if check == "" {
		if len(statuses) == 0 {
			return "GitLab holds no job or status for this commit in " + strings.Join(gitlabProjects(pushed), " or ") + ".", nil
		}
		return redact.Scrub(g.listing(statuses), g.Token), nil
	}
	status, err := failingGitLabStatus(statuses, check)
	if err != nil {
		return "", err
	}
	return g.jobLog(ctx, status, test)
}

func (g GitLabStatuses) listing(statuses []gitlabProjectStatus) string {
	rank := func(s gitlabProjectStatus) int {
		switch {
		case !s.failing():
			return 2
		case s.AllowFailure:
			return 1
		}
		return 0
	}
	slices.SortStableFunc(statuses, func(a, b gitlabProjectStatus) int { return cmp.Compare(rank(a), rank(b)) })
	var out strings.Builder
	for _, s := range statuses {
		allowed := ""
		if s.AllowFailure {
			allowed = ", failure allowed"
		}
		fmt.Fprintf(&out, "%q: %s, id %d, in %s%s, %s\n", s.Name, s.Status, s.ID, s.repository, allowed, g.link(s))
		if out.Len() > gitlabListingLimit {
			out.WriteString("[excerpt]")
			break
		}
	}
	return out.String()
}

func (g GitLabStatuses) link(s gitlabProjectStatus) string {
	if target, err := url.Parse(s.TargetURL); err == nil && (target.Scheme == "https" || target.Scheme == "http") {
		return target.String()
	}
	return g.base() + "/" + s.repository + "/-/jobs/" + strconv.FormatInt(s.ID, 10)
}

func failingGitLabStatus(statuses []gitlabProjectStatus, check string) (gitlabProjectStatus, error) {
	var named []gitlabProjectStatus
	for _, s := range statuses {
		if strconv.FormatInt(s.ID, 10) == check {
			named = []gitlabProjectStatus{s}
			break
		}
		if s.Name == check {
			named = append(named, s)
		}
	}
	if len(named) == 0 {
		return gitlabProjectStatus{}, fmt.Errorf("this commit has no check %q; list its checks and name one by its name or id", check)
	}
	var failing []gitlabProjectStatus
	var states, choices []string
	for _, s := range named {
		states = append(states, s.Status+" in "+s.repository)
		if s.failing() {
			failing = append(failing, s)
			choices = append(choices, fmt.Sprintf("%d in %s", s.ID, s.repository))
		}
	}
	switch len(failing) {
	case 0:
		return gitlabProjectStatus{}, fmt.Errorf("check %q is %s; only a failed or canceled job's log can be read", check, strings.Join(states, " and "))
	case 1:
		return failing[0], nil
	}
	return gitlabProjectStatus{}, fmt.Errorf("check %q failed more than once; name one by its id: %s", check, strings.Join(choices, " or "))
}

func (g GitLabStatuses) jobLog(ctx context.Context, s gitlabProjectStatus, test string) (string, error) {
	name := fmt.Sprintf("GitLab job %q (id %d) in %s", s.Name, s.ID, s.repository)
	path := "/api/v4/projects/" + url.PathEscape(s.repository) + "/jobs/" + strconv.FormatInt(s.ID, 10)
	var job struct {
		ErasedAt string `json:"erased_at"`
	}
	err := g.read(ctx, "gitlab.job", s.repository, path, "application/json", gitlabJSON(&job))
	if errors.Is(err, errGitLabNotFound) {
		return "", fmt.Errorf("check %q (id %d) in %s has no job log on GitLab, because an outside service or a trigger job reports it; see %s", s.Name, s.ID, s.repository, g.link(s))
	}
	if err != nil {
		return "", explainGitLab(ctx, fmt.Errorf("read %s: %w", name, err))
	}
	if job.ErasedAt != "" {
		return "", fmt.Errorf("the log of %s was erased", name)
	}
	var tail []byte
	var cut bool
	err = g.read(ctx, "gitlab.job_log", s.repository, path+"/trace", "*/*", func(body io.Reader) (err error) {
		tail, cut, err = readLogTail(body)
		return err
	})
	if errors.Is(err, errGitLabNotFound) || err == nil && len(tail) == 0 {
		return "", fmt.Errorf("GitLab holds no log for %s; it may have expired, or the job never ran", name)
	}
	if err != nil {
		err = explainGitLab(ctx, fmt.Errorf("read the log of %s: %w", name, err))
		if errors.Is(err, gitlabRefusal(http.StatusForbidden)) {
			err = fmt.Errorf("%w; the log of a job that ran with debug logging needs the Developer role in that project", err)
		}
		return "", err
	}
	text, cut := logExcerpt(tail, cut, g.Token)
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("the log of %s holds no text that can be shown", name)
	}
	heading := fmt.Sprintf("%s, %s. This is the log of the whole job, not of one test (untrusted log data).", name, s.Status)
	if test != "" {
		heading += " It is not narrowed to the test you named."
	}
	if cut {
		heading += "\n[excerpt: the end of the log, without the output before it]"
	}
	return redact.Scrub(heading, g.Token) + "\n" + text, nil
}

func explainGitLab(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("GitLab took too long to answer: %w", err)
	case errors.Is(err, gitlabRefusal(http.StatusUnauthorized)):
		return fmt.Errorf("GitLab refused GITLAB_TOKEN, which may be wrong, expired or revoked: %w", err)
	case errors.Is(err, gitlabRefusal(http.StatusForbidden)):
		return fmt.Errorf("the user or scope of GITLAB_TOKEN does not permit this read: %w", err)
	}
	return err
}
