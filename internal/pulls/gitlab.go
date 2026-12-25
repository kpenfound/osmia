package pulls

import (
	"bytes"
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
	"github.com/kpenfound/osmia/internal/gitlab"
)

// GitLab finds, opens and updates merge requests through the GitLab REST API
// (v4). Token, when set, is sent as the PRIVATE-TOKEN header. BaseURL is the
// GitLab instance; the v4 API lives under its /api/v4 path, so a self-managed
// instance works by pointing BaseURL at it.
//
// GitLab has no pull request: a merge request is its equivalent, and this
// client maps the merge request lifecycle onto the host-neutral PullRequest,
// New and Update types so the delivery flow drives it exactly as it drives the
// GitHub client. Repository arguments are namespace/project path strings, which
// GitLab identifies by their URL-encoded form.
type GitLab struct {
	BaseURL string // defaults to https://gitlab.com
	Token   string
	HTTP    *http.Client
}

// Credentialed reports whether g has a token; without one GitLab reads public
// projects but refuses to open a merge request.
func (g GitLab) Credentialed() bool { return g.Token != "" }

type gitlabMR struct {
	IID             int     `json:"iid"`
	ID              int     `json:"id"`
	WebURL          string  `json:"web_url"`
	State           string  `json:"state"` // opened, closed, merged or locked
	MergedAt        *string `json:"merged_at"`
	MergeCommitSHA  string  `json:"merge_commit_sha"`
	SquashCommitSHA string  `json:"squash_commit_sha"`
	Draft           bool    `json:"draft"`
	WorkInProgress  bool    `json:"work_in_progress"`
	Title           string  `json:"title"`
	Description     string  `json:"description"`
	SourceBranch    string  `json:"source_branch"`
	TargetBranch    string  `json:"target_branch"`
	SHA             string  `json:"sha"`
	SourceProjectID int     `json:"source_project_id"`
	TargetProjectID int     `json:"target_project_id"`
}

// draftPrefix matches the title prefix GitLab reads as a draft marker, in any
// of the forms GitLab accepts, so Ready and Draft can add or strip it and the
// mapped PullRequest.Title carries none of it.
var draftPrefix = regexp.MustCompile(`(?i)^(\[draft\]|\(draft\)|draft:)\s*`)

func stripDraft(title string) string {
	for {
		trimmed := draftPrefix.ReplaceAllString(title, "")
		if trimmed == title {
			return strings.TrimSpace(title)
		}
		title = trimmed
	}
}

func (m gitlabMR) draft() bool { return m.Draft || m.WorkInProgress }

func (m gitlabMR) state() string {
	switch m.State {
	case "opened", "locked":
		return "open"
	}
	return "closed"
}

// pull maps a GitLab merge request onto the host-neutral PullRequest. GitLab
// reports a merge request as locked while its merge is running, so a locked one
// is open until GitLab reports how the merge settled. A GitLab
// merge request has no field naming its source project's path, so Find passes
// the head repository it already holds; the lifecycle methods that address a
// merge request by its number leave it empty, as the delivery flow does not
// read it from them.
func (m gitlabMR) pull(headRepository string) PullRequest {
	return PullRequest{
		Number:         m.IID,
		URL:            m.WebURL,
		State:          m.state(),
		Merged:         m.State == "merged",
		MergeCommit:    m.MergeCommitSHA,
		Draft:          m.draft(),
		Head:           m.SourceBranch,
		HeadRepository: headRepository,
		HeadCommit:     m.SHA,
		Base:           m.TargetBranch,
		Title:          stripDraft(m.Title),
		Body:           m.Description,
	}
}

func gitlabProject(repository string) string { return url.PathEscape(repository) }

func mergeRequestPath(repository string, number int) string {
	return "/projects/" + gitlabProject(repository) + "/merge_requests/" + strconv.Itoa(number)
}

