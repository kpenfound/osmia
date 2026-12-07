// Package codex runs ordinary local Codex CLI conversations in the prepared kitchen environment.
package codex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
)

var sessionID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Backend implements local CLI execution with durable output outside the chef directory.
type Backend struct {
	OutputDirectory string
}

var _ kr.Backend = (*Backend)(nil)

// Name identifies the provider without authorizing fallback to another chef.
func (*Backend) Name() string { return "codex" }

// Start submits an ordinary prompt through stdin and observes the CLI's JSONL stream.
func (b *Backend) Start(ctx context.Context, launch kr.Launch, observer kr.Observer) (kr.Submission, error) {
	if launch.NativeSession != "" {
		return noStart("a native conversation already exists; use continuation", false)
	}
	return b.invoke(ctx, launch, observer, false)
}

// Resume selects an exact native UUID; it never uses name lookup, --last, fork or transcript replay.
func (b *Backend) Resume(ctx context.Context, launch kr.Launch, observer kr.Observer) (kr.Submission, error) {
	if !sessionID.MatchString(launch.NativeSession) {
		return noStart("native continuation requires the retained Codex thread UUID", true)
	}
	return b.invoke(ctx, launch, observer, true)
}

func noStart(reason string, unavailable bool) (kr.Submission, error) {
	return kr.Submission{Acceptance: kr.NotStarted, Evidence: reason, ResumeUnavailable: unavailable}, errors.New(reason)
}

func (b *Backend) invoke(ctx context.Context, launch kr.Launch, observer kr.Observer, resume bool) (kr.Submission, error) {
	if launch.Environment == nil || observer == nil || strings.TrimSpace(launch.Task) == "" || !filepath.IsAbs(launch.Directory) || !filepath.IsAbs(b.OutputDirectory) {
		return noStart("launch requires prepared environment, observer, input and absolute execution/output directories", false)
	}
	for _, dir := range []string{launch.Directory, launch.Environment.Home} {
		rel, err := filepath.Rel(dir, b.OutputDirectory)
		if err != nil || rel == "." || filepath.IsLocal(rel) {
			return noStart("durable CLI output must be outside the execution directory and shared home", false)
		}
	}
	out, err := probe(ctx, launch, "--version")
	if err != nil {
		return noStart("cannot inspect CLI compatibility; repair the CLI installation", false)
	}
	if v := strings.TrimSpace(out); v != "codex-cli 0.120.0" && v != "codex-cli 0.174.0" {
		return noStart("execution is unsupported for this CLI version; native UUID and shell environment behavior have not been established", resume)
	}
	helpArgs := []string{"exec"}
	if resume {
		helpArgs = append(helpArgs, "resume")
	}
	help, err := probe(ctx, launch, append(helpArgs, "--help")...)
	if err != nil {
		return noStart("cannot inspect the ordinary CLI execution interface; repair the CLI installation", false)
	}
	for _, flag := range []string{"--json", "--dangerously-bypass-approvals-and-sandbox", "--config", "--skip-git-repo-check"} {
		if !strings.Contains(help, flag) {
			return noStart("ordinary CLI execution interface lacks required controls", resume)
		}
	}
	args := []string{"exec"}
	if resume {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check")
	if resume {
		args = append(args, launch.NativeSession)
	}
	args = append(args, "-")
	cmd, err := launch.Environment.BackendCommand(ctx, "codex", launch.Directory, args)
	if err != nil {
		return noStart(err.Error(), false)
	}
	input := launch.Task
	if !resume {
		if len(launch.Repositories) != 0 {
			input += "\n\nRepositories:"
			for _, repo := range launch.Repositories {
				input += "\n" + repo.Directory
			}
		}
		if launch.NotesIndex != "" {
			input += "\n\nLocal notes index: " + launch.NotesIndex
		}
	}
	cmd.Stdin = strings.NewReader(input)
	if err := ctx.Err(); err != nil {
		return noStart("cancelled before process creation", false)
	}
	child, result, err := kr.StartProcess(cmd, b.OutputDirectory)
	if child == nil {
		return result, err
	}
	ready := make(chan kr.Submission, 1)
	go watch(child, launch.NativeSession, observer, ready)
	if err != nil {
		return result, err
	}
	select {
	case result := <-ready:
		return result, nil
	case <-ctx.Done():
		return kr.Submission{Acceptance: kr.Unknown, Evidence: "submission acknowledgement interrupted; process and native output require reconciliation", Process: &child.Process}, ctx.Err()
	}
}

func probe(ctx context.Context, launch kr.Launch, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd, err := launch.Environment.BackendCommand(ctx, "codex", launch.Directory, args)
	if err != nil {
		return "", err
	}
	var out boundedOutput
	cmd.Stdout = &out
	cmd.Stderr = &out
	err = cmd.Run()
	if out.overflow {
		return "", errors.New("CLI capability output exceeded the inspection limit")
	}
	return out.String(), err
}

type boundedOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 65536 - b.Len()
	if n > remaining {
		b.overflow = true
	}
	_, err := b.Buffer.Write(p[:min(n, remaining)])
	return n, err
}

// Stop signals only verified retained leads/helpers and preserves native session files.
// Confirmed cessation covers identified processes only; detached helpers require reconciliation.
func (*Backend) Stop(ctx context.Context, request kr.StopRequest) (kr.StopResult, error) {
	result := kr.StopResult{Stage: "confirmed", Evidence: "identified lead/helper processes are absent; detached helpers and apps are outside stop coverage"}
	found := false
	var failures []error
	for _, process := range request.Processes {
		if process.Kind != "lead" && process.Kind != "helper" {
			continue
		}
		found = true
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		switch kr.Inspect(process) {
		case kr.Gone, kr.Reused:
		case kr.Owned:
			sent, err := kr.Interrupt(process)
			if err != nil {
				failures = append(failures, err)
			} else {
				result = sent
			}
		default:
			failures = append(failures, fmt.Errorf("cannot verify retained %s process ownership", process.Kind))
		}
	}
	if !found || len(failures) != 0 {
		return kr.StopResult{Stage: "uncertain", Evidence: "stop coverage or process ownership is unresolved; retained native state requires reconciliation"}, errors.Join(failures...)
	}
	return result, nil
}

func processExit(err error) string {
	if err == nil {
		return ""
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Sprintf("Codex process exited with status %d; inspect retained local stderr", exit.ExitCode())
	}
	return "Codex process wait failed; inspect retained local output"
}
