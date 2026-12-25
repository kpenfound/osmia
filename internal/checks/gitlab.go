package checks

import (
	"context"
	"encoding/json"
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
	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/gitlab"
)

// GitLabCI is the name a project chooses GitLab's pipeline statuses with, the
// GitLab counterpart to CI (dagger-cloud) for GitHub.
const GitLabCI = "gitlab-ci"

// GitLabStatuses reads a pushed commit's checks from the pipeline and commit
// statuses of the GitLab projects it can run in. BaseURL is the instance-wide
// GitLab base URL, whose web and REST API share a host; Token authenticates as
// a GitLab personal access token. LogReads lists the upstream projects whose
// failed job logs Evidence may return, for jobs in their forks too; empty
// allows none. It is a distinct flow.Statuses implementation and shares no code
// with PullStatuses, which reads GitHub.
type GitLabStatuses struct {
	BaseURL  string // defaults to https://gitlab.com
	Token    string
	LogReads []string
	HTTP     *http.Client
}

// Host is GitLab.
func (GitLabStatuses) Host() string { return flow.GitLabHost }

// gitlabCommitStatus is one status GitLab holds for a context (a pipeline job
// or an external commit status) of a commit. Status is one of GitLab's build
// states: created, waiting_for_resource, preparing, pending, running,
// scheduled, success, failed, canceled, skipped or manual. AllowFailure marks
// a job whose failure does not fail its pipeline.
type gitlabCommitStatus struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	AllowFailure bool   `json:"allow_failure"`
	PipelineID   int64  `json:"pipeline_id"`
	TargetURL    string `json:"target_url"`
}

func (s gitlabCommitStatus) failing() bool { return s.Status == "failed" || s.Status == "canceled" }

// gitlabProjectStatus is a status and the project that holds it.
type gitlabProjectStatus struct {
	gitlabCommitStatus
	repository string
}

// gitlabRefusal is an HTTP status GitLab answered instead of 200.
type gitlabRefusal int

func (r gitlabRefusal) Error() string { return fmt.Sprintf("GitLab answered %d", int(r)) }

// errGitLabNotFound is GitLab's answer for a commit the project does not have.
const errGitLabNotFound = gitlabRefusal(http.StatusNotFound)

// Statuses combines the statuses of the project the commit was pushed to and,
// when it differs, of the upstream project, because GitLab runs a fork's merge
// request pipeline in either. It reports none while neither holds a status,
// pending while any status is not yet in a terminal state, and passed or failed
// once every status has settled. A status in one project never replaces one of
// the same name in the other. A failing status (failed or canceled, unless the
// job allows failure) names a failing context in the result's Failed list, and
// the result then links to a failing pipeline. A commit that only one project
// has is read from that one; a commit that no project has is an error.
func (g GitLabStatuses) Statuses(ctx context.Context, pushed flow.PushedCommit) (flow.CheckResult, error) {
	statuses, err := g.projectStatuses(ctx, pushed)
	if err != nil {
		return flow.CheckResult{}, err
	}
	var pending bool
	var failed []string
	var latest, failing gitlabPipeline
	for _, s := range statuses {
		pipeline := gitlabPipeline{s.repository, s.PipelineID}
		latest = latest.later(pipeline)
		switch s.Status {
		case "failed", "canceled":
			if !s.AllowFailure {
				failed = append(failed, s.Name)
				failing = failing.later(pipeline)
			}
		case "success", "skipped", "manual":
		default:
			pending = true
		}
	}
	switch {
	case len(statuses) == 0:
		return flow.CheckResult{State: "none"}, nil
	case pending:
		return flow.CheckResult{State: "pending"}, nil
	case len(failed) > 0:
		slices.Sort(failed)
		return flow.CheckResult{State: "failed", Failed: slices.Compact(failed), URL: g.pipelineURL(failing)}, nil
	}
	return flow.CheckResult{State: "passed", URL: g.pipelineURL(latest)}, nil
}

// gitlabProjects names the projects a pushed commit's jobs can run in.
func gitlabProjects(pushed flow.PushedCommit) []string {
	if strings.EqualFold(pushed.Repository, pushed.Upstream) {
		return []string{pushed.Repository}
	}
	return []string{pushed.Repository, pushed.Upstream}
}

