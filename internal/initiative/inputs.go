package initiative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/traces"
	"github.com/kpenfound/osmia/internal/turns"
)

type observation struct {
	ID     string         `json:"id"`
	Input  string         `json:"input"`
	At     time.Time      `json:"at,omitzero"`
	Window *traces.Window `json:"window,omitempty"`
	Data   any            `json:"data"`
}

type query struct {
	traces.Window
	Mode      string
	Operation string
	State     string
	Text      string
	Number    int
	Since     time.Time
}

func readLimit(ctx context.Context) time.Duration {
	const limit = 30 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		return min(limit, time.Until(deadline)/2)
	}
	return limit
}

func (run *activation) input(name string) turns.Tool {
	tool := turns.Tool{Name: name}
	gitlab := run.project.Host == flow.GitLabHost
	switch name {
	case "telemetry":
		tool.Description = "Read spans from this project's mapped services, with RFC3339 start inclusive and end exclusive. " +
			"Mode errors returns up to 100 service/operation pairs by descending error count, with counts, first and last times and up to 10 distinct status messages each. " +
			"Mode latency returns up to 100 pairs by descending p95 with counts and p50, p95 and p99 durations in nanoseconds. Both modes date each aggregate by the full query window. " +
			"For samples, give the exact operation name to get its 20 newest spans across services with duration, status, IDs and span and resource attributes. The field 'at' is the span start. The response limit is 8 MiB."
		tool.Schema = json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string","enum":["errors","latency","samples"]},"operation":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"}},"required":["mode","start","end"]}`)
	case "issues":
		tool.Description = "Search upstream GitHub issues by state (open or closed) and optional text phrase. Returns up to 1,000 matches in GitHub search order with number, URL, title, author, state, labels and creation and update times. " +
			"Instead, give an issue number to read the issue with its body and a separate observation per comment. The field 'at' dates the issue opening or comment posting, not the latest edit. " +
			"Pull requests are excluded. A response over 4 MiB or 50 full pages of 100 comments makes the read unavailable."
		if gitlab {
			tool.Description = "Search upstream GitLab issues by state (open or closed) and optional text, which GitLab looks for in titles and descriptions. Returns the first 1,000 matches at most, newest created first, with number, URL, title, author, state, labels and creation and update times. " +
				"Instead, give an issue number to read the issue with its body and a separate observation per comment, oldest first. The field 'at' dates the issue opening or comment posting, not the latest edit. " +
				"Merge requests and GitLab's automatic system notes are excluded. A response over 4 MiB or 50 full pages of 100 notes, system notes included, makes the read unavailable."
		}
		tool.Schema = json.RawMessage(`{"type":"object","properties":{"state":{"type":"string","enum":["open","closed"]},"text":{"type":"string"},"number":{"type":"integer","minimum":1}}}`)
	case "reviews":
		tool.Description = "Read feedback on the 10 most recently updated upstream GitHub pull requests, including closed and merged ones. " +
			"Each observation includes the pull request and either a review (reviewer, state and text, at submission) or a comment (author, text, file and line, at creation). An outdated line uses the original number; zero means a file comment. " +
			"Pull requests without feedback produce no rows. A response over 8 MiB or 50 full pages of 100 reviews or comments of one kind on one pull request makes the read unavailable."
		if gitlab {
			tool.Description = "Read feedback on the 10 most recently updated upstream GitLab merge requests, including closed and merged ones. " +
				"Each observation includes the merge request, as pull with an empty head_repository because GitLab does not name it there, and either a review or a comment. " +
				"A review is one person's current verdict: the reviewer and GitLab's state, such as approved, requested_changes, reviewed or unapproved. Its body is empty because GitLab keeps no text with a verdict. " +
				"Reviewers who have not finished a review have none. GitLab gives a time only for a recorded approval, so any other verdict has no 'at' or submitted_at and cannot serve as evidence from after a merge. " +
				"A comment gives the author, text, file and line, at creation, and may be a reply in a thread. On a removed line, file and line are those before the change. A zero line with a file means a comment on the whole file or an image; an empty file means a comment on the merge request as a whole. " +
				"GitLab's automatic system notes are excluded, and merge requests without feedback produce no rows. A response over 8 MiB, more than 50 pages of 100 threads on one merge request or any failed request makes the read unavailable."
		}
		tool.Schema = noArgs
	case "flakes":
		tool.Description = "Read all recorded flaky checks for this project starting at or after since (RFC3339), oldest first. The field 'at' is the run start. Each row gives the workstream, unit, check selection (empty means all checks) and stored output. " +
			"New flakes contain up to 4 KiB of failure evidence from the failed invocation alone, empty if it was silent. Older records may include larger logs from both attempts. Citations include the output as stored."
		tool.Schema = json.RawMessage(`{"type":"object","properties":{"since":{"type":"string"}},"required":["since"]}`)
	}
	tool.Description += " Returns an array of observations with input, data, event time (at) or aggregate window, and an id to cite in propose.observations. The whole read has up to 30 seconds. An unavailable read returns the reason instead."
	tool.Call = func(ctx context.Context, raw json.RawMessage) (string, error) {
		var in query
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", refused("check the arguments and use RFC3339 times: " + err.Error())
		}
		limit := readLimit(ctx)
		bounded, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		observations, err := run.read(bounded, name, in)
		if err != nil && bounded.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("%s read timed out after %s", name, limit.Round(time.Millisecond))
		}
		var invalid *core.Refused
		if errors.As(err, &invalid) {
			return "", err
		}
		if err != nil {
			if failure := run.log(ctx, "unavailable", name, err.Error()); failure != nil {
				return "", failure
			}
			return name + " unavailable: " + err.Error(), nil
		}
		if observations == nil {
			observations = []observation{}
		}
		for index := range observations {
			item := &observations[index]
			item.Input, item.ID = name, core.NewID("obs")
		}
		text, err := json.Marshal(observations)
		if err != nil {
			return "", err
		}
		summary := fmt.Sprintf("%s %sreturned %d observations", name, modeLabel(name, in), len(observations))
		if err := run.log(ctx, "input", name, summary); err != nil {
			return "", err
		}
		for _, item := range observations {
			run.observations[item.ID] = item
		}
		return string(text), nil
	}
	return tool
}

func modeLabel(name string, in query) string {
	switch name {
	case "telemetry":
		return in.Mode + " "
	case "issues":
		if in.Number != 0 {
			return fmt.Sprintf("#%d ", in.Number)
		}
		return in.State + " search "
	}
	return ""
}

func (run *activation) log(ctx context.Context, kind, input, summary string) error {
	return run.factory.Store.Update(ctx, func(tx *store.Tx) error {
		if err := run.check(tx); err != nil {
			return err
		}
		return (event{Event: kind, Input: input}).record(tx, run.turn, summary)
	})
}

func (run *activation) read(ctx context.Context, name string, in query) ([]observation, error) {
	if name == "telemetry" {
		if err := run.factory.Store.View(ctx, func(reader *store.Reader) (err error) {
			_, run.project, err = run.factory.Project(reader, run.turn.Project)
			return err
		}); err != nil {
			return nil, err
		}
	}
	if why := run.unavailable(name, run.project); why != "" {
		return nil, errors.New(why)
	}
	var out []observation
	switch name {
	case "flakes":
		var runs []store.Flake
		err := run.factory.Store.View(ctx, func(reader *store.Reader) (err error) { runs, err = reader.Flakes(run.turn.Project, in.Since); return })
		if err != nil {
			return nil, err
		}
		for _, flake := range runs {
			out = append(out, observation{At: flake.At, Data: flake})
		}
	case "telemetry":
		observations, err := run.telemetry(ctx, in)
		if errors.Is(err, traces.ErrWindowRange) {
			return nil, refused(err.Error())
		}
		return observations, err
	case "issues":
		return run.issue(ctx, in)
	case "reviews":
		reader, _ := run.reviews(run.project)
		pulls, err := reader.RecentReviews(ctx, run.project.Upstream)
		if err != nil {
			return nil, err
		}
		for _, pull := range pulls {
			for _, review := range pull.Reviews {
				out = append(out, observation{At: review.SubmittedAt, Data: map[string]any{"pull": pull.PullRequest, "review": review}})
			}
			for _, comment := range pull.Comments {
				out = append(out, observation{At: comment.CreatedAt, Data: map[string]any{"pull": pull.PullRequest, "comment": comment}})
			}
		}
	}
	return out, nil
}

func (run *activation) issue(ctx context.Context, in query) ([]observation, error) {
	client, ok := run.factory.IssuesOf(run.project)
	if !ok {
		return nil, errors.New("issues need a service credential")
	}
	var out []observation
	if in.Number == 0 {
		if in.State != "open" && in.State != "closed" {
			return nil, refused("search by open or closed state, or give an issue number")
		}
		matches, err := client.Search(ctx, run.project.Upstream, in.Text, in.State)
		if err != nil {
			return nil, err
		}
		for _, match := range matches {
			out = append(out, observation{At: match.CreatedAt, Data: match})
		}
		return out, nil
	}
	// A GitLab project path may nest groups: Owner takes the first segment and
	// Repo the rest, so Owner+"/"+Repo is the full namespaced path.
	owner, repo, _ := strings.Cut(run.project.Upstream, "/")
	ref := issues.Ref{Owner: owner, Repo: repo, Number: in.Number}
	// A GitLab client carries the configured GitLab base; use it as the Ref host
	// so the canonical issue URL points at that instance, not github.com. GitHub
	// clients do not expose a host, leaving github.com as the default shape.
	if hosted, ok := client.(issues.Hosted); ok {
		ref.Host = hosted.IssueHost()
	}
	report, err := client.Read(ctx, ref)
	if err != nil {
		return nil, err
	}
	out = append(out, observation{At: report.CreatedAt, Data: map[string]any{"issue": report.Summary, "body": report.Body}})
	for _, comment := range report.Comments {
		out = append(out, observation{At: comment.CreatedAt, Data: map[string]any{"issue": report.URL, "number": report.Number, "comment": comment}})
	}
	return out, nil
}

func aggregate[Row any](result traces.Result[Row], err error) ([]observation, error) {
	if err != nil {
		return nil, err
	}
	out := make([]observation, len(result.Rows))
	for index, row := range result.Rows {
		out[index] = observation{Window: &result.Window, Data: row}
	}
	return out, nil
}

func (run *activation) telemetry(ctx context.Context, in query) ([]observation, error) {
	services := run.project.TelemetryServices
	switch in.Mode {
	case "errors":
		return aggregate(run.traces.Errors(ctx, services, in.Window))
	case "latency":
		return aggregate(run.traces.Latency(ctx, services, in.Window))
	case "samples":
		result, err := run.traces.Samples(ctx, services, in.Window, in.Operation)
		if err != nil {
			return nil, err
		}
		out := make([]observation, len(result.Rows))
		for index, span := range result.Rows {
			out[index] = observation{At: span.Time, Data: span}
		}
		return out, nil
	default:
		return nil, refused("choose errors, latency or samples")
	}
}
