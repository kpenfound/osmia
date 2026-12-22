package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/checkreport"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// ManagerThread is the thread of a workgroup's manager.
func ManagerThread(workgroup string) string { return workgroup + "/manager" }

func (f *Factory) waiting(tx *store.Tx, d store.Decision) error {
	if d.Answerer == string(machine.AnswerArchitect) {
		group, err := tx.Reader().Subject(d.Workgroup)
		if err != nil {
			return err
		}
		ws, err := tx.Reader().Subject(d.Workstream)
		if err != nil {
			return err
		}
		return f.wakeArchitect(tx, group, ws)
	}
	if d.Answerer == string(machine.AnswerOwner) {
		f.notify(tx, d)
	}
	if d.Answerer != string(machine.AnswerManager) || d.Workgroup == "" {
		return nil
	}
	return f.wakeManager(tx, d.Workgroup, "", d.ID)
}

func (f *Factory) wakeManager(tx *store.Tx, workgroup, note, cause string) error {
	r := tx.Reader()
	group, err := r.Subject(workgroup)
	if err != nil {
		return err
	}
	if note == "" {
		active, err := r.ActiveTurnsOn(group.ID)
		if err != nil {
			return err
		}
		for _, turn := range active {
			if turn.Type == "manage" && turn.State == store.TurnQueued {
				return nil
			}
		}
	}
	_, err = f.Queue(tx, group, "manage", "manager", ManagerThread(group.ID), note, cause)
	return err
}

// Say queues the owner's message for a workgroup's manager.
func (f *Factory) Say(tx *store.Tx, workgroup, message string) error {
	if strings.TrimSpace(message) == "" {
		return &core.Refused{Reason: "a message needs text"}
	}
	return f.wakeManager(tx, workgroup, ownerWrote+message, "owner")
}

// managerCheckOutput bounds the failed check output of one subject in a
// manager's view.
const managerCheckOutput = 48 << 10

func (f *Factory) managerView(r *store.Reader, group store.Subject) (map[string]string, error) {
	files := map[string]string{}
	var status strings.Builder
	fmt.Fprintf(&status, "# %s\n\nWorkgroup `%s`.\n\n", group.Name, group.ID)
	if brief, err := r.Document(group.ID, briefPath, 0); err == nil {
		files[briefPath] = brief.Content
		intent, err := f.intent(r, group)
		if err != nil {
			return nil, err
		}
		files["intent.md"] = intent
	}
	if design, err := r.Document(group.ID, engineeringPath, 0); err == nil {
		files[engineeringPath] = design.Content
	}
	index, err := r.DocumentIndex(group.ID)
	if err != nil {
		return nil, err
	}
	for _, entry := range index {
		if !strings.HasPrefix(entry.Path, "evidence/") {
			continue
		}
		d, err := r.Document(group.ID, entry.Path, entry.Revision)
		if err != nil {
			return nil, err
		}
		files[entry.Path] = d.Content
	}
	members, err := r.Members(group.ID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		data, err := Workstream(m)
		if err != nil {
			return nil, err
		}
		project, err := r.Subject(m.Project)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&status, "## Workstream `%s` in project %s\n\nState: %s.", m.ID, project.Name, m.State)
		if data.Status != "" {
			fmt.Fprintf(&status, " Status: %s.", data.Status)
		}
		if data.PullRequest != nil {
			fmt.Fprintf(&status, " Pull request: %s.", data.PullRequest.URL)
		}
		if review := renderReview(data.Review); review != "" {
			files[m.ID+"/final-review.md"] = review
			if data.Review.Approval != "" {
				fmt.Fprintf(&status, " %s See `%s/final-review.md`.", data.Review.approvalText(), m.ID)
			} else {
				fmt.Fprintf(&status, " Its last final review is in `%s/final-review.md`.", m.ID)
			}
		}
		history, err := f.correctionHistory(r, m)
		if err != nil {
			return nil, err
		}
		if history != "" {
			files[m.ID+"/corrections.md"] = history
			fmt.Fprintf(&status, " Earlier attempts and reviews are in `%s/corrections.md`.", m.ID)
		}
		if data.Direct {
			status.WriteString(" One unit builds the brief directly.")
		}
		fmt.Fprintf(&status, " Budget: %s. %s", f.effectiveBudget(data), budgetUsage(data))
		status.WriteString("\n\n")
		if data.Seal != nil {
			for _, id := range slices.Sorted(maps.Keys(data.Seal.References)) {
				fmt.Fprintf(&status, "- Reference `%s`: %s\n", id, data.Seal.ReferenceSources[id].describe(data.Seal.References[id]))
			}
		}
		subjects, err := r.SubjectsOf(m.ID)
		if err != nil {
			return nil, err
		}
		for _, s := range subjects {
			if s.ID == m.ID {
				continue
			}
			fmt.Fprintf(&status, "- %s `%s` (%s): %s\n", s.Kind, s.ID, s.Name, s.State)
			base := fmt.Sprintf("%s/%s/%s", m.ID, s.Kind, s.ID)
			if len(s.Data) > 2 {
				files[base+".json"] = string(s.Data)
			}
			var held struct{ Checks *CheckResult }
			if json.Unmarshal(s.Data, &held) == nil && held.Checks != nil && held.Checks.State == "failed" && held.Checks.Output != "" {
				if output, err := f.Store.Blob(held.Checks.Output); err == nil {
					files[base+".checks.txt"] = checkreport.Failures(string(output), managerCheckOutput)
				}
			}
		}
		status.WriteString("\n")
		index, err := r.DocumentIndex(m.ID)
		if err != nil {
			return nil, err
		}
		for _, entry := range index {
			d, err := r.Document(m.ID, entry.Path, 0)
			if err != nil {
				return nil, err
			}
			files[m.ID+"/"+entry.Path] = d.Content
		}
		if charter, err := r.Document(m.Project, charterPath, 0); err == nil {
			files[m.ID+"/"+charterPath] = charter.Content
		}
	}
	files["status.md"] = status.String()
	return files, nil
}

