package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
)

func failed(state string) bool {
	switch state {
	case "failure", "error", "timed_out", "action_required", "startup_failure", "cancelled":
		return true
	}
	return false
}

func (o Observer) pollPull(ctx context.Context, id state.OrderID, fact state.PullRequestFact) error {
	if o.GitHub == nil {
		return o.unavailable(ctx, id, fact, "GitHub observation capability unavailable")
	}
	if o.Acquire != nil {
		release, admitted := o.Acquire(fact.Project)
		if !admitted {
			return nil
		}
		defer release()
	}
	snapshot, err := o.GitHub.ObservePull(ctx, fact.Repository, fact.Number)
	if err != nil {
		if snapshot.Pull.Number == fact.Number && snapshot.Pull.HeadCommit != "" && snapshot.Pull.HeadCommit != fact.Head {
			fact.ObservedAt = o.now()
			fact.Head, fact.Branch = snapshot.Pull.HeadCommit, snapshot.Pull.Head
			fact.Details = nil
		}
		return o.unavailable(ctx, id, fact, "Remote observation failed; current CI and resolution need a fresh observation")
	}
	p := snapshot.Pull
	if p.Number != fact.Number || p.HeadCommit == "" || p.Head == "" || (p.State != "open" && p.State != "closed") {
		return o.unavailable(ctx, id, fact, "Remote PR identity or state is incomplete")
	}
	priorState := fact.State
	fact.Head, fact.Branch, fact.State = p.HeadCommit, p.Head, p.State
	if p.Merged {
		fact.State = "merged"
	}
	fact.ObservedAt = o.now()
	fact.Uncertainty = ""
	if !fact.Confirmed {
		fact.Uncertainty = "Suggested association; owner confirmation required"
	}
	checks := []pulls.Check{}
	for _, c := range snapshot.Checks {
		if c.Head == fact.Head {
			checks = append(checks, c)
		}
	}
	snapshot.Checks = checks
	fact.Details = &snapshot
	fact.Authorization = map[string]string{}
	viewer, _ := o.GitHub.Login(ctx)
	permissions := map[string]string{}
	for _, c := range snapshot.Comments {
		if c.Author == "" {
			continue
		}
		login := strings.ToLower(c.Author)
		permission, found := permissions[login]
		if !found {
			permission = "read"
			if viewer != "" && strings.EqualFold(viewer, c.Author) {
				permission = "owner"
			} else {
				write, err := o.GitHub.CanWrite(ctx, fact.Repository, c.Author)
				if err != nil {
					permission = "unknown"
				} else if write {
					permission = "write"
				}
			}
			permissions[login] = permission
		}
		fact.Authorization[c.ID] = permission
	}
	name, err := localstate.Name()
	if err != nil {
		return err
	}
	if _, err := o.append(ctx, id, factEvent(state.EventID(name), observed, fact)); err != nil {
		return err
	}
	for _, c := range snapshot.Comments {
		if c.ID == "" {
			continue
		}
		permission := fact.Authorization[c.ID]
		relevant := c.Head == "" || c.Head == fact.Head
		review := c.Kind == "review" || c.Kind == "review-comment"
		automatic := fact.Confirmed && relevant && c.State != "PENDING" && c.State != "DISMISSED" && (permission == "owner" || (permission == "write" && review))
		if err := o.emit(ctx, id, fact, c.ID, c.Head, fmt.Sprintf("%s by %s (%s): %s %s", c.Kind, c.Author, permission, c.State, c.Text), automatic); err != nil {
			return err
		}
	}
	if !fact.Confirmed {
		return nil
	}
	if fact.State == "open" {
		for _, c := range checks {
			if c.ID != "" && failed(c.State) {
				if err := o.emit(ctx, id, fact, c.ID, fact.Head, fmt.Sprintf("CI %s: %s %s", c.Name, c.State, c.URL), true); err != nil {
					return err
				}
			}
		}
		if snapshot.Conflicting != nil && *snapshot.Conflicting {
			if err := o.emit(ctx, id, fact, "conflict", fact.Head, "GitHub reports merge conflicts", true); err != nil {
				return err
			}
		}
	}
	if fact.State == "closed" || fact.State == "merged" || (fact.State != priorState && (priorState == "closed" || priorState == "merged")) {
		version := ""
		if snapshot.ClosedAt != nil {
			version = snapshot.ClosedAt.String()
		}
		if err := o.emit(ctx, id, fact, "resolution:"+fact.State+":"+version, fact.Head, "PR observed "+fact.State+"; the conversation remains available", true); err != nil {
			return err
		}
	}
	return nil
}

func (o Observer) unavailable(ctx context.Context, id state.OrderID, fact state.PullRequestFact, reason string) error {
	fact.Uncertainty = reason
	fact.Details = nil
	name, err := localstate.Name()
	if err != nil {
		return err
	}
	_, err = o.append(ctx, id, factEvent(state.EventID(name), observed, fact))
	return err
}
