// Package checks runs a project's Dagger checks on an exported commit and
// reads the check statuses a pull request's commit holds on GitHub.
package checks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	corejev "github.com/kpenfound/agentcore/jev"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/checkreport"
	"github.com/kpenfound/osmia/internal/checkselect"
	"github.com/kpenfound/osmia/internal/decide"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
)

// Provider is the name a project chooses Dagger's checks with, and CI the
// name it chooses Dagger Cloud's statuses with.
const (
	Provider = "dagger"
	CI       = "dagger-cloud"
)

// Dagger runs `dagger check` in an exported workspace.
type Dagger struct {
	Bin string
	// CloudToken authorizes a Cloud retry for a local infrastructure failure.
	CloudToken string
	// Judge, when set, selects checks for a change. Threshold
	// is the probability a check needs to be selected, and FallbackPicks
	// how many of the likeliest checks run when none reaches it; zero then
	// runs every check.
	Judge         *corejev.Judge
	LongContext   bool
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
	if len(args) > 0 && args[0] == "--engine=cloud" {
		cmd.Env = append(cmd.Env, "DAGGER_CLOUD_TOKEN="+d.CloudToken)
	}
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

func (d Dagger) list(ctx context.Context, dir string, descriptions checkselect.Descriptions, all bool, roots ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return descriptions.List(ctx, all, roots, func(ctx context.Context, stdout, stderr io.Writer, args ...string) (int, error) {
		return d.command(ctx, dir, stdout, stderr, args...)
	})
}

type selection struct {
	runner       Dagger
	state        map[string]any
	descriptions checkselect.Descriptions
	details      []string
}

func (s *selection) ask(ctx context.Context, stage string, request systemone.Request) (systemone.Response, error) {
	batches, dropped, err := checkselect.Batches(request, s.runner.Judge.Config().Model, s.runner.LongContext)
	if len(dropped) > 0 {
		s.details = append(s.details, fmt.Sprintf("To fit %s, omitted %s.", stage, strings.Join(dropped, ", ")))
	}
	if err != nil {
		return systemone.Response{}, err
	}
	result := systemone.Response{Answers: map[string]systemone.Answer{}}
	for _, batch := range batches {
		call := ctx
		if batch.Long {
			call = decide.LongContext(ctx)
		}
		decision := s.runner.Judge.Evaluate(call, batch.Request)
		if decision.Outcome != corejev.Accepted || decision.Response == nil {
			return systemone.Response{}, fmt.Errorf("request to Jev %s", decision.Reason)
		}
		maps.Copy(result.Answers, decision.Response.Answers)
	}
	return result, nil
}

func (s *selection) breadth(ctx context.Context, dir string, links []string) (checkselect.BreadthResult, error) {
	roots, err := s.runner.list(ctx, dir, s.descriptions, false)
	if err != nil || len(roots) == 0 {
		return checkselect.BreadthResult{}, errors.New("top-level listing failed or empty")
	}
	if len(roots) > checkselect.MaxQuestions {
		return checkselect.BreadthResult{}, fmt.Errorf("more than %d questions", checkselect.MaxQuestions)
	}
	members := map[string][]string{}
	for _, root := range roots {
		if members[root], err = s.runner.list(ctx, dir, s.descriptions, true, root); err != nil {
			return checkselect.BreadthResult{}, errors.New("scoped listing failed")
		}
	}
	plan, err := checkselect.BreadthScoped(roots, links, members)
	if err != nil {
		return checkselect.BreadthResult{}, err
	}
	response, err := s.ask(ctx, "breadth", checkselect.BreadthRequest(s.state, plan, s.descriptions))
	if err != nil {
		return checkselect.BreadthResult{}, err
	}
	kept, ok := checkselect.ApplyBreadth(response, plan, s.runner.Threshold)
	if !ok {
		return checkselect.BreadthResult{}, errors.New("unusable answer")
	}
	return kept, nil
}

func (s *selection) prefilter(ctx context.Context, dir string, links []string) []string {
	kept, err := s.breadth(ctx, dir, links)
	if err != nil {
		s.details = append(s.details, fmt.Sprintf("Breadth kept the full listing (%s).", err))
		return links
	}
	plan := checkselect.Depth(kept)
	response, err := s.ask(ctx, "depth", checkselect.DepthRequest(s.state, plan, s.descriptions))
	if err == nil {
		if applied, ok := checkselect.ApplyDepth(response, plan); ok {
			return applied.Links
		}
		err = errors.New("unusable answer")
	}
	s.details = append(s.details, fmt.Sprintf("Depth kept the finest links from breadth (%s).", err))
	return checkselect.Finest(plan).Links
}

type checkPlan struct {
	groups         []checkselect.Invocation
	listed         []string
	covered, total int
	details        string
}

func (d Dagger) selectChecks(ctx context.Context, dir string, input flow.CheckInput) checkPlan {
	s := selection{descriptions: checkselect.Descriptions{}}
	all := func(reason string) checkPlan {
		s.details = append(s.details, "The service ran every check because "+reason+".")
		return checkPlan{groups: []checkselect.Invocation{{}}, details: strings.Join(s.details, " ")}
	}
	if d.Judge == nil {
		return all("Jev is off")
	}
	if input.Diff == "" {
		return all("the diff is empty")
	}
	links, err := d.list(ctx, dir, s.descriptions, true)
	if err != nil {
		return all("the Dagger listing failed")
	}
	if len(links) < 2 {
		return all("Dagger listed fewer than two checks")
	}
	if d.Threshold <= 0 {
		d.Threshold = 0.5
	}
	s.runner, s.state = d, checkselect.State(input)
	filtered := s.prefilter(ctx, dir, links)
	candidates, ok := checkselect.Narrow(filtered, links, checkselect.MaxQuestions)
	if !ok {
		return all(fmt.Sprintf("ranking needs more than %d questions", checkselect.MaxQuestions))
	}
	if len(candidates) == 0 {
		return all("there were no candidates to rank")
	}
	response, err := s.ask(ctx, "ranking", checkselect.Request(s.state, candidates, s.descriptions))
	if err != nil {
		return all("ranking failed (" + err.Error() + ")")
	}
	if reason := checkselect.RankingAcceptance(response, candidates, d.Threshold, d.FallbackPicks); reason != "" {
		return all(reason)
	}
	selected := checkselect.Selected(response, candidates, d.Threshold)
	if len(selected) == 0 {
		selected = checkselect.FallbackPicks(response, candidates, d.FallbackPicks)
		s.details = append(s.details, "No check reached the threshold. The service used the highest ranked checks.")
	}
	covered, total := checkselect.Covered(selected, links), checkselect.Leaves(links)
	if covered >= total {
		return all("the selection included every check")
	}
	return checkPlan{
		groups: checkselect.InvocationGroups(selected), listed: links,
		covered: covered, total: total, details: strings.Join(s.details, " "),
	}
}

func (p checkPlan) result(reached int) flow.CheckResult {
	result := flow.CheckResult{SelectionDetails: p.details}
	if len(p.listed) == 0 {
		return result
	}
	var ran, skipped []string
	for i, group := range p.groups {
		if i < reached {
			ran = append(ran, group.Links...)
		} else {
			skipped = append(skipped, group.Links...)
		}
	}
	covered, scope := p.covered, "the checks"
	var remainder string
	if len(skipped) > 0 {
		covered = checkselect.Covered(ran, p.listed)
		scope = "some of the checks"
		remainder = fmt.Sprintf(" The service did not reach these selected links (%s).", strings.Join(skipped, ", "))
	}
	result.Selection = fmt.Sprintf("The service ran %s selected for this change (%d of %d listed checks, %s).%s", scope, covered, p.total, strings.Join(ran, ", "), remainder)
	return result
}

// Run verifies the exported commit, retrying a failed local run once. A
// Cloud retry replaces the local retry for the affected invocation.
func (d Dagger) Run(ctx context.Context, dir string, input flow.CheckInput) (flow.CheckResult, string, error) {
	if err := workspace(ctx, dir); err != nil {
		return flow.CheckResult{}, "", err
	}
	return d.runPlan(ctx, dir, input, d.selectChecks(ctx, dir, input))
}

func (d Dagger) runPlan(ctx context.Context, dir string, input flow.CheckInput, plan checkPlan) (flow.CheckResult, string, error) {
	var all bytes.Buffer
	var first, flake string
	var reached, restart int
	for i := 0; i < len(plan.groups); i++ {
		group := plan.groups[i]
		args := []string{"check", "--progress=report"}
		if group.Address != "" {
			args = append(args, group.Address)
		}
		start := all.Len()
		exit, err := d.command(ctx, dir, &all, &all, args...)
		if err != nil {
			return flow.CheckResult{}, "", err
		}
		if exit == 0 {
			continue
		}
		output := string(all.Bytes()[start:])
		if i >= reached {
			if reason := d.localFailure(ctx, input, group.Address, output); reason != "" {
				passed, report, err := d.retryCloud(ctx, dir, input, args, reason, output)
				if err != nil {
					return flow.CheckResult{}, "", err
				}
				if !passed {
					return plan.failed(i + 1), report, nil
				}
				all.Truncate(start)
				all.WriteString(report + "\n")
				plan.details = strings.TrimSpace(plan.details + " " + report)
				restart = i + 1
				continue
			}
		}
		if reached != 0 {
			return plan.failed(max(reached, i+1)), first, nil
		}
		first, flake, reached = all.String(), checkreport.Flake(output), i+1
		all.Reset()
		i = restart - 1
	}
	result := plan.result(len(plan.groups))
	result.State = "passed"
	if reached != 0 {
		result.Flaky = []string{"dagger check"}
		return result, flake, nil
	}
	return result, string(all.Bytes()[max(0, all.Len()-maxOutput):]), nil
}

func (p checkPlan) failed(reached int) flow.CheckResult {
	result := p.result(reached)
	result.State, result.Failed = "failed", []string{"dagger check"}
	return result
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
