package flow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

const watchChecks = "watch-checks"

type checkWaitMode string

const (
	checksEnabled     checkWaitMode = "enabled"
	checksDisabled    checkWaitMode = "disabled"
	checksUnavailable checkWaitMode = "unavailable"
)

type watchInput struct {
	Commit string        `json:"commit"`
	Since  time.Time     `json:"since"`
	Mode   checkWaitMode `json:"watch_mode,omitempty"`
}

type watchResult struct {
	CheckResult
	Mode checkWaitMode `json:"watch_mode"`
}

func (f *Factory) checkWaitMode(r *store.Reader, projectID string) checkWaitMode {
	_, project, err := f.Project(r, projectID)
	if err != nil {
		return ""
	}
	if _, ok := f.Statuses[project.CI]; ok {
		return checksEnabled
	}
	return noStatusReader(project.CI)
}

func noStatusReader(ci string) checkWaitMode {
	if ci == NoCI {
		return checksDisabled
	}
	return checksUnavailable
}

func (f *Factory) startFinalChecks(tx *store.Tx, ws store.Subject, in watchInput) error {
	in.Mode = ""
	data, err := Workstream(ws)
	if err == nil && ws.State == string(machine.Assembled) && data.PullRequest != nil && data.PullRequest.Pushed == in.Commit && in.Commit != "" {
		in.Mode = f.checkWaitMode(tx.Reader(), ws.Project)
	}
	_, err = f.Start(tx, ws, watchChecks, in)
	return err
}

func (f *Factory) pollFinalChecks(ctx context.Context, op store.Operation) (any, error) {
	var in watchInput
	if err := json.Unmarshal(op.Input, &in); err != nil {
		return nil, err
	}
	_, _, _, project, err := f.workstreamContext(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	statuses, ok := f.Statuses[project.CI]
	if !ok {
		return watchResult{CheckResult{State: "none"}, noStatusReader(project.CI)}, nil
	}
	result, err := statuses.Statuses(ctx, project.Upstream, in.Commit)
	if err != nil {
		return nil, err
	}
	switch result.State {
	case "passed", "failed":
		return watchResult{result, checksEnabled}, nil
	case "pending":
		return nil, &Later{After: f.Config.Poll.PullRequest.D(), Why: "the pull request's checks are still running"}
	}
	waited := f.Now().Sub(in.Since)
	if grace := f.Config.Poll.ChecksGrace.D(); waited < grace {
		return nil, &Later{After: grace - waited, Why: "no check status has arrived yet"}
	}
	return watchResult{CheckResult{State: "none"}, checksEnabled}, nil
}

func finalChecksOutcome(result watchResult) string {
	switch result.State {
	case "passed", "failed":
		return result.State
	}
	switch result.Mode {
	case checksEnabled:
		return "missing"
	case checksDisabled, checksUnavailable:
		return string(result.Mode)
	default:
		return "unknown"
	}
}

func (f *Factory) recordFinalChecks(tx *store.Tx, op store.Operation, outcome string) error {
	var in watchInput
	if json.Unmarshal(op.Input, &in) != nil {
		in = watchInput{}
	}
	var mode checkWaitMode
	switch outcome {
	case "succeeded":
		var result watchResult
		outcome = "unknown"
		if json.Unmarshal(op.Result, &result) == nil {
			mode = result.Mode
			outcome = finalChecksOutcome(result)
		}
	case "failed":
		outcome = "poll-failed"
		mode = f.checkWaitMode(tx.Reader(), op.Project)
	case "superseded":
		mode = f.checkWaitMode(tx.Reader(), op.Project)
	}
	m := store.Timing{
		Kind: store.TimingFinalChecks, Project: op.Project, Workgroup: op.Workgroup,
		Workstream: op.Workstream, Subject: op.Subject, End: op.Ended, Coverage: store.TimingUnknown,
		Fields: map[string]string{"operation": op.ID, "round": op.ID, "commit": in.Commit, "outcome": outcome},
	}
	switch {
	case in.Mode == checksDisabled && mode == checksDisabled && op.Retry.IsZero():
		m.EventAt, m.End, m.Coverage = op.Ended, time.Time{}, store.TimingNotRun
	case in.Mode == checksEnabled && mode == checksEnabled && !op.Started.IsZero() && !op.Ended.Before(op.Started):
		m.Start, m.Coverage = op.Started, store.TimingComplete
	case in.Mode == checksEnabled && mode != checksEnabled:
		m.Start, m.End, m.Coverage = op.Started, time.Time{}, store.TimingPartial
	case in.Mode == checksEnabled || mode == checksEnabled:
		m.Coverage = store.TimingPartial
	}
	return tx.AppendTiming(m)
}
