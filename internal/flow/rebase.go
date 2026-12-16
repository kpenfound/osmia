package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

// RebaseData is what a rebase subject holds.
type RebaseData struct {
	// Onto is the upstream commit the feature branch is rebased onto, and
	// From the feature branch's commit before the rebase.
	Onto      string   `json:"onto,omitempty"`
	From      string   `json:"from,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
	// Result is the rebased commit, once the replay finished.
	Result    string    `json:"result,omitempty"`
	Notes     string    `json:"notes,omitempty"`
	Findings  []Finding `json:"findings,omitempty"`
	SendBacks int       `json:"send_backs,omitempty"`
}

func (f *Factory) activeRebase(r *store.Reader, workstream string) (bool, error) {
	all, err := r.SubjectsOf(workstream)
	if err != nil {
		return false, err
	}
	for _, s := range all {
		if s.Kind == string(machine.Rebase) && !f.Core.Table.IsTerminal(machine.Rebase, machine.State(s.State)) {
			return true, nil
		}
	}
	return false, nil
}

// StartRebase starts a rebase of a workstream's feature branch onto
// upstream. A workstream has one rebase at a time.
func (f *Factory) StartRebase(tx *store.Tx, workstream string, actor core.Actor, note string) error {
	r := tx.Reader()
	ws, err := r.Subject(workstream)
	if err != nil {
		return err
	}
	data, err := Workstream(ws)
	if err != nil {
		return err
	}
	if ws.Kind != string(machine.Workstream) || data.Seal == nil {
		return &core.Refused{Reason: "only a ratified workstream has a feature branch to rebase"}
	}
	if active, err := f.activeRebase(r, ws.ID); err != nil || active {
		if err == nil {
			err = &core.Refused{Reason: "a rebase of this workstream is already under way"}
		}
		return err
	}
	_, err = f.Core.Create(tx, store.Subject{ID: core.NewID("b"), Kind: string(machine.Rebase), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: "rebase onto upstream", State: string(machine.Rebasing)}, RebaseData{}, actor, note)
	return err
}

// Drift starts a rebase for every building workstream whose feature branch
// was last rebased longer ago than the upstream poll interval.
func (f *Factory) Drift(tx *store.Tx, now time.Time) error {
	every := f.Config.Poll.Upstream.D()
	if every <= 0 {
		return nil
	}
	all, err := tx.Reader().ByKind(string(machine.Workstream))
	if err != nil {
		return err
	}
	for _, ws := range all {
		if ws.State != string(machine.Building) {
			continue
		}
		data, err := Workstream(ws)
		if err != nil {
			return err
		}
		last := data.Rebased
		if last.IsZero() {
			last = ws.Created
		}
		if data.Seal == nil || now.Sub(last) < every {
			continue
		}
		var refused *core.Refused
		if err := f.StartRebase(tx, ws.ID, core.ServiceActor("drift"), ""); err != nil && !errors.As(err, &refused) {
			return err
		}
	}
	return nil
}

type rebaseContext struct {
	rebase  store.Subject
	data    RebaseData
	ws      store.Subject
	wsData  WorkstreamData
	project ProjectData
	git     *workspace.Git
	feature workspace.Worktree
}

func (f *Factory) rebaseContext(ctx context.Context, id string) (rebaseContext, error) {
	var c rebaseContext
	err := f.Store.View(ctx, func(r *store.Reader) (err error) {
		if c.rebase, err = r.Subject(id); err != nil {
			return err
		}
		if c.data, err = decode[RebaseData](c.rebase); err != nil {
			return err
		}
		if c.ws, err = r.Subject(c.rebase.Workstream); err != nil {
			return err
		}
		if c.wsData, err = Workstream(c.ws); err != nil {
			return err
		}
		_, c.project, err = f.Project(r, c.ws.Project)
		return err
	})
	if err != nil {
		return c, err
	}
	c.git = f.Git(c.ws.Project, c.project)
	feature, found, err := c.git.Workspace(ctx, c.ws.ID)
	if err != nil || !found {
		return c, fmt.Errorf("find the feature workspace: %w", err)
	}
	c.feature = feature
	return c, nil
}

func (f *Factory) saveRebase(tx *store.Tx, id string, change func(*RebaseData)) (store.Subject, RebaseData, error) {
	s, err := tx.Reader().Subject(id)
	if err != nil {
		return s, RebaseData{}, err
	}
	data, err := decode[RebaseData](s)
	if err != nil {
		return s, data, err
	}
	change(&data)
	s, err = tx.SetData(s, data)
	return s, data, err
}

func (f *Factory) registerRebase() {
	c := f.Core
	service := core.ServiceActor("rebase")

	c.On(machine.EnterRebase, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Start(tx, in.Subject, "rebase", nil)
		return err
	})
	f.Act("rebase", func(ctx context.Context, op store.Operation) (any, error) {
		rc, err := f.rebaseContext(ctx, op.Subject)
		if err != nil {
			return nil, err
		}
		pending, err := rc.git.PendingReplay(ctx, rc.feature)
		if err != nil {
			return nil, err
		}
		var out RebaseData
		if pending != nil {
			out.From, out.Onto, out.Conflicts = pending.Head, pending.Onto, pending.Conflicts
			if len(out.Conflicts) != 0 {
				return out, nil
			}
		} else {
			out.Onto, err = f.upstreamBase(ctx, rc.git, rc.project)
			if err != nil {
				return nil, err
			}
			if err := rc.git.Keep(ctx, out.Onto); err != nil {
				return nil, err
			}
			out.From, _, err = rc.git.Branch(ctx, rc.wsData.Branch)
			if err != nil {
				return nil, err
			}
		}
		out.Result, out.Conflicts, err = rc.git.ReplayIn(ctx, rc.feature, out.Onto, f.Now())
		return out, err
	}, func(tx *store.Tx, op store.Operation) error {
		var result RebaseData
		if err := json.Unmarshal(op.Result, &result); err != nil {
			return err
		}
		s, _, err := f.saveRebase(tx, op.Subject, func(d *RebaseData) {
			d.Onto, d.From, d.Conflicts, d.Result = result.Onto, result.From, result.Conflicts, result.Result
		})
		if err != nil || s.State != string(machine.Rebasing) {
			return err
		}
		to := machine.Rebased
		if len(result.Conflicts) != 0 {
			to = machine.Conflicted
		}
		_, err = f.Core.Transition(tx, s.ID, to, service, "")
		return err
	})

	c.On(machine.EnterResolve, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "resolve-conflict", "integrator", in.Subject.Workstream+"/integrator", in.Note, "")
		return err
	})
	f.Turns.Register(turns.Type{Name: "resolve-conflict", Role: "integrator", Writable: true, Execute: true, Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		rc, err := f.rebaseContext(ctx, turn.Subject)
		if err != nil {
			return turns.Prepared{}, err
		}
		_, conflicts, err := rc.git.ResumeUntilConflict(ctx, rc.feature)
		if err != nil {
			return turns.Prepared{}, err
		}
		view, capture, release, err := f.WritableView(turn, rc.feature)
		if err != nil {
			return turns.Prepared{}, err
		}
		var b strings.Builder
		section(&b, "Conflicted files", strings.Join(conflicts, "\n"))
		if len(rc.data.Findings) != 0 {
			section(&b, "The reviewer's findings on your earlier resolution", renderFindings(rc.data.Findings))
		}
		task := firstNonEmpty(turn.Note, "Resolve the conflicts of the rebase onto upstream.")
		if len(conflicts) == 0 && len(rc.data.Findings) == 0 {
			task = "The replay finished before this turn resumed. Check the saved resolution and complete any remaining edits."
		}
		section(&b, "What this turn is for", task)
		done := turns.Tool{
			Name:        "done",
			Description: "End your work on the conflicts. notes says, one line per file you changed, how you resolved its conflict or why a file that did not conflict had to change.",
			Schema:      schema(`"notes":{"type":"string"}`, "notes"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct{ Notes string }
				if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Notes) == "" {
					return "", &core.Refused{Reason: "done needs notes on how you resolved each file"}
				}
				if err := f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, turn.ID, "done", in.Notes) }); err != nil {
					return "", err
				}
				return "Recorded. End your turn now.", nil
			},
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{done, f.AskTool(turn)}, Capture: func(ctx context.Context) error {
			if err := capture(); err != nil {
				return err
			}
			var result string
			var left []string
			var err error
			if len(conflicts) != 0 {
				if result, left, err = rc.git.ContinueReplay(ctx, rc.feature, f.Now()); err != nil {
					return fmt.Errorf("the conflicts are not resolved: %w", err)
				}
			} else if result, err = rc.git.Snapshot(ctx, rc.feature, rc.data.Onto); err != nil {
				return err
			}
			return f.Store.Update(ctx, func(tx *store.Tx) error {
				_, _, err := f.saveRebase(tx, rc.rebase.ID, func(d *RebaseData) {
					d.Conflicts = left
					if len(left) == 0 {
						d.Result = result
					}
				})
				return err
			})
		}}, nil
	}})
	f.WhenTurnEnds("resolve-conflict", func(tx *store.Tx, turn store.Turn) error {
		if asked, err := f.Asked(tx, turn); asked || err != nil {
			return err
		}
		var notes string
		if err := json.Unmarshal(turn.Report, &notes); err != nil {
			return err
		}
		s, data, err := f.saveRebase(tx, turn.Subject, func(d *RebaseData) { d.Notes = notes })
		if err != nil || s.State != string(machine.Conflicted) {
			return err
		}
		if len(data.Conflicts) != 0 {
			_, err = f.Core.Transition(tx, s.ID, machine.Conflicted, service, "The next commit of the rebase conflicts too.")
			return err
		}
		_, err = f.Core.Transition(tx, s.ID, machine.ReviewingRebase, service, "")
		return err
	})

	c.On(machine.EnterReviewRebase, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "review-conflict", "reviewer", in.Subject.Workstream+"/rebase-reviewer", in.Note, "")
		return err
	})
	f.Turns.Register(turns.Type{Name: "review-conflict", Role: "reviewer", Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		rc, err := f.rebaseContext(ctx, turn.Subject)
		if err != nil {
			return turns.Prepared{}, err
		}
		if rc.data.Result == "" {
			return turns.Prepared{}, errors.New("the rebase has no resolved commit to review")
		}
		diff, err := rc.git.Diff(ctx, rc.data.Onto, rc.data.Result)
		if err != nil {
			return turns.Prepared{}, err
		}
		view, release, err := f.ExportView(ctx, rc.git, turn, rc.data.Result, map[string]string{"diff.patch": diff})
		if err != nil {
			return turns.Prepared{}, err
		}
		var b strings.Builder
		section(&b, "The integrator's notes", rc.data.Notes)
		section(&b, "What this turn is for", firstNonEmpty(turn.Note, "Review the resolution of the rebase's conflicts."))
		verdict := turns.Tool{
			Name:        "verdict",
			Description: "Record your decision on the resolution. decision is satisfactory or findings. summary says how you checked. Each finding says what is wrong, where, and what to do.",
			Schema:      schema(`"decision":{"type":"string","enum":["satisfactory","findings"]},"summary":{"type":"string"},"findings":{"type":"array","items":{"type":"object","properties":{"what":{"type":"string"},"where":{"type":"string"},"action":{"type":"string"}},"required":["what","action"]}}`, "decision", "summary"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct {
					Decision, Summary string
					Findings          []Finding
				}
				if err := json.Unmarshal(input, &in); err != nil || (in.Decision != "satisfactory" && in.Decision != "findings") || (in.Decision == "findings") != (len(in.Findings) != 0) {
					return "", &core.Refused{Reason: "decision is satisfactory with no findings, or findings with at least one"}
				}
				for i := range in.Findings {
					in.Findings[i].Blocking = true
				}
				if err := f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, turn.ID, "verdict", in.Findings) }); err != nil {
					return "", err
				}
				return "Recorded. End your turn now.", nil
			},
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{verdict}}, nil
	}})
	f.WhenTurnEnds("review-conflict", func(tx *store.Tx, turn store.Turn) error {
		var findings []Finding
		if err := json.Unmarshal(turn.Report, &findings); err != nil {
			return err
		}
		s, data, err := f.saveRebase(tx, turn.Subject, func(d *RebaseData) {
			d.Findings = findings
			if len(findings) != 0 {
				d.SendBacks++
			}
		})
		if err != nil || s.State != string(machine.ReviewingRebase) {
			return err
		}
		switch {
		case len(findings) == 0:
			_, err = f.Core.Transition(tx, s.ID, machine.Rebased, service, "")
		case data.SendBacks > f.Config.Budget.SendBacks:
			_, err = f.Core.Open(tx, core.Ask{Kind: machine.WorkStuck, Subject: s.ID, Question: fmt.Sprintf("The resolution of the rebase's conflicts was sent back %d times. What should happen?", data.SendBacks), Detail: renderFindings(findings)})
		default:
			_, err = f.Core.Transition(tx, s.ID, machine.Conflicted, service, "The reviewer found:\n"+renderFindings(findings))
		}
		return err
	})

	c.On(machine.EnterRebased, func(tx *store.Tx, in core.Entered) error {
		data, err := decode[RebaseData](in.Subject)
		if err != nil {
			return err
		}
		ws, _, err := f.saveWorkstream(tx, in.Subject.Workstream, func(d *WorkstreamData) {
			d.Rebased = tx.Now()
			if data.Result != "" {
				d.Head = data.Result
			}
		})
		if err != nil {
			return err
		}
		switch ws.State {
		case string(machine.Assembled):
			_, err = f.Core.Transition(tx, ws.ID, machine.Assembled, service, "The feature branch was rebased onto upstream.")
		case string(machine.Building):
			err = f.Advance(tx, ws.ID)
		}
		return err
	})
	c.On(machine.EnterSkipRebase, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Start(tx, in.Subject, "abort-rebase", nil)
		return err
	})
	f.Act("abort-rebase", func(ctx context.Context, op store.Operation) (any, error) {
		rc, err := f.rebaseContext(ctx, op.Subject)
		if err != nil {
			return nil, err
		}
		if _, _, replaying, err := rc.git.Replaying(ctx, rc.feature); err != nil || !replaying {
			return "nothing to abort", err
		}
		return "aborted", rc.git.AbortReplay(ctx, rc.feature)
	}, func(tx *store.Tx, op store.Operation) error {
		s, err := tx.Reader().Subject(op.Subject)
		if err != nil {
			return err
		}
		_, _, err = f.saveWorkstream(tx, s.Workstream, func(d *WorkstreamData) { d.Rebased = tx.Now() })
		return err
	})
}
