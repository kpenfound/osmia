package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

type publishResult struct {
	PullRequest PullRequest `json:"pull_request"`
	Head        string      `json:"head"`
	// Conflicts are the files in which the feature branch conflicts with
	// upstream. A publish that finds any pushes nothing.
	Conflicts []string `json:"conflicts,omitempty"`
}

type watchInput struct {
	Commit string    `json:"commit"`
	Since  time.Time `json:"since"`
}

type pullRequestResult struct {
	Outcome string `json:"outcome"`
}

type finalReport struct {
	Integration string    `json:"integration,omitempty"`
	Summary     string    `json:"summary"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	Findings    []Finding `json:"findings,omitempty"`
}

func recapFinal(turn store.Turn) (string, error) {
	if turn.Outcome != "reviewed" {
		return "", nil
	}
	var report finalReport
	if err := json.Unmarshal(turn.Report, &report); err != nil {
		return "", err
	}
	return fmt.Sprintf("Final review %s: %s\n%s", strings.TrimPrefix(turn.Cause, "review-"), report.Summary, renderFindings(report.Findings)), nil
}

func finalThread(workstream string) string { return workstream + "/final" }

func reviewCause(number int) string { return fmt.Sprintf("review-%d", number) }

const managedRounds = 2

func (f *Factory) workstreamContext(ctx context.Context, id string) (ws store.Subject, data WorkstreamData, projectID string, project ProjectData, err error) {
	err = f.Store.View(ctx, func(r *store.Reader) (err error) {
		if ws, err = r.Subject(id); err != nil {
			return err
		}
		if data, err = Workstream(ws); err != nil {
			return err
		}
		projectID = ws.Project
		_, project, err = f.Project(r, ws.Project)
		return err
	})
	return
}

func headRepository(p ProjectData) string {
	if p.Fork != "" {
		return p.Fork
	}
	return p.Upstream
}

func (s BuildSummary) withNotice(body string) string {
	if s.Notice != "" {
		return body + "\n\n" + s.Notice
	}
	return body
}

func (pr *PullRequest) describe(title, body string, summary BuildSummary) {
	if summary.Results != "" {
		body += "\n\n---\n\n" + strings.TrimSpace(summary.Results)
	}
	pr.Title = strings.TrimSpace(title)
	pr.Body = summary.withNotice(body)
	pr.Described = true
}

func (f *Factory) withMergeOrder(ctx context.Context, workstream, body string) (string, error) {
	err := f.Store.View(ctx, func(r *store.Reader) error {
		first, err := f.mergeFirst(r, workstream)
		if err != nil {
			return err
		}
		if len(first) != 0 {
			body = "> Merge this after " + strings.Join(first, " and ") + " has merged.\n\n" + body
		}
		return nil
	})
	return body, err
}

func (f *Factory) pullRequestText(ctx context.Context, ws store.Subject, data WorkstreamData, commits int) (title, body string, err error) {
	if pr := data.PullRequest; pr != nil && pr.Described {
		return pr.Title, pr.Body, nil
	}
	title = ws.Name
	err = f.Store.View(ctx, func(r *store.Reader) error {
		kind, err := f.KindOf(ws)
		if err != nil {
			return err
		}
		summary, err := kind.Summary(r, ws)
		if err != nil {
			return err
		}
		body = summary.Results
		if body == "" {
			body = fmt.Sprintf("This branch contains %d %s for %q.", commits, plural(commits, "commit", "commits"), title)
		}
		body = summary.withNotice(body)
		return nil
	})
	return
}

func (f *Factory) publish(ctx context.Context, op store.Operation) (any, error) {
	ws, data, projectID, project, err := f.workstreamContext(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	if data.Seal == nil || data.Branch == "" {
		return nil, errors.New("the workstream has no sealed feature branch")
	}
	client := f.PullsOf(project)
	if client == nil || !pulls.Credentialed(client) {
		return nil, &Later{After: f.Config.Poll.PullRequest.D(), Why: "no repository-host token is set, so nothing is pushed"}
	}
	git := f.Git(projectID, project)
	ctx = workspace.WithOperation(ctx, op.ID)
	w, found, err := git.Workspace(ctx, ws.ID)
	if err != nil {
		return nil, fmt.Errorf("find the feature workspace: %w", err)
	}
	if !found || w.Branch != data.Branch {
		return nil, fmt.Errorf("missing feature workspace %s on branch %s", ws.ID, data.Branch)
	}
	head, found, err := git.Branch(ctx, data.Branch)
	if err != nil {
		return nil, fmt.Errorf("read the feature branch %s: %w", data.Branch, err)
	}
	if !found {
		return nil, fmt.Errorf("missing feature branch %s", data.Branch)
	}
	onto, err := f.upstreamBase(ctx, git, project)
	if err != nil {
		return nil, err
	}
	rebased, conflicts, err := git.Replay(ctx, head, onto, f.Now())
	if err != nil {
		return nil, err
	}
	if len(conflicts) != 0 {
		return publishResult{Conflicts: conflicts}, nil
	}
	if err := git.Keep(ctx, rebased); err != nil {
		return nil, err
	}
	if rebased != head {
		if err := git.Move(ctx, w, head, rebased); err != nil {
			return nil, err
		}
	}
	messages, err := git.DeliveryMessages(ctx, onto, rebased)
	if err != nil {
		return nil, err
	}
	signed, err := f.Sign(ctx, git, op.ID, onto, rebased, messages)
	if err != nil {
		return nil, fmt.Errorf("sign the branch: %w", err)
	}
	repository := headRepository(project)
	remote, err := git.Remote(ctx, repository)
	if err != nil {
		return nil, err
	}
	current, _, err := git.RemoteBranch(ctx, remote, data.Branch)
	if err != nil {
		return nil, err
	}
	if current != signed {
		if err := git.Push(ctx, remote, signed, data.Branch, current); err != nil {
			return nil, fmt.Errorf("push %s: %w", data.Branch, err)
		}
	}
	title, body, err := f.pullRequestText(ctx, ws, data, len(messages))
	if err != nil {
		return nil, err
	}
	found2, err := client.Find(ctx, project.Upstream, repository, data.Branch)
	if err != nil {
		return nil, err
	}
	var pr pulls.PullRequest
	for _, candidate := range found2 {
		if candidate.State == "open" {
			pr = candidate
		}
	}
	if pr.Number == 0 {
		for _, candidate := range found2 {
			if candidate.Merged || candidate.State == "closed" {
				return nil, fmt.Errorf("pull request %d of this branch is already %s", candidate.Number, candidate.State)
			}
		}
		draft, err := f.withMergeOrder(ctx, ws.ID, body)
		if err != nil {
			return nil, err
		}
		if pr, err = client.Create(ctx, project.Upstream, pulls.New{HeadRepository: repository, Head: data.Branch, Base: project.BaseBranch, Title: title, Body: draft, Draft: true}); err != nil {
			return nil, fmt.Errorf("open the draft pull request: %w", err)
		}
	}
	ready := data.PullRequest != nil && data.PullRequest.Ready
	described := data.PullRequest != nil && data.PullRequest.Described
	return publishResult{Head: rebased, PullRequest: PullRequest{Number: pr.Number, URL: pr.URL, Pushed: signed, Reviewed: rebased, Base: onto, Ready: ready, Title: title, Body: body, Described: described}}, nil
}

func (f *Factory) watching(r *store.Reader, ws store.Subject, action string) (bool, error) {
	operations, err := r.ActiveOperationsIn(ws.ID)
	if err != nil {
		return false, err
	}
	for _, op := range operations {
		if op.Action == action && op.Subject == ws.ID {
			return true, nil
		}
	}
	return false, nil
}

func (f *Factory) queueFinalReview(tx *store.Tx, ws store.Subject, checks *CheckResult, unchecked bool, note string) error {
	current, err := Workstream(ws)
	if err != nil {
		return err
	}
	if current.Direct {
		return f.directReview(tx, ws, checks, unchecked)
	}
	ws, data, err := f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) {
		d.Review = &FinalReview{Number: d.Reviews + 1, Commit: d.PullRequest.Reviewed, Checks: checks, Unchecked: unchecked}
	})
	if err != nil {
		return err
	}
	_, err = f.Queue(tx, ws, "review-final", "reviewer", finalThread(ws.ID), note, reviewCause(data.Review.Number))
	return err
}

func (d *WorkstreamData) recordDirect(review FinalReview, commit string, checks *CheckResult, unchecked bool) {
	review.Commit, review.Checks, review.Unchecked = commit, checks, unchecked
	d.Reviews, d.Review = review.Number, &review
}

func (f *Factory) directReview(tx *store.Tx, ws store.Subject, checks *CheckResult, unchecked bool) error {
	kind, err := f.KindOf(ws)
	if err != nil {
		return err
	}
	review, err := kind.Reviewed(tx.Reader(), ws)
	if err != nil {
		return err
	}
	if review.Candidate == "" {
		return errors.New("the direct workstream has no landed candidate")
	}
	landed, err := kind.Summary(tx.Reader(), ws)
	if err != nil {
		return err
	}
	ws, _, err = f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) {
		d.DeliveryRounds++
		d.recordDirect(review.FinalReview, d.PullRequest.Reviewed, checks, unchecked)
		if strings.TrimSpace(review.Title) != "" && strings.TrimSpace(review.Body) != "" {
			d.PullRequest.describe(review.Title, review.Body, landed)
		}
	})
	if err != nil {
		return err
	}
	_, err = f.Start(tx, ws, "describe-pull-request", nil)
	return err
}

func (data *WorkstreamData) restoreDirectApproval(r *store.Reader, ws store.Subject, kind Kind) (bool, error) {
	old := data.Review
	rounds := data.Reviews
	if old.recorded() {
		rounds = max(rounds, old.Number)
	}
	branches := 0
	if !data.Direct {
		plan, err := r.Document(ws.ID, kind.PlanPath(), 1)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if plan.Author != "service" {
			return false, nil
		}
		thread, err := r.Thread(finalThread(ws.ID))
		if err != nil {
			return false, err
		}
		for _, turn := range thread {
			if turn.State == store.TurnDone && turn.Outcome == "reviewed" {
				branches++
			}
		}
		if branches >= rounds {
			return false, nil
		}
	}
	review, err := kind.Reviewed(r, ws)
	if err != nil {
		return false, err
	}
	data.DeliveryRounds = rounds
	if branches == 0 && old.recorded() {
		data.UnattributedReview = old
		data.recordDirect(review.FinalReview, old.Commit, old.Checks, old.Unchecked)
	} else {
		data.Reviews = branches + review.Number
		old.Number = data.Reviews
		if !old.recorded() {
			old.Number++
		}
	}
	return true, nil
}

func (f *Factory) checksMissingDetail(direct bool) string {
	choices := "You can keep waiting or request a rerun."
	if f.Rerun == nil {
		choices = "You can keep waiting. This service cannot request a rerun."
	}
	next := "start final review"
	if direct {
		next = "reuse the landed candidate's approval"
	}
	return choices + " Only the owner can continue without results. Continuing will " + next + "."
}

// RefreshDeliveryDecisions updates open delivery choices and ties direct approvals
// to the landed unit's evidence while retaining the original record and commit pin.
func (f *Factory) RefreshDeliveryDecisions(tx *store.Tx) error {
	workstreams, err := tx.Reader().ByKind(string(machine.Workstream))
	if err != nil {
		return err
	}
	for _, ws := range workstreams {
		data, err := Workstream(ws)
		if err != nil {
			return err
		}
		old := data.Review
		if old == nil || data.DeliveryRounds != 0 || old.Approval != "" {
			continue
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return err
		}
		restored, err := data.restoreDirectApproval(tx.Reader(), ws, kind)
		if err != nil {
			return err
		}
		if !restored {
			continue
		}
		if _, err := tx.SetData(ws, data); err != nil {
			return err
		}
		if !data.Review.recorded() {
			continue
		}
		open, err := tx.Reader().OpenDecisionsOn(ws.ID)
		if err != nil {
			return err
		}
		for _, d := range open {
			if d.Kind != string(machine.FinalOutcome) && d.Kind != string(machine.Deliver) {
				continue
			}
			ask := finalOutcome(ws, data)
			d.Question, d.Detail = ask.Question, ask.Detail
			if err := tx.SaveDecision(d); err != nil {
				return err
			}
		}
	}
	return f.refreshDeliveryWording(tx)
}

func (f *Factory) refreshDeliveryWording(tx *store.Tx) error {
	open, err := tx.Reader().OpenDecisions()
	if err != nil {
		return err
	}
	for _, d := range open {
		if d.Subject != d.Workstream {
			continue
		}
		ws, err := tx.Reader().Subject(d.Subject)
		if err != nil {
			return err
		}
		changed := false
		if d.Kind == string(machine.ChecksMissing) {
			data, err := Workstream(ws)
			if err != nil {
				return err
			}
			detail := f.checksMissingDetail(data.Direct)
			changed = d.Detail != detail
			d.Detail = detail
		}
		label := f.Core.Table.MoveLabel(machine.Workstream, machine.State(ws.State), machine.Assembled)
		for i, o := range d.Options {
			republish := d.Kind == string(machine.FinalOutcome) && o.Name == "review"
			if (republish || o.Move == string(machine.Assembled)) && o.Label != label {
				d.Options[i].Label = label
				changed = true
			}
		}
		if changed {
			if err := tx.SaveDecision(d); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderChecks(c *CheckResult, unchecked bool) string {
	switch {
	case unchecked:
		return "No check results exist for this commit. The owner chose to continue without them."
	case c == nil:
		return ""
	case c.State == "none":
		return "This project names no CI, so nothing checked the pushed commit."
	case c.State == "passed":
		out := "The pull request's checks passed on the pushed commit."
		if len(c.Flaky) != 0 {
			out += " These failed once and passed their rerun: " + strings.Join(c.Flaky, ", ") + "."
		}
		return out
	default:
		return fmt.Sprintf("The pull request's checks are %s on the pushed commit. Failed: %s. %s", c.State, strings.Join(c.Failed, ", "), c.URL)
	}
}

func renderFindings(findings []Finding) string {
	var b strings.Builder
	for i, finding := range findings {
		level := "advisory"
		if finding.Blocking {
			level = "blocking"
		}
		fmt.Fprintf(&b, "%d. (%s) %s", i+1, level, finding.What)
		if len(finding.Criteria) != 0 {
			numbers := make([]string, len(finding.Criteria))
			for n, criterion := range finding.Criteria {
				numbers[n] = strconv.Itoa(criterion)
			}
			fmt.Fprintf(&b, " It concerns %s %s of the spec.", plural(len(numbers), "criterion", "criteria"), strings.Join(numbers, ", "))
		}
		if finding.Where != "" {
			fmt.Fprintf(&b, " In %s.", finding.Where)
		}
		fmt.Fprintf(&b, " Asked: %s\n", finding.Action)
	}
	return b.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (review *FinalReview) recorded() bool {
	return review != nil && (review.Approval != "" || review.Summary != "")
}

func (review *FinalReview) approvalText() string {
	switch review.Approval {
	case Satisfactory:
		return "The reviewer found the landed candidate satisfactory."
	case ReviewLimit:
		n := len(review.Findings)
		return fmt.Sprintf("The landed candidate reached the review limit. Its review left %d %s open.", n, plural(n, "finding", "findings"))
	case OwnerOverFindings:
		return "The owner approved the landed candidate over the reviewer's open findings."
	case OwnerWithoutReview:
		return "The owner approved the landed candidate without a review."
	case FindingsRecorded:
		return "The reviewer reported findings on the landed candidate. The record does not say how it was approved."
	default:
		return "The record does not establish how the landed candidate was approved or whether it was reviewed."
	}
}

func renderReview(review *FinalReview) string {
	if !review.recorded() {
		return ""
	}
	if review.Approval != "" {
		return review.approvalText() + "\n\n" + review.detail()
	}
	return fmt.Sprintf("Final review %d, of commit %s.\n", review.Number, review.Commit) + review.detail()
}

func (review *FinalReview) detail() string {
	var out string
	if review.Approval != "" {
		out = fmt.Sprintf("Recorded branch commit %s.\n", review.Commit)
		if review.Candidate != "" {
			out += "Landed candidate " + review.Candidate + ".\n"
		}
	}
	if review.Summary != "" {
		out += "\n" + review.Summary + "\n"
	}
	if len(review.Peers) > 0 {
		peers, _ := json.Marshal(review.Peers)
		out += fmt.Sprintf("\nSibling snapshots supplied for review at %s: %s\nIntegration: %s\n", review.Commit, peers, firstNonEmpty(review.Integration, "No integrated verification reported."))
	}
	if len(review.Findings) != 0 {
		out += "\nFindings:\n\n" + renderFindings(review.Findings)
	} else if review.Approval == "" {
		out += "\nIt has no findings.\n"
	}
	if checks := renderChecks(review.Checks, review.Unchecked); checks != "" {
		out += "\n" + checks + "\n"
	}
	return out
}

func finalOutcome(ws store.Subject, data WorkstreamData) core.Ask {
	review := data.Review
	ask := core.Ask{Kind: machine.FinalOutcome, Subject: ws.ID, Owner: max(data.DeliveryRounds, review.Number) > managedRounds}
	if review.Approval != "" {
		ask.Question = fmt.Sprintf("%q is built. %s Deliver it?", ws.Name, review.approvalText())
		ask.Detail = strings.TrimSpace(review.detail())
	} else {
		ask.Question = fmt.Sprintf("Final review %d of %q found nothing blocking. Deliver it?", review.Number, ws.Name)
		if n := blocking(review.Findings); n > 0 {
			ask.Question = fmt.Sprintf("Final review %d of %q has %d blocking findings. Keep working, review again or deliver as it is?", review.Number, ws.Name, n)
		}
		ask.Detail = strings.TrimSpace(review.Summary + "\n\n" + renderFindings(review.Findings) + "\n" + renderChecks(review.Checks, review.Unchecked))
	}
	if ask.Owner {
		ask.Question = "It is the owner's to say what happens next. " + ask.Question
		if review.Number > managedRounds {
			ask.Question = fmt.Sprintf("%q has had %d final reviews. %s", ws.Name, review.Number, ask.Question)
		}
	}
	return ask
}

func blocking(findings []Finding) int {
	n := 0
	for _, finding := range findings {
		if finding.Blocking {
			n++
		}
	}
	return n
}

func (f *Factory) registerDelivery() {
	c := f.Core

	c.On(machine.EnterAssemble, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Start(tx, in.Subject, "publish", map[string]string{"note": in.Note})
		return err
	})
	f.Act("publish", f.publish, func(tx *store.Tx, op store.Operation) error {
		var result publishResult
		if err := json.Unmarshal(op.Result, &result); err != nil {
			return err
		}
		if len(result.Conflicts) != 0 {
			return f.StartRebase(tx, op.Subject, core.ServiceActor("delivery"), "")
		}
		ws, _, err := f.saveWorkstream(tx, op.Subject, func(d *WorkstreamData) {
			pr := result.PullRequest
			d.PullRequest, d.Head, d.Rebased = &pr, result.Head, tx.Now()
		})
		if err != nil {
			return err
		}
		if _, err := f.Start(tx, ws, "watch-checks", watchInput{Commit: result.PullRequest.Pushed, Since: tx.Now()}); err != nil {
			return err
		}
		if watching, err := f.watching(tx.Reader(), ws, machine.WatchPullRequest); err != nil || watching {
			return err
		}
		_, err = f.Start(tx, ws, machine.WatchPullRequest, nil)
		return err
	})

	f.Act("watch-checks", func(ctx context.Context, op store.Operation) (any, error) {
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
			return CheckResult{State: "none"}, nil
		}
		result, err := statuses.Statuses(ctx, PushedCommit{Repository: headRepository(project), Upstream: project.Upstream, Commit: in.Commit})
		if err != nil {
			return nil, err
		}
		waited := f.Now().Sub(in.Since)
		switch result.State {
		case "passed", "failed":
			return result, nil
		case "pending":
			return nil, &Later{After: f.Config.Poll.PullRequest.D(), Why: "the pull request's checks are still running"}
		}
		if waited < f.Config.Poll.ChecksGrace.D() {
			return nil, &Later{After: f.Config.Poll.ChecksGrace.D() - waited, Why: "no check status has arrived yet"}
		}
		return CheckResult{State: "none"}, nil
	}, func(tx *store.Tx, op store.Operation) error {
		var result CheckResult
		if err := json.Unmarshal(op.Result, &result); err != nil {
			return err
		}
		ws, err := tx.Reader().Subject(op.Subject)
		if err != nil {
			return err
		}
		if ws.State != string(machine.Assembled) {
			return nil
		}
		_, project, err := f.Project(tx.Reader(), ws.Project)
		if err != nil {
			return err
		}
		if result.State == "none" && project.CI != NoCI {
			data, err := Workstream(ws)
			if err != nil {
				return err
			}
			_, err = f.Core.Open(tx, core.Ask{Kind: machine.ChecksMissing, Subject: ws.ID,
				Question: fmt.Sprintf("No check status arrived for the current push of %q.", ws.Name),
				Detail:   f.checksMissingDetail(data.Direct)})
			return err
		}
		return f.queueFinalReview(tx, ws, &result, false, "")
	})
	c.On(machine.RunKeepWaiting, func(tx *store.Tx, in core.Entered) error {
		if in.Subject.Kind != string(machine.Workstream) {
			return tx.SetWait(in.Subject, tx.Now().Add(f.Config.Poll.PullRequest.D()), "the owner or manager chose to keep waiting")
		}
		data, err := Workstream(in.Subject)
		if err != nil || data.PullRequest == nil {
			return err
		}
		_, err = f.Start(tx, in.Subject, "watch-checks", watchInput{Commit: data.PullRequest.Pushed, Since: tx.Now()})
		return err
	})
	c.On(machine.RunSkipChecks, func(tx *store.Tx, in core.Entered) error {
		return f.queueFinalReview(tx, in.Subject, nil, true, "")
	})

	f.Turns.Register(turns.Type{Name: "review-final", Role: "reviewer", Commands: true, Outcome: true, Recap: recapFinal, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		ws, data, projectID, project, err := f.workstreamContext(ctx, turn.Subject)
		if err != nil {
			return turns.Prepared{}, err
		}
		pr := data.PullRequest
		if pr == nil || data.Review == nil {
			return turns.Prepared{}, errors.New("the workstream has no pushed commit to review")
		}
		view, release, err := f.ReviewGitView(ctx, f.Git(projectID, project), turn, pr.Base, pr.Reviewed, "")
		if err != nil {
			return turns.Prepared{}, err
		}
		var b strings.Builder
		err = f.Store.View(ctx, func(r *store.Reader) error {
			kind, err := f.KindOf(ws)
			if err != nil {
				return err
			}
			docs, err := f.documents(r, ws.ID, kind.Documents())
			if err != nil {
				return err
			}
			if charter, err := r.Document(ws.Project, charterPath, 0); err == nil {
				section(&b, "The project's charter", charter.Content)
			}
			if err := f.CorrectionContext(r, ws, &b); err != nil {
				return err
			}
			currentDocuments(&b, kind, docs)
			summary, err := kind.Summary(r, ws)
			if err != nil {
				return err
			}
			section(&b, "What landed", summary.Internal)
			title, notes, err := kind.Notes(r, ws)
			section(&b, title, notes)
			return err
		})
		if err != nil {
			release()
			return turns.Prepared{}, err
		}
		section(&b, "CI on pushed commit "+pr.Pushed, renderChecks(data.Review.Checks, data.Review.Unchecked))
		section(&b, "The change to review", fmt.Sprintf("Compare the recorded base %s (%s) to the checked-out commit %s (%s) with `git -C <view> diff %s %s --`.", workspace.ViewBase, pr.Base, workspace.ViewReviewed, pr.Reviewed, workspace.ViewBase, workspace.ViewReviewed))
		section(&b, "What this turn is for", fmt.Sprintf("This is final review %d. %s", data.Review.Number, turn.Note))
		tool := turns.Tool{
			Name:        "final_report",
			Description: "Record your final review: a summary for the owner, the pull request's title and body, and your findings. A finding is blocking only when the feature as a whole fails the spec's intent, its units do not work together, or it breaks a charter rule.",
			Schema:      schema(`"integration":{"type":"string","description":"What was exercised together, failure modes, limitations and required rollout checks. A supplied snapshot alone proves nothing."},"summary":{"type":"string"},"title":{"type":"string"},"body":{"type":"string"},"findings":{"type":"array","items":{"type":"object","properties":{"blocking":{"type":"boolean"},"what":{"type":"string"},"where":{"type":"string"},"action":{"type":"string"},"criteria":{"type":"array","items":{"type":"integer"}}},"required":["blocking","what","action"]}}`, "summary", "title", "body"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in finalReport
				if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Summary) == "" {
					return "", &core.Refused{Reason: "final_report needs a summary"}
				}
				if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Body) == "" {
					return "", &core.Refused{Reason: "final_report needs the pull request's title and body"}
				}
				for _, finding := range in.Findings {
					if strings.TrimSpace(finding.What) == "" || strings.TrimSpace(finding.Action) == "" {
						return "", &core.Refused{Reason: "each finding says what is wrong and the action it asks for"}
					}
				}
				if err := f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, turn.ID, "reviewed", in) }); err != nil {
					return "", err
				}
				return "The final review is recorded. End your turn now.", nil
			},
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{tool}}, nil
	}})
	f.WhenTurnEnds("review-final", func(tx *store.Tx, turn store.Turn) error {
		var report finalReport
		if err := json.Unmarshal(turn.Report, &report); err != nil {
			return err
		}
		subject, err := tx.Reader().Subject(turn.Subject)
		if err != nil {
			return err
		}
		kind, err := f.KindOf(subject)
		if err != nil {
			return err
		}
		landed, err := kind.Summary(tx.Reader(), subject)
		if err != nil {
			return err
		}
		var peers map[string]string
		if len(turn.Assignment) > 0 {
			if err := json.Unmarshal(turn.Assignment, &peers); err != nil {
				return err
			}
		}
		ws, data, err := f.saveWorkstream(tx, turn.Subject, func(d *WorkstreamData) {
			if d.Review == nil {
				return
			}
			d.Review.Design, d.Review.Peers, d.Review.Integration = turn.Design, peers, report.Integration
			d.Review.Summary, d.Review.Findings = report.Summary, report.Findings
			d.DeliveryRounds = max(d.DeliveryRounds, d.Reviews) + 1
			d.Reviews = d.Review.Number
			if d.PullRequest != nil {
				d.PullRequest.describe(report.Title, report.Body, landed)
			}
		})
		if err != nil || data.Review == nil {
			return err
		}
		_, err = f.Start(tx, ws, "describe-pull-request", nil)
		return err
	})

	f.Require(machine.ReviewCurrent, func(r *store.Reader, s store.Subject) (bool, string, error) {
		data, err := Workstream(s)
		if err != nil {
			return false, "", err
		}
		switch {
		case data.PullRequest == nil:
			return false, "it has no pull request yet", nil
		case !data.Review.recorded():
			return false, "the final review or direct approval is not recorded yet", nil
		case data.Review.Commit == "" || data.Review.Commit != data.PullRequest.Reviewed:
			return false, "the branch changed after its last review or approval, so it needs a fresh one", nil
		}
		return true, "", nil
	})
	c.Require(machine.PullRequestOpen, func(r *store.Reader, s store.Subject) (bool, string, error) {
		data, err := Workstream(s)
		if err != nil {
			return false, "", err
		}
		if data.PullRequest == nil || data.Outcome != "" {
			return false, "its pull request is not open", nil
		}
		return true, "", nil
	})

	describe := func(ctx context.Context, op store.Operation) (*PullRequest, ProjectData, error) {
		_, data, _, project, err := f.workstreamContext(ctx, op.Subject)
		if err != nil {
			return nil, project, err
		}
		pr := data.PullRequest
		if pr == nil {
			return nil, project, errors.New("the workstream has no pull request")
		}
		body, err := f.withMergeOrder(ctx, op.Subject, pr.Body)
		if err != nil {
			return nil, project, err
		}
		client := f.PullsOf(project)
		if client == nil {
			return nil, project, errors.New("the project's repository host has no pull-request client")
		}
		_, err = client.Update(ctx, project.Upstream, pr.Number, pulls.Update{Base: project.BaseBranch, Title: pr.Title, Body: body})
		return pr, project, err
	}
	f.Act("describe-pull-request", func(ctx context.Context, op store.Operation) (any, error) {
		_, _, err := describe(ctx, op)
		return nil, err
	}, func(tx *store.Tx, op store.Operation) error {
		ws, err := tx.Reader().Subject(op.Subject)
		if err != nil {
			return err
		}
		data, err := Workstream(ws)
		if err != nil || !data.Review.recorded() {
			return err
		}
		_, err = f.Core.Open(tx, finalOutcome(ws, data))
		return err
	})
	c.On(machine.EnterMarkReady, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Start(tx, in.Subject, "mark-ready", nil)
		return err
	})
	f.Act("mark-ready", func(ctx context.Context, op store.Operation) (any, error) {
		pr, project, err := describe(ctx, op)
		if err != nil {
			return nil, err
		}
		client := f.PullsOf(project)
		if client == nil {
			return nil, errors.New("the project's repository host has no pull-request client")
		}
		_, err = client.Ready(ctx, project.Upstream, pr.Number)
		return nil, err
	}, func(tx *store.Tx, op store.Operation) error {
		ws, _, err := f.saveWorkstream(tx, op.Subject, func(d *WorkstreamData) {
			if d.PullRequest != nil {
				d.PullRequest.Ready = true
			}
		})
		if err != nil {
			return err
		}
		if watching, err := f.watching(tx.Reader(), ws, machine.WatchPullRequest); err != nil || watching {
			return err
		}
		_, err = f.Start(tx, ws, machine.WatchPullRequest, nil)
		return err
	})

	f.Act(machine.WatchPullRequest, func(ctx context.Context, op store.Operation) (any, error) {
		_, data, projectID, project, err := f.workstreamContext(ctx, op.Subject)
		if err != nil {
			return nil, err
		}
		later := &Later{After: f.Config.Poll.PullRequest.D(), Why: "the pull request is open"}
		if data.PullRequest == nil {
			return nil, later
		}
		client := f.PullsOf(project)
		if client == nil {
			return nil, later
		}
		found, err := client.Find(ctx, project.Upstream, headRepository(project), data.Branch)
		if err != nil {
			return nil, err
		}
		for _, pr := range found {
			if pr.Number != data.PullRequest.Number {
				continue
			}
			switch {
			case pr.Merged:
				return pullRequestResult{Outcome: "merged"}, nil
			case pr.State == "closed":
				return pullRequestResult{Outcome: "closed"}, nil
			}
		}
		git := f.Git(projectID, project)
		if base, err := f.upstreamBase(ctx, git, project); err == nil && data.Head != "" && base != data.PullRequest.Base {
			if integrated, err := git.Integrated(ctx, data.Head, base); err == nil && integrated {
				return pullRequestResult{Outcome: "merged"}, nil
			}
		}
		return nil, later
	}, func(tx *store.Tx, op store.Operation) error {
		var result pullRequestResult
		if err := json.Unmarshal(op.Result, &result); err != nil {
			return err
		}
		ws, _, err := f.saveWorkstream(tx, op.Subject, func(d *WorkstreamData) { d.Outcome = result.Outcome })
		if err != nil {
			return err
		}
		_, err = f.Core.Transition(tx, ws.ID, machine.Gone, core.ServiceActor("delivery"), "the pull request "+result.Outcome)
		return err
	})

	c.On(machine.EnterDelete, func(tx *store.Tx, in core.Entered) error {
		s := in.Subject
		switch machine.Kind(s.Kind) {
		case machine.Design:
			if err := tx.AdvanceSuggestion(s.Project, s.ID, store.SuggestionChange{Status: "discarded"}); err != nil {
				return err
			}
		case machine.Workstream:
			data, err := Workstream(s)
			if err != nil {
				return err
			}
			outcome := firstNonEmpty(data.Outcome, "abandoned")
			if err := tx.AdvanceSuggestion(s.Project, s.Workgroup, store.SuggestionChange{Status: outcome}); err != nil {
				return err
			}
			if err := f.releaseEdges(tx, s, outcome); err != nil {
				return err
			}
		}
		if err := tx.Forget(s.ID); err != nil {
			return err
		}
		if s.Kind != string(machine.Workstream) || s.Workgroup == "" {
			return nil
		}
		members, err := tx.Reader().Members(s.Workgroup)
		if err != nil {
			return err
		}
		if len(members) != 0 {
			return f.refreshGroupSpend(tx, s.Workgroup)
		}
		sessions, err := tx.Reader().ByKind(string(machine.Design))
		if err != nil {
			return err
		}
		for _, session := range sessions {
			data, err := decode[DesignData](session)
			if err != nil {
				return err
			}
			if data.Workgroup == s.Workgroup {
				if err := tx.Forget(session.ID); err != nil {
					return err
				}
			}
		}
		return tx.Forget(s.Workgroup)
	})
}
