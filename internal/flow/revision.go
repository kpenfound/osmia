package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// RevisionData is what a revision subject holds.
type RevisionData struct {
	Reason string `json:"reason"`
	// Charter is true for a revision of the project's charter.
	Charter bool `json:"charter,omitempty"`
	// Proposed holds the proposed text of each document, by path, once the
	// architect drafted it, and Changed the paths that differ from the
	// current documents.
	Proposed   map[string]string `json:"proposed,omitempty"`
	Changed    []string          `json:"changed,omitempty"`
	Account    string            `json:"account,omitempty"`
	Objections []Objection       `json:"objections,omitempty"`
}

// Intent reports whether the revision changes what the owner approved: any
// document other than the plan.
func (d RevisionData) Intent(planPath string) bool {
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
	return f.Core.Create(tx, store.Subject{ID: core.NewID("r"), Kind: string(machine.Revision), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: firstLine(reason), State: string(machine.Drafting)}, RevisionData{Reason: reason, Charter: charter}, actor, reason)
}

func (f *Factory) revisionPaths(kind Kind, data RevisionData) []string {
	if data.Charter {
		return []string{charterPath}
	}
	return kind.Documents()
}

func (f *Factory) revisionContext(ctx context.Context, turn store.Turn) (rev store.Subject, data RevisionData, ws store.Subject, kind Kind, current map[string]string, head string, projectID string, project ProjectData, err error) {
	err = f.Store.View(ctx, func(r *store.Reader) (err error) {
		if rev, err = r.Subject(turn.Subject); err != nil {
			return err
		}
		if data, err = decode[RevisionData](rev); err != nil {
			return err
		}
		if ws, err = r.Subject(rev.Workstream); err != nil {
			return err
		}
		if kind, err = f.KindOf(ws); err != nil {
			return err
		}
		wsData, err := Workstream(ws)
		if err != nil {
			return err
		}
		head, projectID = wsData.Head, ws.Project
		if _, project, err = f.Project(r, ws.Project); err != nil {
			return err
		}
		current = map[string]string{}
		scope := ws.ID
		if data.Charter {
			scope = ws.Project
		}
		for _, path := range f.revisionPaths(kind, data) {
			if d, err := r.Document(scope, path, 0); err == nil {
				current[path] = d.Content
			}
		}
		return nil
	})
	return
}

func (f *Factory) registerRevision() {
	c := f.Core
	c.On(machine.EnterReviseDraft, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "draft-revision", "architect", architectThread(in.Subject.Workstream), in.Note, "")
		return err
	})
	f.Turns.Register(turns.Type{Name: "draft-revision", Role: "architect", Web: true, Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		rev, data, ws, kind, current, head, projectID, project, err := f.revisionContext(ctx, turn)
		if err != nil {
			return turns.Prepared{}, err
		}
		git := f.Git(projectID, project)
		view, release, err := f.ExportView(ctx, git, turn, head, nil)
		if err != nil {
			return turns.Prepared{}, err
		}
		paths := f.revisionPaths(kind, data)
		var b strings.Builder
		section(&b, "The reason for the revision", data.Reason)
		for _, path := range paths {
			section(&b, "Current "+path, current[path])
		}
		var progress string
		if err := f.Store.View(ctx, func(r *store.Reader) (err error) { progress, err = kind.Summary(r, ws); return }); err != nil {
			release()
			return turns.Prepared{}, err
		}
		section(&b, "What has merged", progress)
		if wsData, err := Workstream(ws); err == nil {
			section(&b, "The last final review of the branch", renderReview(wsData.Review))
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
			Description: "Submit the full text of every listed document, changed or not, and a reply that says what you changed and why.",
			Schema:      schema(`"documents":{"type":"object","additionalProperties":{"type":"string"}},"reply":{"type":"string"}`, "documents", "reply"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct {
					Documents map[string]string
					Reply     string
				}
				if err := json.Unmarshal(input, &in); err != nil {
					return "", &core.Refused{Reason: "submit_draft needs documents and a reply"}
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
				if len(changed) == 0 {
					return "", &core.Refused{Reason: "the documents are unchanged, so there is nothing to revise; change them or say in your reply why no change is needed and ask the manager to withdraw the revision"}
				}
				if !data.Charter {
					if err := kind.Validate(proposed); err != nil {
						return "", &core.Refused{Reason: err.Error()}
					}
				}
				sort.Strings(changed)
				err := f.Store.Update(ctx, func(tx *store.Tx) error {
					subject, err := tx.Reader().Subject(rev.ID)
					if err != nil {
						return err
					}
					data.Proposed, data.Changed, data.Account, data.Objections = proposed, changed, in.Reply, nil
					if _, err := tx.SetData(subject, data); err != nil {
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
		if data.Intent(plan) && f.Config.Shed.MaxRounds > 0 {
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
		_, data, _, kind, current, head, projectID, project, err := f.revisionContext(ctx, turn)
		if err != nil {
			return turns.Prepared{}, err
		}
		view, release, err := f.ExportView(ctx, f.Git(projectID, project), turn, head, nil)
		if err != nil {
			return turns.Prepared{}, err
		}
		var b strings.Builder
		section(&b, "The reason for the revision", data.Reason)
		section(&b, "The architect's account", data.Account)
		for _, path := range f.revisionPaths(kind, data) {
			section(&b, "Approved "+path, current[path])
			section(&b, "Proposed "+path, data.Proposed[path])
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: f.debateTools(turn)}, nil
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
		kind := machine.PlanRevision
		what := "the plan"
		if data.Intent(plan) {
			kind, what = machine.IntentRevision, strings.Join(data.Changed, " and ")
		}
		detail := fmt.Sprintf("Reason: %s\n\nThe architect's account: %s", data.Reason, data.Account)
		if len(data.Objections) != 0 {
			detail += "\n\nThe committee objected:\n" + renderObjections(data.Objections)
		}
		_, err = f.Core.Open(tx, core.Ask{Kind: kind, Subject: in.Subject.ID, Question: fmt.Sprintf("Approve the revision of %s for %q?", what, in.Subject.Name), Detail: detail})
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
		ws, err := r.Subject(in.Subject.Workstream)
		if err != nil {
			return err
		}
		scope := ws.ID
		if data.Charter {
			scope = ws.Project
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return err
		}
		plan := kind.PlanPath()
		pins := map[string]int{}
		for _, path := range data.Changed {
			doc, err := tx.PutDocument(scope, path, data.Proposed[path], "architect", -1)
			if err != nil {
				return err
			}
			pins[path] = doc.Revision
			if data.Charter || path != plan && strings.HasSuffix(path, ".md") {
				f.remember(tx, ws, firstNonEmpty(path, "charter"), fmt.Sprintf("Revision of %s approved by the %s: %s", path, in.Actor.Name, data.Reason), data.Proposed[path])
			}
		}
		if data.Charter {
			return nil
		}
		ws, _, err = f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) {
			for path, revision := range pins {
				d.Seal.Pins[path] = revision
			}
			d.Direct = false
		})
		if err != nil {
			return err
		}
		if err := kind.Revised(tx, ws); err != nil {
			return err
		}
		if ws.State == string(machine.Building) {
			if err := f.ensureEdges(tx, ws); err != nil {
				return err
			}
		}
		if ws.State == string(machine.Assembled) || ws.State == string(machine.Delivered) {
			_, err = f.Core.Transition(tx, ws.ID, machine.Building, core.ServiceActor("revision"), "A revision was applied: "+data.Reason)
			return err
		}
		return f.Advance(tx, ws.ID)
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
