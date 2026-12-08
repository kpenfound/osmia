// Package checks runs a project's Dagger checks on an exported commit and
// reads the check statuses a pull request's commit holds on GitHub.
package checks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	corejev "github.com/kpenfound/agentcore/jev"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/checkselect"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
)

// Dagger runs `dagger check` in a directory. A failing run is run once
// more; a run that passes its rerun is recorded as a flake and counts as a
// pass.
type Dagger struct {
	Bin string
	// Judge, when set, selects the checks a change can affect. Threshold
	// is the probability a check needs to be selected, and FallbackPicks
	// how many of the likeliest checks run when none reaches it; zero then
	// runs every check.
	Judge         *corejev.Judge
	Threshold     float64
	FallbackPicks int
}

const maxOutput = 4 << 20

// Engine starts the engine the Dagger CLI manages, if it is not running, and
// returns its address and its release. The address names the engine's
// container on the Docker endpoint of this process's environment.
func (d Dagger) Engine(ctx context.Context) (address, release string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code, err := d.command(ctx, "", &stdout, &stderr, "core", "version")
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	if err != nil {
		return "", "", fmt.Errorf("start the Dagger engine: %w", err)
	}
	release, _, _ = strings.Cut(strings.TrimSpace(stdout.String()), "+")
	if !strings.HasPrefix(release, "v") || strings.ContainsAny(release, " \n/") {
		return "", "", fmt.Errorf("dagger core version reported %q, not a release", release)
	}
	return "docker-container://dagger-engine-" + release, release, nil
}

