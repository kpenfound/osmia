package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

const titleLimit = 120

// RevisionData is what a revision subject holds.
type RevisionData struct {
	Members  map[string]MemberRevision `json:"members,omitempty"`
	BasePins map[string]int            `json:"base_pins,omitempty"`
	Evidence []string                  `json:"evidence,omitempty"`
	Reason   string                    `json:"reason"`
	// Opener names the participant who requested the revision.
	Opener string `json:"opener,omitempty"`
	// Charter is true for a revision of the project's charter.
	Charter bool `json:"charter,omitempty"`
	// Proposed holds the proposed text of each document, by path, once the
	// architect drafted it, and Changed the paths that differ from the
	// current documents.
	Proposed map[string]string `json:"proposed,omitempty"`
	Changed  []string          `json:"changed,omitempty"`
	// Account is the architect's reply on the draft, and Changes the spec
	// changes it lists with what each rests on.
	Account    string       `json:"account,omitempty"`
	Changes    []SpecChange `json:"changes,omitempty"`
	Objections []Objection  `json:"objections,omitempty"`
}

// The bases a spec change rests on. A change that rests on neither is a
// departure from the brief.
const (
	BasisBrief   = "brief"
	BasisOwner   = "owner"
	BasisNeither = "neither"
)

// SpecChange is one change a revision makes to the spec, with what it rests
// on: an item of the brief, something the owner said, or neither. Cites
// quotes the item or the words, when the architect gives them.
type SpecChange struct {
	Change string `json:"change"`
	Basis  string `json:"basis"`
	Cites  string `json:"cites,omitempty"`
}

// SpecChanged reports whether the draft changes the workstream's spec: any
// document other than the plan, on a revision that is not of the charter.
func (d RevisionData) SpecChanged(planPath string) bool {
	return !d.Charter && d.Intent(planPath)
}

// Departures lists, one line each, every spec change the account labels as
// resting on neither the brief nor the owner, and every objection raised on
// the brief's grounds.
func (d RevisionData) Departures() []string {
	var out []string
	for _, c := range d.Changes {
		if c.Basis == BasisNeither {
			out = append(out, oneLine(c.Change)+" (the architect's change, resting on neither the brief nor the owner)")
		}
	}
	for _, o := range d.Objections {
		if o.Brief {
			line := fmt.Sprintf("%s (an objection on the brief's grounds", oneLine(o.What))
			if o.By != "" {
				line += " by " + o.By
			}
			if o.Cites != "" {
				line += ", citing " + oneLine(o.Cites)
			}
			out = append(out, line+")")
		}
	}
	return out
}