// projectStatuses reads the commit's statuses from each of its projects. A
// project that does not have the commit is passed over unless none has it.
func (g GitLabStatuses) projectStatuses(ctx context.Context, pushed flow.PushedCommit) ([]gitlabProjectStatus, error) {
	repositories := gitlabProjects(pushed)
	var out []gitlabProjectStatus
	var unknown []error
	for _, repository := range repositories {
		statuses, err := g.commitStatuses(ctx, repository, pushed.Commit)
		if errors.Is(err, errGitLabNotFound) {
			unknown = append(unknown, err)
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, s := range statuses {
			out = append(out, gitlabProjectStatus{s, repository})
		}
	}
	if len(unknown) == len(repositories) {
		return nil, errors.Join(unknown...)
	}
	return out, nil
}

// gitlabPipeline is a pipeline and the project it ran in. GitLab numbers
// pipelines across the whole instance, so a larger id is a later pipeline
// whatever its project.
type gitlabPipeline struct {
	repository string
	id         int64
}

func (p gitlabPipeline) later(other gitlabPipeline) gitlabPipeline {
	if other.id > p.id {
		return other
	}
	return p
}

const (
	gitlabStatusPageSize = 100
	gitlabMaxStatusPages = 50
	gitlabMaxResponse    = 8 << 20
	gitlabMaxErrorBody   = 64 << 10
)

// commitStatuses reads GET /projects/{id}/repository/commits/{sha}/statuses
// page by page until every status is held. GitLab returns the latest status of
// each context by default; when a context still appears twice, the status with
// the larger id is kept.
func (g GitLabStatuses) commitStatuses(ctx context.Context, repository, commit string) ([]gitlabCommitStatus, error) {
	var out []gitlabCommitStatus
	index := map[string]int{}
	for page := 1; page <= gitlabMaxStatusPages; page++ {
		query := url.Values{"per_page": {strconv.Itoa(gitlabStatusPageSize)}, "page": {strconv.Itoa(page)}}
		path := "/api/v4/projects/" + url.PathEscape(repository) + "/repository/commits/" + url.PathEscape(commit) + "/statuses?" + query.Encode()
		var chunk []gitlabCommitStatus
		if err := g.read(ctx, "gitlab.statuses", repository, path, "application/json", gitlabJSON(&chunk)); err != nil {
			return nil, fmt.Errorf("read the GitLab statuses of %s@%s: %w", repository, commit, err)
		}
		for _, s := range chunk {
			if i, ok := index[s.Name]; ok {
				if s.ID > out[i].ID {
					out[i] = s
				}
				continue
			}
			index[s.Name] = len(out)
			out = append(out, s)
		}
		if len(chunk) < gitlabStatusPageSize {
			return out, nil
		}
	}
	return nil, fmt.Errorf("read the GitLab statuses of %s@%s: more than %d pages", repository, commit, gitlabMaxStatusPages)
}

// pipelineURL is the pipeline's web URL, the overall link the final review
// shows, or empty when no status named a pipeline.
func (g GitLabStatuses) pipelineURL(p gitlabPipeline) string {
	if p.id == 0 {
		return ""
	}
	return g.base() + "/" + p.repository + "/-/pipelines/" + strconv.FormatInt(p.id, 10)
}

func (g GitLabStatuses) base() string {
	if g.BaseURL == "" {
		return "https://gitlab.com"
	}
	return strings.TrimSuffix(g.BaseURL, "/")
}

func (g GitLabStatuses) read(ctx context.Context, action, repository, path, accept string, receive func(io.Reader) error) error {
	start := time.Now()
	status, err := g.send(ctx, path, accept, receive)
	ghlog.Log(ctx, start, ghlog.Entry{Action: action, Access: ghlog.Read, Repository: repository, Method: http.MethodGet, Path: path, Status: status, NoResponse: status == 0, Err: err})
	return err
}

// send makes one GitLab REST request and hands a successful response's body to
// receive. The token travels only in the PRIVATE-TOKEN header, never in the URL
// or an error, so a failure cannot leak it.
func (g GitLabStatuses) send(ctx context.Context, path, accept string, receive func(io.Reader) error) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base()+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", accept)
	if g.Token != "" {
		req.Header.Set("PRIVATE-TOKEN", g.Token)
	}
	resp, err := gitlab.Do(g.HTTP, req)
	if errors.Is(err, gitlab.ErrRedirect) {
		return 0, err
	}
	if err != nil {
		return 0, errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, gitlabMaxErrorBody))
		return resp.StatusCode, gitlabRefusal(resp.StatusCode)
	}
	return resp.StatusCode, receive(resp.Body)
}

func gitlabJSON(out any) func(io.Reader) error {
	return func(body io.Reader) error {
		data, err := io.ReadAll(io.LimitReader(body, gitlabMaxResponse+1))
		if err != nil || len(data) > gitlabMaxResponse {
			return fmt.Errorf("GitLab answered 200 with a response that could not be read or is over %d bytes", gitlabMaxResponse)
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("GitLab answered 200 with a response that could not be decoded")
		}
		return nil
	}
}
