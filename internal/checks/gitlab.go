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
// a GitLab personal access token. It is a distinct flow.Statuses implementation
// and shares no code with PullStatuses, which reads GitHub.
type GitLabStatuses struct {
	BaseURL string // defaults to https://gitlab.com
	Token   string
	HTTP    *http.Client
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
	TargetURL    string `json:"target_url"`
	AllowFailure bool   `json:"allow_failure"`
	PipelineID   int64  `json:"pipeline_id"`
}

// errGitLabNotFound is GitLab's answer for a commit the project does not have.
var errGitLabNotFound = errors.New("GitLab answered 404")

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
	repositories := []string{pushed.Repository}
	if !strings.EqualFold(pushed.Repository, pushed.Upstream) {
		repositories = append(repositories, pushed.Upstream)
	}
	var found, pending bool
	var failed []string
	var latest, failing gitlabPipeline
	var unknown []error
	for _, repository := range repositories {
		statuses, err := g.commitStatuses(ctx, repository, pushed.Commit)
		if errors.Is(err, errGitLabNotFound) {
			unknown = append(unknown, err)
			continue
		}
		if err != nil {
			return flow.CheckResult{}, err
		}
		for _, s := range statuses {
			found = true
			pipeline := gitlabPipeline{repository, s.PipelineID}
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
	}
	switch {
	case len(unknown) == len(repositories):
		return flow.CheckResult{}, errors.Join(unknown...)
	case !found:
		return flow.CheckResult{State: "none"}, nil
	case pending:
		return flow.CheckResult{State: "pending"}, nil
	case len(failed) > 0:
		slices.Sort(failed)
		return flow.CheckResult{State: "failed", Failed: slices.Compact(failed), URL: g.pipelineURL(failing)}, nil
	}
	return flow.CheckResult{State: "passed", URL: g.pipelineURL(latest)}, nil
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
		if err := g.read(ctx, "gitlab.statuses", repository, path, &chunk); err != nil {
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

func (g GitLabStatuses) read(ctx context.Context, action, repository, path string, out any) error {
	start := time.Now()
	status, err := g.send(ctx, http.MethodGet, path, out)
	ghlog.Log(ctx, start, ghlog.Entry{Action: action, Access: ghlog.Read, Repository: repository, Method: http.MethodGet, Path: path, Status: status, NoResponse: status == 0, Err: err})
	return err
}

// send makes one GitLab REST request. The token travels only in the
// PRIVATE-TOKEN header, never in the URL or an error, so a failure cannot leak
// it.
func (g GitLabStatuses) send(ctx context.Context, method, path string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, g.base()+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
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
		if resp.StatusCode == http.StatusNotFound {
			return resp.StatusCode, errGitLabNotFound
		}
		return resp.StatusCode, fmt.Errorf("GitLab answered %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, gitlabMaxResponse+1))
	if err != nil || len(data) > gitlabMaxResponse {
		return resp.StatusCode, fmt.Errorf("GitLab answered %d with a response that could not be read or is over %d bytes", resp.StatusCode, gitlabMaxResponse)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return resp.StatusCode, fmt.Errorf("GitLab answered %d with a response that could not be decoded", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