// projectID reads the numeric identity GitLab holds for a namespaced project
// path, which Find needs to recognise a merge request's source project and
// Create needs to name a fork's target project.
func (g GitLab) projectID(ctx context.Context, repository string) (int, error) {
	var project struct {
		ID int `json:"id"`
	}
	if err := g.do(ctx, "projects.get", ghlog.Read, repository, http.MethodGet, "/projects/"+gitlabProject(repository), nil, http.StatusOK, &project); err != nil {
		return 0, err
	}
	return project.ID, nil
}

// Find returns the merge requests of repository, open or closed, whose source
// branch is branch of headRepository. It lists the merge requests the target
// project repository holds for the branch, then keeps those whose source
// project is headRepository.
func (g GitLab) Find(ctx context.Context, repository, headRepository, branch string) ([]PullRequest, error) {
	source, err := g.projectID(ctx, headRepository)
	if err != nil {
		return nil, fmt.Errorf("find merge requests of %s from %s:%s: %w", repository, headRepository, branch, err)
	}
	query := url.Values{"source_branch": {branch}, "state": {"all"}, "per_page": {"100"}}
	var mrs []gitlabMR
	path := "/projects/" + gitlabProject(repository) + "/merge_requests?" + query.Encode()
	if err := g.do(ctx, "pulls.find", ghlog.Read, repository, http.MethodGet, path, nil, http.StatusOK, &mrs); err != nil {
		return nil, fmt.Errorf("find merge requests of %s from %s:%s: %w", repository, headRepository, branch, err)
	}
	var out []PullRequest
	for _, m := range mrs {
		if m.SourceBranch == branch && m.SourceProjectID == source {
			out = append(out, m.pull(headRepository))
		}
	}
	return out, nil
}

// Create opens a merge request from pr.Head of pr.HeadRepository onto pr.Base
// of repository. GitLab opens the merge request on the source project, so when
// the head repository differs from the target repository Create names the
// target project by its numeric id. A draft is opened with GitLab's "Draft:"
// title marker.
func (g GitLab) Create(ctx context.Context, repository string, pr New) (PullRequest, error) {
	title := strings.TrimSpace(pr.Title)
	if pr.Draft {
		title = "Draft: " + stripDraft(title)
	}
	body := map[string]any{"source_branch": pr.Head, "target_branch": pr.Base, "title": title, "description": pr.Body}
	if !strings.EqualFold(repository, pr.HeadRepository) {
		target, err := g.projectID(ctx, repository)
		if err != nil {
			return PullRequest{}, fmt.Errorf("open a merge request on %s from %s:%s: %w", repository, pr.HeadRepository, pr.Head, err)
		}
		body["target_project_id"] = target
	}
	var created gitlabMR
	path := "/projects/" + gitlabProject(pr.HeadRepository) + "/merge_requests"
	if err := g.do(ctx, "pulls.create", ghlog.Write, repository, http.MethodPost, path, body, http.StatusCreated, &created); err != nil {
		return PullRequest{}, fmt.Errorf("open a merge request on %s from %s:%s: %w", repository, pr.HeadRepository, pr.Head, err)
	}
	return created.pull(pr.HeadRepository), nil
}

// Update retargets an existing merge request and applies its approved text. A
// merge request still held as a draft keeps its draft marker: GitLab reads the
// marker from the title, so Update re-applies it rather than marking a draft
// ready as a side effect of changing its title.
func (g GitLab) Update(ctx context.Context, repository string, number int, change Update) (PullRequest, error) {
	current, err := g.get(ctx, repository, number)
	if err != nil {
		return PullRequest{}, fmt.Errorf("read merge request %s!%d: %w", repository, number, err)
	}
	title := strings.TrimSpace(change.Title)
	if current.draft() {
		title = "Draft: " + stripDraft(title)
	}
	body := map[string]any{"target_branch": change.Base, "title": title, "description": change.Body}
	var updated gitlabMR
	if err := g.do(ctx, "pulls.update", ghlog.Write, repository, http.MethodPut, mergeRequestPath(repository, number), body, http.StatusOK, &updated); err != nil {
		return PullRequest{}, fmt.Errorf("update merge request %s!%d: %w", repository, number, err)
	}
	return updated.pull(""), nil
}