func renderDecision(b *strings.Builder, d store.Decision, subject string) {
	fmt.Fprintf(b, "### Decision `%s` (%s) on %s\n\n%s\n\n", d.ID, d.Kind, subject, d.Question)
	if d.Detail != "" {
		fmt.Fprintf(b, "%s\n\n", d.Detail)
	}
	if d.Spend != "" {
		fmt.Fprintf(b, "%s\n\n", d.Spend)
	}
	if len(d.Departures) != 0 {
		fmt.Fprintf(b, "What departs from the brief:\n- %s\n\n", strings.Join(d.Departures, "\n- "))
	}
	for _, pass := range d.Passed {
		if strings.TrimSpace(pass.Why) != "" {
			fmt.Fprintf(b, "Passed to you by %s: %s\n\n", pass.By, pass.Why)
		}
	}
	b.WriteString("Options:\n")
	for _, o := range d.Options {
		fmt.Fprintf(b, "- `%s`: %s", o.Name, o.Label)
		switch {
		case o.Text && o.Optional:
			b.WriteString(" (takes text, which may be left out)")
		case o.Text:
			b.WriteString(" (takes text)")
		}
		if o.Needs == string(machine.Owner) {
			b.WriteString(" (the owner's to pick; pass the decision to recommend it)")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
}

var summarised = []machine.DecisionKind{machine.ShedOutcome, machine.PlanRevision, machine.IntentRevision}

func (f *Factory) inGroup(r *store.Reader, group store.Subject, id string) (store.Subject, error) {
	s, err := r.Subject(id)
	if err != nil || s.Workgroup != group.ID {
		return s, &core.Refused{Reason: fmt.Sprintf("%q is not a subject of this workgroup; status.md lists them", id)}
	}
	return s, nil
}

func (f *Factory) codeTool(group store.Subject) turns.Tool {
	return turns.Tool{
		Name:        "read_code",
		Description: "Read a file or list a directory of a workstream's code: its feature branch, or a unit's candidate when you name the unit. Before the workstream is ratified it reads the upstream base.",
		Schema:      schema(`"workstream":{"type":"string"},"unit":{"type":"string"},"path":{"type":"string"}`, "workstream", "path"),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct{ Workstream, Unit, Path string }
			if err := json.Unmarshal(input, &in); err != nil {
				return "", &core.Refused{Reason: "read_code needs workstream and path"}
			}
			return f.readCode(ctx, group, in.Workstream, in.Unit, in.Path)
		},
	}
}

func (f *Factory) revisionTool(group store.Subject, turn store.Turn) turns.Tool {
	return turns.Tool{
		Name:        "revise",
		Description: "Propose a revision to a workstream's plan or spec, or to its project's charter, with the reason. The architect drafts the change. Engineering plans apply directly. The owner decides changes to intent or charter.",
		Schema:      schema(`"workstream":{"type":"string"},"reason":{"type":"string"},"charter":{"type":"boolean"}`, "workstream", "reason"),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct {
				Workstream, Reason string
				Charter            bool
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return "", &core.Refused{Reason: "revise needs workstream and reason"}
			}
			var result string
			err := f.Store.Update(ctx, func(tx *store.Tx) error {
				if err := liveTurn(tx.Reader(), turn); err != nil {
					return err
				}
				actor := core.ManagerActor
				if turn.Role == "architect" {
					if in.Charter {
						return &core.Refused{Reason: "the manager coordinates charter changes"}
					}
					actor = core.ServiceActor("architect")
				}
				s, err := f.inGroup(tx.Reader(), group, in.Workstream)
				if err != nil {
					return err
				}
				revision, err := f.Revise(tx, s.ID, in.Reason, in.Charter, actor)
				if err != nil {
					return err
				}
				result = fmt.Sprintf("Revision %s: %s. Only a change of intent or charter needs approval.", revision.ID, revision.State)
				return nil
			})
			return result, err
		},
	}
}

