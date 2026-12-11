package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/workspace"
)

// Rerunner asks the check service to run a pull request's checks again.
type Rerunner interface {
	Rerun(ctx context.Context, project ProjectData, pullRequest int) error
}

// PausedSetting is the runtime setting that holds the factory's pause.
const PausedSetting = "paused"

// FlakeNotice records that a check failed once and passed its rerun, and
// asks the workstream's manager whether to open a workstream that fixes it.
// It does nothing on a project that has not turned flake fixes on.
func (f *Factory) FlakeNotice(tx *store.Tx, ws store.Subject, flaky []string, output string) error {
	if len(flaky) == 0 {
		return nil
	}
	_, project, err := f.Project(tx.Reader(), ws.Project)
	if err != nil || !project.FlakeFixes {
		return err
	}
	detail := fmt.Sprintf("These checks failed once and passed their rerun: %s.", strings.Join(flaky, ", "))
	if output != "" {
		detail += " The run's output is stored as " + output + "."
	}
	_, err = f.Core.Open(tx, core.Ask{Kind: machine.Flake, Subject: ws.ID, Asker: strings.Join(flaky, ","),
		Question: fmt.Sprintf("A check of %q flaked. Open a workstream to find and fix the cause?", ws.Name), Detail: detail})
	return err
}

