package recovery

import (
	"context"
	"errors"
	"fmt"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"os"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/home"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// Inspection combines local git, process incarnation and external PR evidence before any retry.
// Session may resolve an unknown acknowledgement from native CLI journals; its absence keeps uncertainty.
type Inspection struct {
	Environment  *home.Environment
	PullRequests func(context.Context, workspace.Clone, string) ([]state.PullRequestFact, error)
	Session      func(context.Context, kr.Record) (kr.Submission, kr.Phase, error)
}

// Inspect performs read-only inspection; it never resets, fetches into clones, pushes or opens PRs.
func (i Inspection) Inspect(ctx context.Context, record kr.Record) (Report, error) {
	if i.Environment == nil || i.PullRequests == nil {
		return Report{}, ErrHeld
	}
	if _, err := os.Stat(record.Workspace.Directory); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Report{}, ErrLocalUnavailable
		}
		return Report{}, fmt.Errorf("%w: local directory cannot be inspected", ErrHeld)
	}
	report := Report{At: time.Now().UTC(), Submission: record.Attempt.Submission, Phase: record.Phase}
	for _, clone := range record.Workspace.Clones {
		git := func(args ...string) (string, error) {
			cmd := i.Environment.Command(ctx, "git", args...)
			cmd.Dir = clone.Directory
			data, err := cmd.Output()
			return strings.TrimSpace(string(data)), err
		}
		head, err := git("rev-parse", "--verify", "HEAD")
		if err != nil {
			return Report{}, fmt.Errorf("%w: cannot inspect clone head", ErrHeld)
		}
		branch, err := git("symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil {
			return Report{}, fmt.Errorf("%w: clone branch requires inspection", ErrHeld)
		}
		status, err := git("status", "--porcelain")
		if err != nil {
			return Report{}, fmt.Errorf("%w: cannot inspect unpublished edits", ErrHeld)
		}
		remote, err := git("ls-remote", "--heads", "origin", "refs/heads/"+branch)
		if err != nil {
			return Report{}, fmt.Errorf("%w: remote push outcome unavailable", ErrHeld)
		}
		facts, err := i.PullRequests(ctx, clone, head)
		if err != nil {
			return Report{}, fmt.Errorf("%w: PR side effects unavailable", ErrHeld)
		}
		key, err := localstate.Name()
		if err != nil {
			return Report{}, err
		}
		remoteHead := "absent"
		if fields := strings.Fields(remote); len(fields) > 0 {
			remoteHead = fields[0]
		}
		text := fmt.Sprintf("Inspected existing branch %s at %s; remote head: %s; unpublished edits: %t. No request was replayed.", branch, head, remoteHead, status != "")
		report.SideEffects = append(report.SideEffects, state.Event{ID: state.EventID(key), At: report.At, Observation: &state.ExecutionObservation{
			Invocation: record.Attempt.ID, Conversation: record.Conversation, Kind: "side-effects-reconciled", Text: text,
			Source: state.Provenance{Source: "local-git-and-pr-inspection", ObservedAt: report.At},
		}})
		for n := range facts {
			fact := facts[n]
			key, err := localstate.Name()
			if err != nil {
				return Report{}, err
			}
			report.SideEffects = append(report.SideEffects, state.Event{ID: state.EventID(key), At: report.At, Observation: &state.ExecutionObservation{
				Conversation: record.Conversation, Kind: "recovered-pr-fact", PullRequest: &fact,
				Source: state.Provenance{Source: "external-pr-inspection", ObservedAt: report.At},
			}})
		}
	}
	if record.Attempt.ID == "" {
		report.Submission = kr.Submission{Acceptance: kr.NotStarted, Evidence: "Retained local directory has no pending backend invocation"}
		report.Phase = record.Phase
	} else if record.Attempt.Submission.Acceptance == kr.NotStarted {
		report.Submission, report.Phase = record.Attempt.Submission, record.Phase
	} else if i.Session != nil {
		submission, phase, err := i.Session(ctx, record)
		if err != nil {
			return Report{}, err
		}
		report.Submission, report.Phase = submission, phase
	}
	if i.Session == nil && report.Submission.Acceptance == kr.Unknown {
		report.Phase = kr.Uncertain
	}
	process := report.Submission.Process
	if process != nil {
		switch kr.Inspect(*process) {
		case kr.Uninspectable:
			report.Submission.Acceptance, report.Phase = kr.Unknown, kr.Uncertain
			report.Submission.Evidence = "Process incarnation cannot be inspected"
		case kr.Owned:
			report.Phase = kr.Running
		case kr.Gone, kr.Reused:
			if report.Phase == kr.Running {
				report.Phase = kr.Uncertain
			}
		}
	}
	if report.Submission.Acceptance == kr.Unknown && report.Phase != kr.Quiet {
		report.Phase = kr.Uncertain
	}
	report.At = time.Now().UTC()
	report.Evidence = "Inspected retained CLI submission, process incarnation, every clone and current remote branch/PR evidence"
	return report, nil
}