func (f *Factory) managerTools(group store.Subject, turn store.Turn) []turns.Tool {
	update := func(ctx context.Context, fn func(tx *store.Tx) (string, error)) (string, error) {
		var out string
		err := f.Store.Update(ctx, func(tx *store.Tx) (err error) { out, err = fn(tx); return })
		return out, err
	}
	return []turns.Tool{
		{
			Name:        "answer",
			Description: "Answer an open decision that waits on you. Give the decision's id and the name of one of its options, with text for an option that takes text; the text is what the asker or the next stage reads. To hand the decision to the owner, set pass with why and your recommendation instead of an option. When your recommendation is one of the decision's options, name it in pass.option, so the owner's card marks it. Passing a shed-outcome, revision or intent-revision decision needs your summary for the owner as the recommendation, and recommending ratification needs it as the text.",
			Schema:      schema(`"decision":{"type":"string"},"option":{"type":"string"},"text":{"type":"string"},"pass":{"type":"object","properties":{"why":{"type":"string"},"recommendation":{"type":"string"},"option":{"type":"string"}},"required":["why","recommendation"]}`, "decision"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct {
					Decision, Option, Text string
					Pass                   *struct{ Why, Recommendation, Option string }
				}
				if err := json.Unmarshal(input, &in); err != nil {
					return "", &core.Refused{Reason: "answer needs a decision id and an option or a pass"}
				}
				return update(ctx, func(tx *store.Tx) (string, error) {
					d, err := tx.Reader().Decision(in.Decision)
					if err != nil || d.Workgroup != group.ID {
						return "", &core.Refused{Reason: fmt.Sprintf("%q is not a decision of this workgroup", in.Decision)}
					}
					spec, _ := f.Core.Table.Decision(machine.DecisionKind(d.Kind))
					if in.Pass != nil {
						if slices.Contains(summarised, spec.Kind) && strings.TrimSpace(in.Pass.Recommendation) == "" {
							return "", &core.Refused{Reason: fmt.Sprintf("a summary is needed: passing a %s decision to the owner needs your summary in pass.recommendation, saying what is being asked, what would change and what you recommend and why", d.Kind)}
						}
						passed, err := f.Core.Pass(tx, d.ID, machine.AnswerManager, in.Pass.Why, in.Pass.Recommendation, in.Pass.Option)
						if err != nil {
							return "", err
						}
						return fmt.Sprintf("The decision now waits on the %s.", passed.Answerer), nil
					}
					if o, _ := spec.Option(in.Option); o.Effect.Open == machine.Ratify && strings.TrimSpace(in.Text) == "" {
						return "", &core.Refused{Reason: "a summary is needed: recommending ratification needs your summary for the owner as the answer's text, saying what is being asked and what you recommend and why"}
					}
					if err := f.Core.Answer(tx, d.ID, machine.AnswerManager, in.Option, in.Text, 0); err != nil {
						return "", err
					}
					return "The decision is answered and its effect has been carried out.", nil
				})
			},
		},
		{
			Name:        "transition",
			Description: "Move a workstream, unit, revision, rebase or edge of this workgroup to another state, with a note the next stage reads. Moving a subject into the state it is in restarts that stage. A refusal names the moves that are open.",
			Schema:      schema(`"subject":{"type":"string"},"to":{"type":"string"},"note":{"type":"string"}`, "subject", "to", "note"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct{ Subject, To, Note string }
				if err := json.Unmarshal(input, &in); err != nil {
					return "", &core.Refused{Reason: "transition needs subject, to and note"}
				}
				return update(ctx, func(tx *store.Tx) (string, error) {
					s, err := f.inGroup(tx.Reader(), group, in.Subject)
					if err != nil {
						return "", err
					}
					open, err := tx.Reader().OpenDecisionsOn(s.ID)
					if err != nil {
						return "", err
					}
					for _, d := range open {
						if !slices.ContainsFunc(d.Options, func(o store.Option) bool { return o.Needs != string(machine.Owner) }) {
							return "", &core.Refused{Reason: fmt.Sprintf("decision %s on this %s is the owner's: every option is theirs to pick. Pass it to them with what you recommend", d.ID, s.Kind)}
						}
					}
					moved, err := f.Core.Transition(tx, s.ID, machine.State(in.To), core.ManagerActor, in.Note)
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s %s is now %s.", moved.Kind, firstNonEmpty(moved.Name, moved.ID), moved.State), nil
				})
			},
		},
		{
			Name:        "ask",
			Description: "Open a new decision for the owner. Give the question, what it blocks and what you recommend. Name the workstream it concerns, or leave it out for the whole workgroup.",
			Schema:      schema(`"workstream":{"type":"string"},"question":{"type":"string"},"recommendation":{"type":"string"}`, "question", "recommendation"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct{ Workstream, Question, Recommendation string }
				if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Question) == "" {
					return "", &core.Refused{Reason: "ask needs a question"}
				}
				return update(ctx, func(tx *store.Tx) (string, error) {
					subject := group
					if in.Workstream != "" {
						s, err := f.inGroup(tx.Reader(), group, in.Workstream)
						if err != nil {
							return "", err
						}
						subject = s
					}
					if _, err := f.Core.Open(tx, core.Ask{Kind: machine.OwnerQuestion, Subject: subject.ID, Question: in.Question, Recommendation: in.Recommendation, RecommendationBy: machine.AnswerManager, Asker: turn.Thread}); err != nil {
						return "", err
					}
					return "The owner has the question. Their answer arrives on a later turn.", nil
				})
			},
		},
		f.revisionTool(group, turn),
		f.codeTool(group),
		{
			Name:        "set_status",
			Description: "Set the one-line status the owner sees for a workstream, without identifiers, hashes, paths or branch names.",
			Schema:      schema(`"workstream":{"type":"string"},"status":{"type":"string"}`, "workstream", "status"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct{ Workstream, Status string }
				if err := json.Unmarshal(input, &in); err != nil {
					return "", &core.Refused{Reason: "set_status needs workstream and status"}
				}
				status := strings.TrimSpace(in.Status)
				if status == "" || strings.Contains(status, "\n") || len(status) > 200 {
					return "", &core.Refused{Reason: "a status is one non-empty line of at most 200 characters"}
				}
				return update(ctx, func(tx *store.Tx) (string, error) {
					s, err := f.inGroup(tx.Reader(), group, in.Workstream)
					if err != nil {
						return "", err
					}
					if s.Kind != string(machine.Workstream) {
						return "", &core.Refused{Reason: "only a workstream has a status"}
					}
					_, _, err = f.saveWorkstream(tx, s.ID, func(d *WorkstreamData) { d.Status = status })
					return "The status is set.", err
				})
			},
		},
	}
}

