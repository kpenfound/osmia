package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/ghlog"
)

// GitLabCI is the name a project chooses GitLab's pipeline statuses with, the
// GitLab counterpart to CI (dagger-cloud) for GitHub.
const GitLabCI = "gitlab-ci"

// GitLabStatuses reads a commit's checks from a GitLab project's pipeline and
// commit statuses. BaseURL is the instance-wide GitLab base URL, whose web and
// REST API share a host; Token authenticates as a GitLab personal access
// token. It is a distinct flow.Statuses implementation and shares no code with
// PullStatuses, which reads GitHub.
type GitLabStatuses struct {
	BaseURL string // defaults to https://gitlab.com
	Token   string
	HTTP    *http.Client
}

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

// Statuses reports none while GitLab has posted no status for the commit,
// pending while any posted status is not yet in a terminal state, and passed
// or failed once every status has settled. A failing status (failed or
// canceled, unless the job allows failure) names a failing context in the
// result's Failed list, matching the state semantics the dagger-cloud GitHub
// reader produces.
func (g GitLabStatuses) Statuses(ctx context.Context, repository, commit string) (flow.CheckResult, error) {
	statuses, err := g.commitStatuses(ctx, repository, commit)
	if err != nil {
		return flow.CheckResult{}, err
	}
	if len(statuses) == 0 {
		return flow.CheckResult{State: "none"}, nil
	}
	pending := false
	var failed []string
	var pipeline int64
	for _, s := range statuses {
		if s.PipelineID > pipeline {
			pipeline = s.PipelineID
		}
		switch s.Status {
		case "failed", "canceled":
			if !s.AllowFailure {
				failed = append(failed, s.Name)
			}
		case "success", "skipped", "manual":
			// A terminal state that does not fail the pipeline; nothing to wait for.
		default:
			// created, waiting_for_resource, preparing, pending, running,
			// scheduled or anything unrecognised: not settled yet.
			pending = true
		}
	}
	if pending {
		return flow.CheckResult{State: "pending"}, nil
	}
	sort.Strings(failed)
	result := flow.CheckResult{State: "passed", URL: g.pipelineURL(repository, pipeline)}
	if len(failed) > 0 {
		result.State, result.Failed = "failed", failed
	}
	return result, nil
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

// pipelineURL is the web URL of the commit's pipeline, the overall link the
// final review shows, or empty when no status named a pipeline.
func (g GitLabStatuses) pipelineURL(repository string, pipeline int64) string {
	if pipeline == 0 {
		return ""
	}
	return g.base() + "/" + repository + "/-/pipelines/" + strconv.FormatInt(pipeline, 10)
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
	client := g.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, gitlabMaxErrorBody))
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
