// Package checks runs a project's Dagger checks on an exported commit and
// reads the check statuses a pull request's commit holds on GitHub.
package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
)

// Dagger runs `dagger check` in a directory. A failing run is run once
// more; a run that passes its rerun is recorded as a flake and counts as a
// pass.
type Dagger struct {
	Bin    string
	Engine config.Dagger
}

const maxOutput = 4 << 20

func (d Dagger) once(ctx context.Context, dir string) (passed bool, output string, err error) {
	bin := d.Bin
	if bin == "" {
		bin = "dagger"
	}
	cmd := exec.CommandContext(ctx, bin, "check", "--progress=report")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	if d.Engine.Engine != "" {
		cmd.Env = append(cmd.Env, "DAGGER_ENGINE="+d.Engine.Engine, "_EXPERIMENTAL_DAGGER_RUNNER_HOST="+d.Engine.Engine)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	text := out.String()
	if len(text) > maxOutput {
		text = text[len(text)-maxOutput:]
	}
	var exit *exec.ExitError
	switch {
	case runErr == nil:
		return true, text, nil
	case errors.As(runErr, &exit) && ctx.Err() == nil:
		return false, text, nil
	}
	return false, text, runErr
}

// Run runs the project's checks on the exported commit in dir.
func (d Dagger) Run(ctx context.Context, _ flow.ProjectData, dir string, _ []string) (flow.CheckResult, string, error) {
	passed, output, err := d.once(ctx, dir)
	if err != nil {
		return flow.CheckResult{}, output, err
	}
	if passed {
		return flow.CheckResult{State: "passed"}, output, nil
	}
	again, second, err := d.once(ctx, dir)
	if err != nil {
		return flow.CheckResult{}, output, err
	}
	if again {
		return flow.CheckResult{State: "passed", Flaky: []string{"dagger check"}}, output + "\n\n--- rerun ---\n\n" + second, nil
	}
	return flow.CheckResult{State: "failed", Failed: []string{"dagger check"}}, output, nil
}

// The status contexts Dagger Cloud posts on a commit: one when it loaded the
// project's checks and one for the run as a whole. Every other context is one
// check.
const (
	loadContext = "load"
	runContext  = "Run Dagger Checks"
)

// PullStatuses reads a commit's check result from its GitHub statuses.
type PullStatuses struct {
	Reader pulls.StatusReader
}

func failing(state string) bool { return state == "failure" || state == "error" }

// Statuses reports none while Dagger Cloud has posted nothing, pending while
// its run is not complete, and passed or failed once it is.
func (p PullStatuses) Statuses(ctx context.Context, repository, commit string) (flow.CheckResult, error) {
	read, err := p.Reader.CommitStatuses(ctx, repository, commit)
	if err != nil {
		return flow.CheckResult{}, err
	}
	load, loaded := read.Status(loadContext)
	if !loaded {
		return flow.CheckResult{State: "none"}, nil
	}
	if failing(load.State) {
		return flow.CheckResult{State: "failed", Failed: []string{loadContext}, URL: load.TargetURL}, nil
	}
	run, ran := read.Status(runContext)
	if !ran || (run.State != "success" && !failing(run.State)) {
		return flow.CheckResult{State: "pending"}, nil
	}
	result := flow.CheckResult{State: "passed", URL: run.TargetURL}
	for _, s := range read.Statuses {
		if s.Context != loadContext && s.Context != runContext && failing(s.State) {
			result.Failed = append(result.Failed, s.Context)
		}
	}
	sort.Strings(result.Failed)
	if failing(run.State) || len(result.Failed) != 0 {
		result.State = "failed"
	}
	return result, nil
}

// Measure runs a Hill Climb evaluator with `dagger call` in dir and reads the
// JSON object of metric names to numbers it prints.
func (d Dagger) Measure(ctx context.Context, _ flow.ProjectData, dir, evaluator string) (map[string]float64, error) {
	bin := d.Bin
	if bin == "" {
		bin = "dagger"
	}
	cmd := exec.CommandContext(ctx, bin, "call", "--progress=plain", evaluator)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	if d.Engine.Engine != "" {
		cmd.Env = append(cmd.Env, "DAGGER_ENGINE="+d.Engine.Engine, "_EXPERIMENTAL_DAGGER_RUNNER_HOST="+d.Engine.Engine)
	}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		text := errs.String()
		if len(text) > 2000 {
			text = text[len(text)-2000:]
		}
		return nil, fmt.Errorf("the evaluator %s failed: %w: %s", evaluator, err, text)
	}
	var metrics map[string]float64
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &metrics); err != nil {
		return nil, fmt.Errorf("the evaluator %s did not print a JSON object of metric names to numbers", evaluator)
	}
	return metrics, nil
}
