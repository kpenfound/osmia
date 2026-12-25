// Package checks provides the builder engine address and reads push CI evidence.
package checks

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
)

// CI identifies Dagger Cloud commit statuses.
const CI = "dagger-cloud"

// Engine starts the engine the Dagger CLI manages, if it is not running, and
// returns its address and its release. The address names the engine's
// container on the Docker endpoint of this process's environment.
func Engine(ctx context.Context) (address, release string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "dagger", "core", "version")
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if err != nil && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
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

const (
	loadContext = "load"
	runContext  = "Run Dagger Checks"
)

// PullStatuses reads a commit's check result from its GitHub statuses.
type PullStatuses struct {
	TraceToken string
	Reader     pulls.StatusReader
}

// Host is GitHub, where Dagger Cloud posts its statuses.
func (PullStatuses) Host() string { return flow.GitHubHost }

func failing(state string) bool { return state == "failure" || state == "error" }

// Statuses reports none while Dagger Cloud has posted nothing on the upstream
// repository, pending while its run is not complete, and passed or failed once
// it is.
func (p PullStatuses) Statuses(ctx context.Context, pushed flow.PushedCommit) (flow.CheckResult, error) {
	read, err := p.Reader.CommitStatuses(ctx, pushed.Upstream, pushed.Commit)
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