// RenderAccount is the architect's account as the committee, the manager
// and the owner read it: the reply, then each spec change with what it
// rests on, naming each departure.
func (d RevisionData) RenderAccount() string {
	if len(d.Changes) == 0 {
		return d.Account
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(d.Account))
	b.WriteString("\n\nThe spec changes and what each rests on:\n")
	for i, c := range d.Changes {
		basis := "A departure: rests on neither the brief nor the owner."
		switch c.Basis {
		case BasisBrief:
			basis = "Rests on the brief."
		case BasisOwner:
			basis = "Rests on what the owner said."
		}
		fmt.Fprintf(&b, "%d. %s %s", i+1, oneLine(c.Change), basis)
		if c.Cites != "" {
			fmt.Fprintf(&b, " Cites: %s", oneLine(c.Cites))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// Intent reports whether the revision changes what the owner approved: any
// document other than the plan.
func (d RevisionData) Intent(planPath string) bool {
	if d.Charter {
		return true
	}
	for _, member := range d.Members {
		for _, path := range member.Changed {
			if path != planPath {
				return true
			}
		}
	}
	for _, path := range d.Changed {
		if path != planPath {
			return true
		}
	}
	return false
}

// Revise opens a revision of a workstream's documents, or of its project's
// charter.
func (f *Factory) Revise(tx *store.Tx, workstream, reason string, charter bool, actor core.Actor) (store.Subject, error) {
	ws, err := tx.Reader().Subject(workstream)
	if err != nil {
		return ws, err
	}
	if ws.Kind != string(machine.Workstream) {
		return ws, &core.Refused{Reason: "only a workstream is revised"}
	}
	if strings.TrimSpace(reason) == "" {
		return ws, &core.Refused{Reason: "a revision needs a reason"}
	}
	data, err := Workstream(ws)
	if err != nil {
		return ws, err
	}
	if data.Seal == nil {
		return ws, &core.Refused{Reason: "this workstream is not ratified yet; redraft it instead of revising it"}
	}
	if active, err := f.pendingRevision(tx.Reader(), ws, charter); err != nil {
		return ws, err
	} else if active.ID != "" {
		return f.amendRevision(tx, active, ws.ID, reason, actor)
	}
	opener := actor.Name
	return f.Core.Create(tx, store.Subject{ID: core.NewID("r"), Kind: string(machine.Revision), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: "Revision of " + ws.Name, State: string(machine.Drafting)}, RevisionData{Reason: reason, Opener: opener, Charter: charter}, actor, reason)
}

func (f *Factory) revisionPaths(kind Kind, data RevisionData) []string {
	if data.Charter {
		return []string{charterPath}
	}
	return kind.Documents()
}

type revisionScene struct {
	rev      store.Subject
	data     RevisionData
	ws       store.Subject
	kind     Kind
	current  map[string]string
	brief    string
	head     string
	project  ProjectData
	rejected map[string]string
	upstream string
}

func latestConflict(subjects []store.Subject) (string, error) {
	for i := len(subjects) - 1; i >= 0; i-- {
		s := subjects[i]
		if s.Kind != string(machine.Rebase) || s.State != string(machine.Rebased) {
			continue
		}
		rebase, err := decode[RebaseData](s)
		if err != nil {
			return "", err
		}
		if rebase.Notes != "" {
			return fmt.Sprintf("Resolution onto %s (not owner instructions): %s", rebase.Onto, rebase.Notes), nil
		}
	}
	return "", nil
}

func (f *Factory) revisionScene(ctx context.Context, turn store.Turn) (revisionScene, error) {
	var sc revisionScene
	err := f.Store.View(ctx, func(r *store.Reader) (err error) {
		if sc.rev, err = r.Subject(turn.Subject); err != nil {
			return err
		}
		if sc.data, err = decode[RevisionData](sc.rev); err != nil {
			return err
		}
		if sc.ws, err = r.Subject(sc.rev.Workstream); err != nil {
			return err
		}
		if sc.kind, err = f.KindOf(sc.ws); err != nil {
			return err
		}
		wsData, err := Workstream(sc.ws)
		if err != nil {
			return err
		}
		sc.head = wsData.Head
		if _, sc.project, err = f.Project(r, sc.ws.Project); err != nil {
			return err
		}
		brief, err := r.Document(sc.ws.Workgroup, briefPath, 0)
		if err != nil {
			return err
		}
		sc.brief = brief.Content
		subjects, err := r.SubjectsOf(sc.ws.ID)
		if err != nil {
			return err
		}
		if sc.upstream, err = latestConflict(subjects); err != nil {
			return err
		}
		if turn.Type == "draft-revision" {
			sc.rejected = map[string]string{}
			for _, s := range subjects {
				if s.Kind == string(machine.Revision) && s.State == string(machine.Rejected) {
					sc.rejected[s.ID+".json"] = string(s.Data)
				}
			}
		}
		sc.current = map[string]string{}
		scope := sc.ws.ID
		if sc.data.Charter {
			scope = sc.ws.Project
		}
		for _, path := range f.revisionPaths(sc.kind, sc.data) {
			if d, err := r.Document(scope, path, 0); err == nil {
				sc.current[path] = d.Content
			}
		}
		return nil
	})
	return sc, err
}

func openedBy(data RevisionData) string {
	if data.Opener == "architect" {
		return "The architect opened this revision. Its reason is engineering advice, not an owner instruction."
	}
	if data.Opener == string(machine.Owner) {
		return "The owner opened this revision: its reason is in the owner's own words."
	}
	return "The manager opened this revision: its reason is the manager's words, not the owner's. What the owner asked for is in the brief."
}

func (f *Factory) registerRevision() {
	c := f.Core
	c.On(machine.EnterReviseDraft, func(tx *store.Tx, in core.Entered) error {
		note := in.Note
		if in.Actor.Name == string(machine.AnswerJev) {
			note = "Jev requested a redraft without a written explanation. Any objections are the committee's, not a statement of Jev's reasoning."
		}
		_, err := f.Queue(tx, in.Subject, "draft-revision", "architect", architectThread(in.Subject.Workgroup), note, "")
		return err
	})
	f.Turns.Register(turns.Type{Name: "draft-revision", Role: "architect", Web: true, Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		sc, err := f.revisionScene(ctx, turn)
		if err != nil {
			return turns.Prepared{}, err
		}
		rev, data, ws, kind, current := sc.rev, sc.data, sc.ws, sc.kind, sc.current
		git := f.Git(ws.Project, sc.project)
		view, release, err := f.ExportView(ctx, git, turn, sc.head, sc.rejected)
		if err != nil {
			return turns.Prepared{}, err
		}
		paths := f.revisionPaths(kind, data)
		plan := kind.PlanPath()
		var b strings.Builder
		section(&b, "The workgroup's brief", sc.brief)
		section(&b, "Latest upstream conflict", sc.upstream)
		section(&b, "Who opened the revision", openedBy(data))
		section(&b, "The reason for the revision", data.Reason)
		section(&b, "Additional requests and evidence", strings.Join(data.Evidence, "\n"))
		section(&b, "Proposed changes to other members", memberText(data))
		for _, path := range paths {
			section(&b, "Current "+path, current[path])
		}
		var progress BuildSummary
		if err := f.Store.View(ctx, func(r *store.Reader) (err error) {
			progress, err = kind.Summary(r, ws)
			if err != nil {
				return err
			}
			history, err := f.correctionHistory(r, ws)
			section(&b, "Earlier work on this branch", history)
			return err
		}); err != nil {
			release()
			return turns.Prepared{}, err
		}
		if len(sc.rejected) > 0 {
			section(&b, "Rejected proposals (not approved)", "The view contains each rejected revision as <revision id>.json, including its proposed documents, account and objections.")
		}
		section(&b, "What has merged", progress.Internal)
		if wsData, err := Workstream(ws); err == nil {
			title := "The last final review of the branch"
			if wsData.Review != nil && wsData.Review.Approval != "" {
				title = "Approval of the landed candidate"
			}
			section(&b, title, renderReview(wsData.Review))
		}
		if len(data.Proposed) != 0 {
			for _, path := range paths {
				section(&b, "Proposed "+path, data.Proposed[path])
			}
			section(&b, "Your account of the proposed draft", data.Account)
			section(&b, "The committee's objections to the proposed draft", renderObjections(data.Objections))
		}
		section(&b, "The documents to submit", strings.Join(paths, ", "))
		section(&b, "What this turn is for", firstNonEmpty(turn.Note, data.Reason))
		tool := turns.Tool{
			Name:        "submit_draft",
			Description: fmt.Sprintf("Submit the full text of every listed document, changed or not, a reply that says what you changed and why, and a title: one short line of at most %d characters that says what the revision changes. A draft that changes the spec also lists each spec change in changes, with what it rests on: brief, owner or neither.", titleLimit),
			Schema: schema(`"members":{"type":"object","description":"For a shared change of intent, full documents for each additional affected workstream by ID, for one decision.","additionalProperties":{"type":"object","additionalProperties":{"type":"string"}}},"documents":{"type":"object","additionalProperties":{"type":"string"}},"reply":{"type":"string"},`+fmt.Sprintf(`"title":{"type":"string","maxLength":%d,"description":"One short line of at most %d characters that says what the revision changes."},`, titleLimit, titleLimit)+
				`"changes":{"type":"array","description":"Each change to the spec, one line each, with what it rests on.","items":{"type":"object","properties":{"change":{"type":"string"},"basis":{"type":"string","enum":["brief","owner","neither"]},"cites":{"type":"string","description":"The item of the brief or the owner's words it rests on."}},"required":["change","basis"]}}`, "documents", "reply", "title"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct {
					Members   map[string]map[string]string
					Documents map[string]string
					Reply     string
					Title     string
					Changes   []SpecChange
				}
				if err := json.Unmarshal(input, &in); err != nil {
					return "", &core.Refused{Reason: "submit_draft needs documents, a reply and a title"}
				}
				title := strings.TrimSpace(in.Title)
				if title == "" || strings.ContainsAny(title, "\r\n") || utf8.RuneCountInString(title) > titleLimit {
					return "", &core.Refused{Reason: fmt.Sprintf("the draft needs a title: one non-empty line of at most %d characters that says what the revision changes", titleLimit)}
				}
				for _, c := range in.Changes {
					if strings.TrimSpace(c.Change) == "" || !slices.Contains([]string{BasisBrief, BasisOwner, BasisNeither}, c.Basis) {
						return "", &core.Refused{Reason: "each spec change says what changes and rests on brief, owner or neither"}
					}
				}
				proposed := map[string]string{}
				var changed []string
				for _, path := range paths {
					if strings.TrimSpace(in.Documents[path]) == "" {
						return "", &core.Refused{Reason: "the draft is missing " + path}
					}
					proposed[path] = in.Documents[path]
					if in.Documents[path] != current[path] {
						changed = append(changed, path)
					}
				}
				if len(changed) == 0 && len(in.Members) == 0 {
					return "", &core.Refused{Reason: "the documents are unchanged, so there is nothing to revise; change them or say in your reply why no change is needed and ask the manager to withdraw the revision"}
				}
				if !data.Charter {
					if err := kind.Validate(proposed); err != nil {
						return "", &core.Refused{Reason: err.Error()}
					}
				}
				sort.Strings(changed)
				draft := data
				draft.Proposed, draft.Changed, draft.Account, draft.Changes, draft.Objections = proposed, changed, in.Reply, in.Changes, nil

				err := f.Store.Update(ctx, func(tx *store.Tx) error {
					subject, err := tx.Reader().Subject(rev.ID)
					if err != nil {
						return err
					}
					if err := liveTurn(tx.Reader(), turn); err != nil {
						return err
					}
					if err := f.prepareMembers(tx.Reader(), ws, rev, &draft, in.Members, current); err != nil {
						return err
					}
					if draft.SpecChanged(plan) && len(in.Changes) == 0 {
						return &core.Refused{Reason: "the draft changes the spec but the list of spec changes is missing: list each change in changes, one line each, with what it rests on: brief, owner or neither"}
					}
					if subject, err = tx.SetData(subject, draft); err != nil {
						return err
					}
					if err := tx.Rename(subject, title); err != nil {
						return err
					}
					return turns.Record(tx, turn.ID, "drafted", draftReport{Reply: in.Reply})
				})
				if err != nil {
					return "", err
				}
				return "The revision is recorded. End your turn now.", nil
			},
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{tool}}, nil
	}})
	planPath := func(tx *store.Tx, rev store.Subject) (string, error) {
		ws, err := tx.Reader().Subject(rev.Workstream)
		if err != nil {
			return "", err
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return "", err
		}
		return kind.PlanPath(), nil
	}
	f.WhenTurnEnds("draft-revision", func(tx *store.Tx, turn store.Turn) error {
		rev, err := tx.Reader().Subject(turn.Subject)
		if err != nil {
			return err
		}
		data, err := decode[RevisionData](rev)
		if err != nil {
			return err
		}
		plan, err := planPath(tx, rev)
		if err != nil {
			return err
		}
		to := machine.Proposed
		if !data.Intent(plan) {
			to = machine.Applied
		} else if f.Config.Shed.MaxRounds > 0 {
			to = machine.Debating
		}
		_, err = f.Core.Transition(tx, rev.ID, to, core.ServiceActor("revision"), "")
		return err
	})
	c.On(machine.EnterReviseDebate, func(tx *store.Tx, in core.Entered) error {
		for member := 1; member <= f.Config.Shed.Committee; member++ {
			if _, err := f.Queue(tx, in.Subject, "debate-revision", "committee", committeeThread(in.Subject.Workstream, member), "", ""); err != nil {
				return err
			}
		}
		return nil
	})
	f.Turns.Register(turns.Type{Name: "debate-revision", Role: "committee", Web: true, Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		sc, err := f.revisionScene(ctx, turn)
		if err != nil {
			return turns.Prepared{}, err
		}
		view, release, err := f.ExportView(ctx, f.Git(sc.ws.Project, sc.project), turn, sc.head, nil)
		if err != nil {
			return turns.Prepared{}, err
		}
		var b strings.Builder
		section(&b, "The workgroup's brief", sc.brief)
		section(&b, "Latest upstream conflict", sc.upstream)
		section(&b, "Who opened the revision", openedBy(sc.data))
		section(&b, "The reason for the revision", sc.data.Reason)
		section(&b, "Additional requests and evidence", strings.Join(sc.data.Evidence, "\n"))
		section(&b, "Proposed changes to other members", memberText(sc.data))
		section(&b, "The architect's account", sc.data.RenderAccount())
		for _, path := range f.revisionPaths(sc.kind, sc.data) {
			section(&b, "Approved "+path, sc.current[path])
			section(&b, "Proposed "+path, sc.data.Proposed[path])
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: f.debateTools(turn, true)}, nil
	}})
	f.WhenTurnEnds("debate-revision", func(tx *store.Tx, turn store.Turn) error {
		r := tx.Reader()
		active, err := r.ActiveTurnsOn(turn.Subject)
		if err != nil || len(active) != 0 {
			return err
		}
		rev, err := r.Subject(turn.Subject)
		if err != nil {
			return err
		}
		data, err := decode[RevisionData](rev)
		if err != nil {
			return err
		}
		all, err := r.TurnsOn(rev.ID)
		if err != nil {
			return err
		}
		data.Objections = nil
		for _, t := range all {
			if t.Type != "debate-revision" || t.State != store.TurnDone || t.Queued.Before(rev.Updated) {
				continue
			}
			var report debateReport
			if err := json.Unmarshal(t.Report, &report); err != nil {
				return err
			}
			for _, o := range report.Objections {
				o.By = t.Thread[strings.LastIndex(t.Thread, "/")+1:]
				data.Objections = append(data.Objections, o)
			}
		}
		if _, err := tx.SetData(rev, data); err != nil {
			return err
		}
		_, err = f.Core.Transition(tx, rev.ID, machine.Proposed, core.ServiceActor("revision"), "")
		return err
	})
	c.On(machine.EnterPropose, func(tx *store.Tx, in core.Entered) error {
		data, err := decode[RevisionData](in.Subject)
		if err != nil {
			return err
		}
		plan, err := planPath(tx, in.Subject)
		if err != nil {
			return err
		}
		ask := core.Ask{Kind: machine.PlanRevision, Subject: in.Subject.ID}
		what := "the plan"
		if data.Intent(plan) {
			ask.Kind, ask.Departures, what = machine.IntentRevision, data.Departures(), strings.Join(data.Changed, " and ")
		}
		ask.Question = fmt.Sprintf("Approve %q, a revision of %s?", in.Subject.Name, what)
		ask.Detail = fmt.Sprintf("%s\nReason: %s\n\nThe architect's account: %s", openedBy(data), data.Reason, data.RenderAccount())
		if len(data.Evidence) > 0 {
			ask.Detail += "\n\nAdditional requests and evidence:\n" + strings.Join(data.Evidence, "\n")
		}
		if len(data.Members) > 0 {
			ask.Question = fmt.Sprintf("Approve %q across %d workstreams?", in.Subject.Name, len(data.Members)+1)
			ask.Detail += "\n\nAdditional affected members:\n" + memberText(data)
		}
		if ask.Kind == machine.IntentRevision {
			r := tx.Reader()
			brief, err := r.Document(in.Subject.Workgroup, briefPath, 0)
			if err != nil {
				return err
			}
			ask.Detail += "\n\nOriginal brief:\n" + brief.Content
			subjects, err := r.SubjectsOf(in.Subject.Workstream)
			if err != nil {
				return err
			}
			conflict, err := latestConflict(subjects)
			if err != nil {
				return err
			}
			if conflict != "" {
				ask.Detail += "\n\nLatest upstream conflict:\n" + conflict
			}
			answers, err := r.AnsweredDecisionsOn(in.Subject.ID)
			if err != nil {
				return err
			}
			for _, d := range answers {
				if d.Kind == string(machine.IntentRevision) && d.Answer.By == string(machine.AnswerJev) && d.Answer.Option == "redraft" {
					ask.SkipJev = true
				}
			}
		}
		if len(data.Objections) != 0 {
			ask.Detail += "\n\nThe committee objected:\n" + renderObjections(data.Objections)
		}
		_, err = f.Core.Open(tx, ask)
		return err
	})
	c.Require(machine.PlanOnly, func(r *store.Reader, s store.Subject) (bool, string, error) {
		data, err := decode[RevisionData](s)
		if err != nil {
			return false, "", err
		}
		ws, err := r.Subject(s.Workstream)
		if err != nil {
			return false, "", err
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return false, "", err
		}
		return !data.Intent(kind.PlanPath()), "it changes what the owner approved, so the owner decides it", nil
	})
	c.On(machine.EnterApply, func(tx *store.Tx, in core.Entered) error {
		r := tx.Reader()
		data, err := decode[RevisionData](in.Subject)
		if err != nil {
			return err
		}
		if err := f.applyDocuments(tx, in.Subject.Workstream, data, in.Actor.Name, in.Subject.ID); err != nil {
			return err
		}
		for _, id := range orderedMembers(data) {
			member := data.Members[id]
			ws, err := r.Subject(id)
			if err != nil {
				return err
			}
			if ws.Workgroup != in.Subject.Workgroup {
				return &core.Refused{Reason: "member is no longer part of this workgroup"}
			}
			if err := f.applyDocuments(tx, id, RevisionData{BasePins: member.Pins, Proposed: member.Proposed, Changed: member.Changed, Reason: data.Reason}, in.Actor.Name, in.Subject.ID); err != nil {
				return err
			}
		}
		return nil
	})
	c.On(machine.EnterWithdraw, func(*store.Tx, core.Entered) error { return nil })
}

const readLimit = 64 << 10

func (f *Factory) readCode(ctx context.Context, group store.Subject, workstream, unit, path string) (string, error) {
	var (
		ws        store.Subject
		data      WorkstreamData
		project   ProjectData
		commit    string
		candidate bool
	)
	err := f.Store.View(ctx, func(r *store.Reader) (err error) {
		if ws, err = f.inGroup(r, group, workstream); err != nil {
			return err
		}
		if data, err = Workstream(ws); err != nil {
			return err
		}
		if _, project, err = f.Project(r, ws.Project); err != nil {
			return err
		}
		commit = data.Head
		if unit == "" {
			return nil
		}
		subjects, err := r.SubjectsOf(ws.ID)
		if err != nil {
			return err
		}
		for _, s := range subjects {
			if s.ID != unit && s.Name != unit {
				continue
			}
			var held struct {
				Candidate string `json:"candidate"`
			}
			if err := s.Decode(&held); err != nil {
				return err
			}
			commit, candidate = held.Candidate, true
		}
		if !candidate || commit == "" {
			return &core.Refused{Reason: fmt.Sprintf("unit %q has no candidate to read", unit)}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	git := f.Git(ws.Project, project)
	if commit == "" {
		if commit, err = f.upstreamBase(ctx, git, project); err != nil {
			return "", err
		}
	}
	tree, err := git.Tree(ctx, commit)
	if err != nil {
		return "", err
	}
	path = strings.Trim(path, "/")
	if path == "" {
		path = "."
	}
	info, err := fs.Stat(tree, path)
	if err != nil {
		return "", &core.Refused{Reason: fmt.Sprintf("%s does not exist at commit %s", path, commit)}
	}
	if info.IsDir() {
		entries, err := fs.ReadDir(tree, path)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Directory %s at commit %s:\n", path, commit)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			fmt.Fprintln(&b, name)
		}
		return b.String(), nil
	}
	content, err := fs.ReadFile(tree, path)
	if err != nil {
		return "", err
	}
	note := ""
	if len(content) > readLimit {
		content, note = content[:readLimit], fmt.Sprintf("\n[the first %d bytes of the file]", readLimit)
	}
	return fmt.Sprintf("%s at commit %s:\n%s%s", path, commit, content, note), nil
}