func (f *Factory) registerEffects() {
	c := f.Core

	c.On(machine.RunRaiseBudget, func(tx *store.Tx, in core.Entered) error {
		if in.Subject.Kind != string(machine.Workstream) {
			return &core.Refused{Reason: "only a workstream's budget is raised from a decision"}
		}
		data, err := Workstream(in.Subject)
		if err != nil {
			return err
		}
		usd, hours := data.BudgetUSD, data.BudgetHours
		words := strings.Fields(in.Note)
		for _, word := range words {
			number, isHours := strings.CutSuffix(strings.ToLower(word), "h")
			value, err := strconv.ParseFloat(strings.TrimPrefix(number, "$"), 64)
			if err != nil || value <= 0 {
				return &core.Refused{Reason: "give the new budget as dollars, such as 40, or hours, such as 6h, or both, such as 40 6h"}
			}
			if isHours {
				hours = value
			} else {
				usd = value
			}
		}
		if len(words) == 0 {
			return &core.Refused{Reason: "give the new budget as dollars, such as 40, or hours, such as 6h, or both, such as 40 6h"}
		}
		spent := tx.Now().Sub(data.Started).Hours()
		switch {
		case usd > 0 && usd <= data.CostUSD:
			return &core.Refused{Reason: fmt.Sprintf("the workstream has already cost %.2f USD; give a budget above that", data.CostUSD)}
		case hours > 0 && !data.Started.IsZero() && hours <= spent:
			return &core.Refused{Reason: fmt.Sprintf("the workstream has already been building for %.1f hours; give a budget above that, such as %.0fh", spent, spent+2)}
		}
		_, _, err = f.saveWorkstream(tx, in.Subject.ID, func(d *WorkstreamData) { d.BudgetUSD, d.BudgetHours = usd, hours })
		return err
	})
	c.On(machine.RunRevise, func(tx *store.Tx, in core.Entered) error {
		if strings.TrimSpace(in.Note) == "" {
			return &core.Refused{Reason: "say what the revision is for: the work to add, and the findings it answers by their numbers"}
		}
		_, err := f.Revise(tx, in.Subject.ID, in.Note, false, in.Actor)
		return err
	})
	c.On(machine.RunPause, func(tx *store.Tx, in core.Entered) error {
		return tx.SetSetting(PausedSetting, "true")
	})

	c.On(machine.RunRerunChecks, func(tx *store.Tx, in core.Entered) error {
		if f.Rerun == nil {
			return &core.Refused{Reason: "this service cannot ask the project's CI for a rerun; keep waiting or pass the decision to the owner"}
		}
		_, err := f.Start(tx, in.Subject, "rerun-checks", nil)
		return err
	})
	f.Act("rerun-checks", func(ctx context.Context, op store.Operation) (any, error) {
		_, data, _, project, err := f.workstreamContext(ctx, op.Subject)
		if err != nil {
			return nil, err
		}
		if data.PullRequest == nil {
			return nil, errors.New("the workstream has no pull request")
		}
		return "asked", f.Rerun.Rerun(ctx, project, data.PullRequest.Number)
	}, func(tx *store.Tx, op store.Operation) error {
		ws, err := tx.Reader().Subject(op.Subject)
		if err != nil {
			return err
		}
		data, err := Workstream(ws)
		if err != nil || data.PullRequest == nil {
			return err
		}
		_, err = f.Start(tx, ws, "watch-checks", watchInput{Commit: data.PullRequest.Pushed, Since: tx.Now()})
		return err
	})

	c.Shaping(machine.Deliver, func(r *store.Reader, s store.Subject, ask *core.Ask) error {
		_, project, err := f.Project(r, s.Project)
		if err != nil {
			return err
		}
		first, err := f.mergeFirst(r, s.ID)
		if err != nil {
			return err
		}
		if project.Delivery != "jev" || project.Fork != "" || len(first) != 0 {
			ask.Omit = append(ask.Omit, "land")
		}
		if len(first) != 0 {
			ask.Detail = strings.TrimSpace(ask.Detail + "\n\nThis pull request must merge after " + strings.Join(first, " and ") + " has merged. It can be marked ready now, and its description will say so; it is for the owner to merge it in that order.")
		}
		return nil
	})
	c.On(machine.RunLand, func(tx *store.Tx, in core.Entered) error {
		_, project, err := f.Project(tx.Reader(), in.Subject.Project)
		if err != nil {
			return err
		}
		if project.Delivery != "jev" || project.Fork != "" {
			return &core.Refused{Reason: "this project does not land on its base branch; mark the pull request ready instead"}
		}
		for _, requirement := range []machine.Requirement{machine.ReviewCurrent, machine.EdgesSettled} {
			if ok, why, err := f.check(tx.Reader(), requirement, in.Subject); err != nil || !ok {
				if err == nil {
					err = &core.Refused{Reason: "it cannot land: " + why}
				}
				return err
			}
		}
		_, err = f.Start(tx, in.Subject, "land-delivery", nil)
		return err
	})
	f.Act("land-delivery", func(ctx context.Context, op store.Operation) (any, error) {
		_, data, projectID, project, err := f.workstreamContext(ctx, op.Subject)
		if err != nil {
			return nil, err
		}
		if data.PullRequest == nil {
			return nil, errors.New("the workstream has no pushed commit")
		}
		git := f.Git(projectID, project)
		remote, err := git.Remote(ctx, project.Upstream)
		if err != nil {
			return nil, err
		}
		result, err := git.FastForward(ctx, remote, data.PullRequest.Pushed, project.BaseBranch)
		if err != nil {
			return nil, err
		}
		if result.Outcome != workspace.FastForwardPushed {
			return nil, fmt.Errorf("the base branch moved, so the branch no longer fast-forwards onto it (%s)", result.Outcome)
		}
		return pullRequestResult{Outcome: "merged"}, nil
	}, func(tx *store.Tx, op store.Operation) error {
		ws, _, err := f.saveWorkstream(tx, op.Subject, func(d *WorkstreamData) { d.Outcome = "merged" })
		if err != nil {
			return err
		}
		_, err = f.Core.Transition(tx, ws.ID, machine.Gone, core.ServiceActor("delivery"), "landed on the base branch")
		return err
	})

	c.On(machine.RunOpenFlakeFix, func(tx *store.Tx, in core.Entered) error {
		d := in.Decision
		sum := sha256.Sum256([]byte(in.Subject.Project + "/" + d.Asker))
		brief := fmt.Sprintf("# Fix the flaky check %s\n\n%s\n\nFind the cause of the flakiness and fix it. The cause may be in the test, in another test, in a shared fixture, in production code or in the project's check setup. The work is done when the cause is addressed and the pull request says what the cause was and why the change addresses it.\n", d.Asker, d.Detail)
		if strings.TrimSpace(in.Note) != "" {
			brief += "\nThe manager's notes: " + in.Note + "\n"
		}
		_, _, err := f.HandIn(tx, HandIn{Key: "flake-" + hex.EncodeToString(sum[:8]), Projects: []string{in.Subject.Project}, Brief: brief, Title: "Fix the flaky check " + d.Asker})
		return err
	})
	c.On(machine.RunDeclineFlake, func(*store.Tx, core.Entered) error { return nil })
}

func (f *Factory) check(r *store.Reader, requirement machine.Requirement, s store.Subject) (bool, string, error) {
	fn := f.requirements[requirement]
	if fn == nil {
		return false, "", fmt.Errorf("requirement %s has no check", requirement)
	}
	return fn(r, s)
}

// Require registers a requirement's check with the core and keeps it for the
// spine's own use.
func (f *Factory) Require(requirement machine.Requirement, check core.Check) {
	f.requirements[requirement] = check
	f.Core.Require(requirement, check)
}