// Ready converts a draft merge request to one ready for review by stripping the
// draft marker from its title. A merge request that is already ready is left
// unchanged.
func (g GitLab) Ready(ctx context.Context, repository string, number int) (PullRequest, error) {
	current, err := g.get(ctx, repository, number)
	if err != nil {
		return PullRequest{}, fmt.Errorf("read merge request %s!%d: %w", repository, number, err)
	}
	if !current.draft() {
		return current.pull(""), nil
	}
	var updated gitlabMR
	body := map[string]any{"title": stripDraft(current.Title)}
	if err := g.do(ctx, "pulls.ready", ghlog.Write, repository, http.MethodPut, mergeRequestPath(repository, number), body, http.StatusOK, &updated); err != nil {
		return PullRequest{}, fmt.Errorf("mark merge request %s!%d ready for review: %w", repository, number, err)
	}
	return updated.pull(""), nil
}

func (g GitLab) get(ctx context.Context, repository string, number int) (gitlabMR, error) {
	var out gitlabMR
	err := g.do(ctx, "pulls.get", ghlog.Read, repository, http.MethodGet, mergeRequestPath(repository, number), nil, http.StatusOK, &out)
	return out, err
}

// Close closes an unmerged merge request. A merged or already-closed merge
// request is left alone, so a retry after a lost response changes nothing. One
// that GitLab is merging is also left alone, and is returned as open.
func (g GitLab) Close(ctx context.Context, repository string, number int) (PullRequest, error) {
	current, err := g.get(ctx, repository, number)
	if err != nil {
		return PullRequest{}, err
	}
	if current.State != "opened" {
		return current.pull(""), nil
	}
	var closed gitlabMR
	err = g.do(ctx, "pulls.close", ghlog.Write, repository, http.MethodPut, mergeRequestPath(repository, number), map[string]any{"state_event": "close"}, http.StatusOK, &closed)
	return closed.pull(""), err
}

// Draft returns an open merge request to a draft by adding the draft marker to
// its title. A merged, closed or already-draft merge request is left alone, as is
// one that GitLab is merging.
func (g GitLab) Draft(ctx context.Context, repository string, number int) (PullRequest, error) {
	current, err := g.get(ctx, repository, number)
	if err != nil {
		return PullRequest{}, err
	}
	if current.State != "opened" || current.draft() {
		return current.pull(""), nil
	}
	var drafted gitlabMR
	body := map[string]any{"title": "Draft: " + stripDraft(current.Title)}
	err = g.do(ctx, "pulls.draft", ghlog.Write, repository, http.MethodPut, mergeRequestPath(repository, number), body, http.StatusOK, &drafted)
	return drafted.pull(""), err
}

type gitlabNote struct {
	Body string `json:"body"`
}

// CloseWithComment comments on and closes an open merge request. It leaves a
// merged or already-closed merge request alone, and posts the comment only
// once: a note with the same body already on the merge request is not posted
// again, so a retry after a lost response or a restart adds nothing. A merge
// request that GitLab is merging is also left alone, and is returned as open.
func (g GitLab) CloseWithComment(ctx context.Context, repository string, number int, comment string) (PullRequest, error) {
	current, err := g.get(ctx, repository, number)
	if err != nil {
		return PullRequest{}, fmt.Errorf("read merge request %s!%d: %w", repository, number, err)
	}
	if current.State != "opened" {
		return current.pull(""), nil
	}
	notesPath := mergeRequestPath(repository, number) + "/notes"
	query := url.Values{"per_page": {"100"}}
	var existing []gitlabNote
	if err := g.do(ctx, "notes.list", ghlog.Read, repository, http.MethodGet, notesPath+"?"+query.Encode(), nil, http.StatusOK, &existing); err != nil {
		return PullRequest{}, fmt.Errorf("read the comments of merge request %s!%d: %w", repository, number, err)
	}
	posted := false
	for _, n := range existing {
		if n.Body == comment {
			posted = true
		}
	}
	if !posted {
		var created gitlabNote
		if err := g.do(ctx, "notes.create", ghlog.Write, repository, http.MethodPost, notesPath, map[string]any{"body": comment}, http.StatusCreated, &created); err != nil {
			return PullRequest{}, fmt.Errorf("comment on merge request %s!%d: %w", repository, number, err)
		}
	}
	var closed gitlabMR
	if err := g.do(ctx, "pulls.close", ghlog.Write, repository, http.MethodPut, mergeRequestPath(repository, number), map[string]any{"state_event": "close"}, http.StatusOK, &closed); err != nil {
		return PullRequest{}, fmt.Errorf("close merge request %s!%d: %w", repository, number, err)
	}
	return closed.pull(""), nil
}