func (f *Factory) registerManager() {
	f.Turns.Register(turns.Type{Name: "manage", Role: "manager", Web: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		var (
			group store.Subject
			files map[string]string
			b     strings.Builder
		)
		err := f.Store.View(ctx, func(r *store.Reader) (err error) {
			if group, err = r.Subject(turn.Subject); err != nil {
				return err
			}
			if files, err = f.managerView(r, group); err != nil {
				return err
			}
			open, err := r.OpenDecisions()
			if err != nil {
				return err
			}
			var mine, owners strings.Builder
			for _, d := range open {
				if d.Workgroup != group.ID {
					continue
				}
				subject := "the workgroup"
				if s, err := r.Subject(d.Subject); err == nil && s.ID != group.ID {
					subject = fmt.Sprintf("%s `%s` (%s)", s.Kind, s.ID, s.Name)
				}
				switch d.Answerer {
				case string(machine.AnswerManager):
					renderDecision(&mine, d, subject)
				case string(machine.AnswerOwner):
					fmt.Fprintf(&owners, "- `%s` (%s) on %s: %s\n", d.ID, d.Kind, subject, d.Question)
				}
			}
			section(&b, "Decisions that wait on you", mine.String())
			section(&b, "Decisions that wait on the owner", owners.String())
			return nil
		})
		if err != nil {
			return turns.Prepared{}, err
		}
		section(&b, "What this turn is for", firstNonEmpty(turn.Note, "Answer or pass each decision that waits on you."))
		view, release, err := f.FilesView(turn, files)
		if err != nil {
			return turns.Prepared{}, err
		}
		tools := f.managerTools(group, turn)
		if turn.BudgetChange != "" {
			section(&b, "Budget adjustment already applied for this message", turn.BudgetChange)
		} else if turn.Cause == "owner" && strings.HasPrefix(turn.Note, ownerWrote) {
			tools = append(tools, f.budgetTool(group, turn))
		}
		_ = f.Store.View(ctx, func(r *store.Reader) error {
			tools = append(tools, f.MemoryTools(group.Project)...)
			return nil
		})
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: tools}, nil
	}})
}