func (d Dagger) command(ctx context.Context, dir string, stdout, stderr io.Writer, args ...string) (int, error) {
	bin := d.Bin
	if bin == "" {
		bin = "dagger"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, append(os.Environ(), "NO_COLOR=1"), stdout, stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// workspace makes dir a Dagger workspace. The CLI finds a workspace by its
// Git repository, and an exported commit has none.
func workspace(ctx context.Context, dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	if out, err := exec.CommandContext(ctx, "git", "init", "--quiet", "--template=", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("make %s a Dagger workspace: %s: %w", dir, strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (d Dagger) list(ctx context.Context, dir string, all bool, roots ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return checkselect.List(ctx, all, roots, func(ctx context.Context, stdout, stderr io.Writer, args ...string) (int, error) {
		return d.command(ctx, dir, stdout, stderr, args...)
	})
}

// prefilter narrows the listed checks in two stages before they are ranked.
// Breadth asks which top-level collections of checks the change can affect at
// all. Depth asks, for each collection kept, how finely its checks need to be
// told apart. A stage that cannot be asked, or whose answer cannot be used,
// leaves the links as the stage before it left them.
func (d Dagger) prefilter(ctx context.Context, dir string, links []string, state map[string]any, threshold float64) []string {
	roots, err := d.list(ctx, dir, false)
	if err != nil {
		return links
	}
	members := map[string][]string{}
	for _, root := range roots {
		if _, seen := members[root]; seen {
			continue
		}
		if members[root], err = d.list(ctx, dir, true, root); err != nil {
			return links
		}
	}
	plan, err := checkselect.BreadthScoped(roots, links, members)
	if err != nil || len(plan.Roots) == 0 {
		return links
	}
	breadth := d.Judge.Evaluate(ctx, checkselect.BreadthRequest(state, plan))
	if breadth.Outcome != corejev.Accepted || breadth.Response == nil {
		return links
	}
	kept, ok := checkselect.ApplyBreadth(*breadth.Response, plan, threshold)
	if !ok {
		return links
	}
	depthPlan := checkselect.Depth(kept)
	request := checkselect.DepthRequest(state, depthPlan)
	result := checkselect.Finest(depthPlan)
	if len(request.Questions) == 0 {
		result, _ = checkselect.ApplyDepth(systemone.Response{}, depthPlan)
		return result.Links
	}
	depth := d.Judge.Evaluate(ctx, request)
	if depth.Outcome == corejev.Accepted && depth.Response != nil {
		if applied, ok := checkselect.ApplyDepth(*depth.Response, depthPlan); ok {
			result = applied
		}
	}
	return result.Links
}

// selectChecks asks Jev which of the project's checks the diff can affect:
// breadth, then depth, then a ranking of what is left. It returns the links
// to run and a sentence that says what was selected. No links means every
// check: without Jev, when the ranking falls back, when the project's checks
// cannot be listed, when the change or the candidates do not fit a request,
// and when nothing was selected and no fallback picks are configured.
func (d Dagger) selectChecks(ctx context.Context, dir, diff string) ([]string, string) {
	if d.Judge == nil || diff == "" {
		return nil, ""
	}
	links, err := d.list(ctx, dir, true)
	state, ok := checkselect.State(diff)
	if err != nil || !ok || len(links) < 2 {
		return nil, ""
	}
	threshold := d.Threshold
	if threshold <= 0 {
		threshold = 0.5
	}
	filtered := d.prefilter(ctx, dir, links, state, threshold)
	candidates, ok := checkselect.Narrow(filtered, links, checkselect.MaxQuestions)
	if !ok || len(candidates) == 0 {
		return nil, ""
	}
	decision := d.Judge.Evaluate(ctx, checkselect.Request(state, candidates))
	if decision.Outcome != corejev.Accepted || decision.Response == nil {
		return nil, ""
	}
	selected := checkselect.Selected(*decision.Response, candidates, threshold)
	if len(selected) == 0 {
		selected = checkselect.FallbackPicks(*decision.Response, candidates, d.FallbackPicks)
	}
	if len(selected) == 0 {
		return nil, ""
	}
	covered, total := checkselect.Covered(selected, links), checkselect.Leaves(links)
	if covered >= total {
		return nil, ""
	}
	return selected, fmt.Sprintf("The service ran the %d of %d checks this change can affect.", covered, total)
}

func (d Dagger) runs(ctx context.Context, dir string, links []string) (bool, string, error) {
	var all strings.Builder
	for _, addresses := range checkselect.Invocations(links) {
		var out bytes.Buffer
		exit, err := d.command(ctx, dir, &out, &out, append([]string{"check", "--progress=report"}, addresses...)...)
		all.Write(out.Bytes())
		if err != nil {
			return false, all.String(), err
		}
		if exit != 0 {
			return false, all.String(), nil
		}
	}
	text := all.String()
	if len(text) > maxOutput {
		text = text[len(text)-maxOutput:]
	}
	return true, text, nil
}

// Run runs the project's checks on the exported commit in dir: the checks
// Jev selects for the diff when a Judge is set, and every check otherwise. A
// failing run is run once more; one that passes its rerun is recorded as a
// flake and counts as a pass.
func (d Dagger) Run(ctx context.Context, _ flow.ProjectData, dir, diff string) (flow.CheckResult, string, error) {
	if err := workspace(ctx, dir); err != nil {
		return flow.CheckResult{}, "", err
	}
	links, selection := d.selectChecks(ctx, dir, diff)
	passed, output, err := d.runs(ctx, dir, links)
	if err != nil {
		return flow.CheckResult{}, output, err
	}
	if passed {
		return flow.CheckResult{State: "passed", Selection: selection}, output, nil
	}
	again, second, err := d.runs(ctx, dir, links)
	if err != nil {
		return flow.CheckResult{}, output, err
	}
	if again {
		return flow.CheckResult{State: "passed", Flaky: []string{"dagger check"}, Selection: selection}, output + "\n\n--- rerun ---\n\n" + second, nil
	}
	return flow.CheckResult{State: "failed", Failed: []string{"dagger check"}, Selection: selection}, output, nil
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

// Measure calls a Hill Climb evaluator with `dagger call` in dir, passing the
// run value, and returns the string the function returned.
func (d Dagger) Measure(ctx context.Context, _ flow.ProjectData, dir, evaluator, run string) (string, error) {
	if err := workspace(ctx, dir); err != nil {
		return "", err
	}
	var out, errs bytes.Buffer
	exit, err := d.command(ctx, dir, &out, &errs, "call", "--progress=plain", evaluator, "--run="+run)
	if err == nil && exit != 0 {
		err = fmt.Errorf("exit status %d", exit)
	}
	if err != nil {
		text := errs.String()
		if len(text) > 2000 {
			text = text[len(text)-2000:]
		}
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(text))
	}
	return out.String(), nil
}