func (g GitLab) do(ctx context.Context, action, access, repository, method, path string, in any, want int, out any) error {
	_, err := g.exchange(ctx, action, access, repository, method, path, in, want, out)
	return err
}

func (g GitLab) exchange(ctx context.Context, action, access, repository, method, path string, in any, want int, out any) (http.Header, error) {
	start := time.Now()
	status, header, err := g.send(ctx, method, path, in, want, out)
	ghlog.Log(ctx, start, ghlog.Entry{Action: action, Access: access, Repository: repository, Method: method, Path: path, Status: status, NoResponse: status == 0, Err: err})
	return header, err
}

func (g GitLab) send(ctx context.Context, method, path string, in any, want int, out any) (status int, header http.Header, err error) {
	base := g.BaseURL
	if base == "" {
		base = "https://gitlab.com"
	}
	var reader io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(base, "/")+"/api/v4"+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if g.Token != "" {
		req.Header.Set("PRIVATE-TOKEN", g.Token)
	}
	resp, err := gitlab.Do(g.HTTP, req)
	if errors.Is(err, gitlab.ErrRedirect) {
		return 0, nil, err
	}
	if err != nil {
		return 0, nil, errTransport
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != want {
		return status, nil, gitlabStatusError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil || len(data) > MaxResponse {
		return status, nil, &ResponseError{Status: status, Message: "unreadable or oversized response"}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return status, nil, &ResponseError{Status: status, Message: "invalid response"}
	}
	return status, resp.Header, nil
}

func gitlabStatusError(resp *http.Response) *ResponseError {
	var body struct {
		Message json.RawMessage `json:"message"`
		Error   string          `json:"error"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_ = json.Unmarshal(data, &body)
	text := fmt.Sprintf("GitLab answered %d", resp.StatusCode)
	if message := gitlabMessage(body.Message, body.Error); message != "" {
		text += ": " + message
	}
	text += gitlabRateLimitHints(resp)
	return &ResponseError{Status: resp.StatusCode, Message: text}
}

// gitlabMessage renders GitLab's error, whose "message" is a string for most
// failures and an object of per-field messages for a rejected change.
func gitlabMessage(message json.RawMessage, fallback string) string {
	if len(message) != 0 {
		var text string
		if err := json.Unmarshal(message, &text); err == nil {
			return errorText(text)
		}
		var fields map[string][]string
		if err := json.Unmarshal(message, &fields); err == nil {
			var parts []string
			for field, msgs := range fields {
				for _, m := range msgs {
					parts = append(parts, errorText(field+" "+m))
				}
			}
			if len(parts) != 0 {
				return strings.Join(parts, "; ")
			}
		}
	}
	return errorText(fallback)
}

func gitlabRateLimitHints(resp *http.Response) string {
	var text string
	if resp.Header.Get("RateLimit-Remaining") == "0" {
		text += "; the rate limit is exhausted"
		if reset, err := strconv.ParseInt(resp.Header.Get("RateLimit-Reset"), 10, 64); err == nil {
			text += " until " + time.Unix(reset, 0).UTC().Format(time.RFC3339)
		}
	}
	if after, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && after >= 0 {
		text += fmt.Sprintf("; GitLab asks to retry after %ds", after)
	}
	return text
}

var (
	_ Client             = GitLab{}
	_ CancellationClient = GitLab{}
	_ LandedClient       = GitLab{}
)
