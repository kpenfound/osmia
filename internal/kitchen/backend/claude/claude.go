// Package claude runs ordinary local Claude Code conversations in the kitchen environment.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
)

// Backend keeps native sessions in the shared home and observations outside order clones.
// Directory is a direct absolute bookkeeping directory retained across client restarts.
type Backend struct {
	Directory string
}

var _ kr.Backend = (*Backend)(nil)

// Name identifies the ordinary Claude CLI backend.
func (*Backend) Name() string { return "claude" }

// Start submits one ordinary user message to a new persistent native session.
func (b *Backend) Start(ctx context.Context, launch kr.Launch, observer kr.Observer) (kr.Submission, error) {
	return b.launch(ctx, launch, observer, false)
}

// Resume submits one message to the exact native session in the retained directory.
// It never starts a replacement conversation after a failed invocation.
func (b *Backend) Resume(ctx context.Context, launch kr.Launch, observer kr.Observer) (kr.Submission, error) {
	return b.launch(ctx, launch, observer, true)
}

type inputMessage struct {
	Type    string  `json:"type"`
	UUID    string  `json:"uuid"`
	Session string  `json:"session_id"`
	Parent  *string `json:"parent_tool_use_id"`
	Message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

type invocation struct {
	Input     inputMessage
	Directory string
	At        time.Time
	Process   *kr.Process
}

func (b *Backend) launch(ctx context.Context, launch kr.Launch, observer kr.Observer, resume bool) (kr.Submission, error) {
	noStart := func(err error, unavailable bool) (kr.Submission, error) {
		return kr.Submission{Acceptance: kr.NotStarted, Evidence: err.Error(), ResumeUnavailable: unavailable}, err
	}
	if launch.Environment == nil || observer == nil || !filepath.IsAbs(launch.Directory) {
		return noStart(errors.New("a Claude launch needs the prepared kitchen environment, observer and absolute working directory"), false)
	}
	if err := ctx.Err(); err != nil {
		return noStart(err, false)
	}
	session := launch.NativeSession
	if resume {
		if _, err := uuid.Parse(session); err != nil {
			return noStart(errors.New("native Claude session identity unavailable; reconcile retained sessions before choosing a replacement"), false)
		}
	} else {
		if session != "" {
			return noStart(errors.New("existing native session requires resume"), false)
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return noStart(err, false)
		}
		session = id.String()
	}
	args := []string{"--print", "--verbose", "--input-format", "stream-json", "--output-format", "stream-json", "--replay-user-messages", "--dangerously-skip-permissions"}
	if resume {
		args = append(args, "--resume", session)
	} else {
		args = append(args, "--session-id", session)
	}
	for _, repository := range launch.Repositories {
		args = append(args, "--add-dir", repository.Directory)
	}
	command, err := launch.Environment.BackendCommand(ctx, "claude", launch.Directory, args)
	if err != nil {
		return noStart(err, false)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	probe := launch.Environment.Command(probeCtx, command.Path, "--help")
	probe.Dir = launch.Directory
	help, probeErr := probe.Output()
	cancel()
	if probeErr != nil || len(help) > 65536 {
		return noStart(errors.New("cannot inspect Claude conversation interfaces; repair the installed CLI and rerun preparation"), false)
	}
	required := []string{"--print", "--verbose", "--input-format", "--output-format", "stream-json", "--replay-user-messages", "--session-id", "--dangerously-skip-permissions"}
	if resume && !strings.Contains(string(help), "--resume") {
		return noStart(errors.New("installed Claude CLI does not advertise native --resume; no task was submitted"), true)
	}
	if len(launch.Repositories) > 0 {
		required = append(required, "--add-dir")
	}
	for _, flag := range required {
		if !strings.Contains(string(help), flag) {
			return noStart(fmt.Errorf("required Claude conversation interface %s unavailable; install a compatible CLI and rerun preparation", flag), false)
		}
	}
	if err := ctx.Err(); err != nil {
		return noStart(err, false)
	}
	costFile, err := localstate.TryOpen(b.Directory, "claude-cost:"+session)
	if err != nil {
		return noStart(err, false)
	}
	var previous costLedger
	if err := costFile.Load(&previous); err != nil {
		costFile.Close()
		return noStart(errors.New("cannot read retained Claude accounting; inspect local bookkeeping before retrying"), false)
	}
	baseline := previous.Total
	if !resume {
		zero := 0.0
		baseline = &zero
	}
	if err := costFile.Save(costLedger{}); err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	id, err := uuid.NewRandom()
	if err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	input := inputMessage{Type: "user", UUID: id.String(), Session: session}
	input.Message.Role, input.Message.Content = "user", launch.Task
	in := invocation{Input: input, Directory: launch.Directory, At: time.Now().UTC()}
	inputFile, err := localstate.Open(b.Directory, "claude-input:"+input.UUID)
	if err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	err = inputFile.Save(in)
	inputFile.Close()
	if err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	payload, err := json.Marshal(input)
	if err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	stdin, err := os.CreateTemp(b.Directory, ".input-*")
	if err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	defer stdin.Close()
	defer os.Remove(stdin.Name())
	if _, err := stdin.Write(append(payload, '\n')); err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	if _, err := stdin.Seek(0, 0); err != nil {
		costFile.Close()
		return noStart(err, false)
	}
	command.Stdin = stdin
	child, submission, startErr := kr.StartProcess(command, b.Directory)
	if child == nil {
		costFile.Save(previous)
		costFile.Close()
		return submission, startErr
	}
	submission.NativeSession = session
	in.Process = &child.Process
	record, recordErr := localstate.Open(b.Directory, "claude-output:"+child.Process.Stdout)
	if recordErr == nil {
		recordErr = record.Save(in)
		record.Close()
	}
	startObservation := child.Started()
	startObservation.NativeSession = session
	observationErr := observer(startObservation)
	ready := make(chan response, 1)
	go b.follow(child, in, baseline, costFile, observer, ready)
	if err := errors.Join(startErr, recordErr, observationErr); err != nil {
		submission.Evidence = "Claude process exists but launch bookkeeping is incomplete; reconcile retained output before retrying"
		return submission, err
	}
	select {
	case answer := <-ready:
		return answer.submission, answer.err
	case <-ctx.Done():
		submission.Evidence = "stopped waiting for Claude submission evidence; the detached process may continue; reconcile before retrying"
		return submission, ctx.Err()
	}
}

// Stop signals only verified lead/helper incarnations and preserves sessions and apps.
// A successful signal is a request; process and helper cessation require reconciliation.
func (*Backend) Stop(ctx context.Context, request kr.StopRequest) (kr.StopResult, error) {
	if err := ctx.Err(); err != nil {
		return kr.StopResult{Stage: "uncertain", Evidence: "stop was not delivered"}, err
	}
	sent := false
	var failures []error
	for _, process := range request.Processes {
		if process.Kind != "lead" && process.Kind != "helper" {
			continue
		}
		switch kr.Inspect(process) {
		case kr.Gone, kr.Reused:
			continue
		case kr.Owned:
			_, err := kr.Interrupt(process)
			if err != nil {
				failures = append(failures, err)
			} else {
				sent = true
			}
		default:
			failures = append(failures, errors.New("recorded Claude process ownership cannot be inspected"))
		}
	}
	if len(failures) > 0 {
		return kr.StopResult{Stage: "uncertain", Evidence: "some process ownership or signal delivery is unresolved; inspect retained process records"}, errors.Join(failures...)
	}
	if sent {
		return kr.StopResult{Stage: "requested", Evidence: "SIGINT delivered to verified lead/helpers; confirm cessation separately; untracked helpers remain unknown"}, nil
	}
	return kr.StopResult{Stage: "uncertain", Evidence: "no live verified lead/helper was signalled; absence alone does not confirm resumable cessation or helper coverage"}, nil
}
