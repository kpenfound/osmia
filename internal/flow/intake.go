package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/kpenfound/agentcore/vcs"
	hearsay "github.com/kpenfound/hearsay/client"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

const (
	briefPath      = "brief.md"
	charterPath    = "charter.md"
	transcriptPath = "design-transcript.md"
)

// HandIn is one piece of work handed to the factory.
type HandIn struct {
	// Key identifies the hand-in: handing in the same key again returns the
	// workgroup the first one made.
	Key        string   `json:"key"`
	Projects   []string `json:"projects"`
	Brief      string   `json:"brief"`
	Title      string   `json:"title,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	SkipDebate bool     `json:"skip_debate,omitempty"`
	// Direct builds the work straight from the brief: one builder works
	// from it and its one review is the review of the whole, with no
	// architect, debate or ratification. It is for a brief that already
	// says what must be true, as a design session's does. Without it an
	// architect drafts a spec and a plan of units for the owner to ratify.
	// A hand-in to several projects is always planned.
	Direct bool `json:"direct,omitempty"`
	// Base is a workstream of the first project this work builds on. The
	// new workstream starts from its branch and is delivered after it
	// merges.
	Base string `json:"base,omitempty"`
	// References are registered projects the work reads and does not
	// change, such as the service whose API it calls. Every turn of the
	// work that is given a project's code is given theirs beside it.
	References []string `json:"references,omitempty"`
}

func keyed(prefix, key string) string {
	sum := sha256.Sum256([]byte(key))
	return prefix + "_" + hex.EncodeToString(sum[:12])
}

// HandIn creates a workgroup with one workstream per project and starts
// drafting.
func (f *Factory) HandIn(tx *store.Tx, in HandIn) (store.Subject, []store.Subject, error) {
	if strings.TrimSpace(in.Key) == "" {
		return store.Subject{}, nil, &core.Refused{Reason: "a hand-in needs a key and a brief"}
	}
	return f.handIn(tx, in, handInIDs{group: keyed("g", in.Key), member: func(i int, project string) string {
		return keyed("w", fmt.Sprintf("%s/%d/%s", in.Key, i, project))
	}, named: fmt.Sprintf("the key %q", in.Key)})
}

type handInIDs struct {
	group  string
	member func(i int, project string) string
	named  string
}

func startIDs(design string) handInIDs {
	return handInIDs{group: "g_" + design, member: func(i int, _ string) string { return fmt.Sprintf("w_%s_%d", design, i) }, named: "design " + design}
}

func (f *Factory) handIn(tx *store.Tx, in HandIn, ids handInIDs) (store.Subject, []store.Subject, error) {
	if strings.TrimSpace(in.Brief) == "" {
		return store.Subject{}, nil, &core.Refused{Reason: "a hand-in needs a key and a brief"}
	}
	if in.Kind == "" {
		in.Kind = "feature"
	}
	if err := f.fits(in.Kind, in.Projects, in.Base); err != nil {
		return store.Subject{}, nil, err
	}
	r := tx.Reader()
	id := ids.group
	if existing, err := r.Subject(id); err == nil {
		members, err := r.Members(id)
		if err != nil {
			return store.Subject{}, nil, err
		}
		brief, err := r.Document(id, briefPath, 1)
		same := err == nil && brief.Content == in.Brief && len(members) <= len(in.Projects)
		for i, m := range members {
			same = same && i < len(in.Projects) && slices.Contains(in.Projects, m.Project)
		}
		if !same {
			return store.Subject{}, nil, &core.Refused{Reason: fmt.Sprintf("%s was already used for a different hand-in; send the original request again or choose a new key", ids.named)}
		}
		return existing, members, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.Subject{}, nil, err
	}
	if err := registered(r, in.Projects); err != nil {
		return store.Subject{}, nil, err
	}
	if err := registered(r, in.References); err != nil {
		return store.Subject{}, nil, err
	}
	for _, reference := range in.References {
		if slices.Contains(in.Projects, reference) {
			return store.Subject{}, nil, &core.Refused{Reason: fmt.Sprintf("project %s is one the work changes; a reference is a project it only reads", reference)}
		}
	}
	title := handInTitle(in.Title, in.Brief)
	group, err := tx.Create(store.Subject{ID: id, Kind: string(machine.Workgroup), Project: in.Projects[0], Workgroup: id, Name: title, State: string(machine.Open)}, WorkgroupData{Projects: in.Projects, Kind: in.Kind, SkipDebate: in.SkipDebate, References: in.References})
	if err != nil {
		return store.Subject{}, nil, err
	}
	if _, err := tx.PutDocument(id, briefPath, in.Brief, "owner", 0); err != nil {
		return store.Subject{}, nil, err
	}
	if in.Base != "" {
		base, err := r.Subject(in.Base)
		if err != nil || base.Kind != string(machine.Workstream) || base.Project != in.Projects[0] {
			return store.Subject{}, nil, &core.Refused{Reason: fmt.Sprintf("%q is not a workstream of the first project", in.Base)}
		}
	}
	var direct map[string]string
	if in.Direct && len(in.Projects) == 1 && in.Base == "" {
		direct = f.kinds[in.Kind].Direct(title, in.Brief)
	}
	var members []store.Subject
	for i, project := range in.Projects {
		wid := ids.member(i, project)
		state := machine.Handed
		if direct != nil {
			state = machine.Ratified
			for path, text := range direct {
				if _, err := tx.PutDocument(wid, path, text, "service", 0); err != nil {
					return store.Subject{}, nil, err
				}
			}
		}
		member, err := f.Core.Create(tx, store.Subject{ID: wid, Kind: string(machine.Workstream), Project: project, Workgroup: id, Workstream: wid, Name: title, State: string(state)}, WorkstreamData{Kind: in.Kind, Base: base(in, i), Direct: direct != nil}, core.OwnerActor, "")
		if err != nil {
			return store.Subject{}, nil, err
		}
		members = append(members, member)
	}
	return group, members, nil
}

func (f *Factory) fits(kind string, projects []string, base string) error {
	if _, ok := f.kinds[kind]; !ok {
		names := f.Kinds()
		sort.Strings(names)
		return &core.Refused{Reason: fmt.Sprintf("kind %q is not registered; the kinds are %s", kind, strings.Join(names, ", "))}
	}
	if len(projects) == 0 {
		return &core.Refused{Reason: "a hand-in names at least one project"}
	}
	if single, ok := f.kinds[kind].(interface{ SingleProject() bool }); ok && single.SingleProject() && (len(projects) != 1 || base != "") {
		return &core.Refused{Reason: fmt.Sprintf("a %s workstream works in exactly one project and builds on no other workstream", kind)}
	}
	return nil
}

func registered(r *store.Reader, projects []string) error {
	seen := map[string]bool{}
	for _, project := range projects {
		p, err := r.Subject(project)
		if err != nil || p.Kind != string(machine.Project) {
			return &core.Refused{Reason: fmt.Sprintf("%q is not a registered project", project)}
		}
		if seen[project] {
			return &core.Refused{Reason: fmt.Sprintf("project %s is listed twice", p.Name)}
		}
		seen[project] = true
	}
	return nil
}

func base(in HandIn, member int) string {
	if member == 0 {
		return in.Base
	}
	return ""
}

func handInTitle(title, brief string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return firstLine(brief)
}

func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "# "))
		if line != "" {
			if len(line) > 120 {
				line = line[:120]
			}
			return line
		}
	}
	return "untitled"
}

func architectThread(group string) string { return group + "/architect" }

func committeeThread(workstream string, member int) string {
	return fmt.Sprintf("%s/committee-%d", workstream, member)
}

func (f *Factory) saveWorkstream(tx *store.Tx, id string, change func(*WorkstreamData)) (store.Subject, WorkstreamData, error) {
	s, err := tx.Reader().Subject(id)
	if err != nil {
		return s, WorkstreamData{}, err
	}
	data, err := Workstream(s)
	if err != nil {
		return s, data, err
	}
	change(&data)
	s, err = tx.SetData(s, data)
	return s, data, err
}

// Advance steps a building workstream's kind and moves the workstream to
// assembled when the build is complete.
func (f *Factory) Advance(tx *store.Tx, workstream string) error {
	s, err := tx.Reader().Subject(workstream)
	if err != nil {
		return err
	}
	if s.State != string(machine.Building) {
		return nil
	}
	kind, err := f.KindOf(s)
	if err != nil {
		return err
	}
	complete, err := kind.Step(tx, s)
	if err != nil || !complete {
		return err
	}
	_, err = f.Core.Transition(tx, s.ID, machine.Assembled, core.ServiceActor("build"), "")
	return err
}

var slugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// BranchName is the feature branch a seal operation acquires.
func BranchName(s store.Subject) string {
	slug := strings.Trim(slugUnsafe.ReplaceAllString(strings.ToLower(s.Name), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		slug = "work"
	}
	return "osmia/" + slug + "-" + s.ID[max(0, len(s.ID)-6):]
}

type draftReport struct {
	Reply     string `json:"reply,omitempty"`
	Question  string `json:"question,omitempty"`
	Technical bool   `json:"technical,omitempty"`
}

type debateReport struct {
	Objections []Objection `json:"objections,omitempty"`
	Conceded   string      `json:"conceded,omitempty"`
}

type sealResult struct {
	Base             string                     `json:"base"`
	Branch           string                     `json:"branch"`
	References       map[string]string          `json:"references,omitempty"`
	ReferenceSources map[string]ReferenceSource `json:"reference_sources,omitempty"`
}

func schema(properties string, required ...string) json.RawMessage {
	list, _ := json.Marshal(append([]string{}, required...))
	return json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{%s},"required":%s}`, properties, list))
}

// AskTool is the tool a worker role raises a question with. The question
// becomes a decision when the turn ends.
func (f *Factory) AskTool(turn store.Turn) turns.Tool {
	return turns.Tool{
		Name:        "ask",
		Description: "Raise a question you cannot settle from what you were given. Set technical=true for an engineering question for the architect. Other questions go to the manager. Your turn ends here and the answer arrives on a later turn. Ask one self-contained question and say what it blocks.",
		Schema:      schema(`"question":{"type":"string"},"technical":{"type":"boolean"}`, "question"),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct {
				Question  string
				Technical bool
			}
			if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Question) == "" {
				return "", &core.Refused{Reason: "ask needs a question"}
			}
			err := f.Store.Update(ctx, func(tx *store.Tx) error {
				return turns.Record(tx, turn.ID, "asked", draftReport{Question: in.Question, Technical: in.Technical && turn.Role != "architect"})
			})
			if err != nil {
				return "", err
			}
			return "Your question is recorded. End your turn now; the answer arrives on a later turn.", nil
		},
	}
}

// Asked opens the decision of a question a turn raised. It reports whether
// the turn ended with a question.
func (f *Factory) Asked(tx *store.Tx, turn store.Turn) (bool, error) {
	if turn.Outcome != "asked" {
		return false, nil
	}
	var report draftReport
	if err := json.Unmarshal(turn.Report, &report); err != nil {
		return true, err
	}
	_, err := f.Core.Open(tx, core.Ask{Kind: machine.Question, Technical: report.Technical, Subject: turn.Subject, Question: report.Question, Asker: turn.Thread,
		Detail: fmt.Sprintf("Asked by the %s in its %s turn.", turn.Role, turn.Type)})
	return true, err
}

func (f *Factory) documents(r *store.Reader, scope string, paths []string) (map[string]store.Document, error) {
	out := map[string]store.Document{}
	for _, path := range paths {
		d, err := r.Document(scope, path, 0)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[path] = d
	}
	return out, nil
}

func (f *Factory) upstreamBase(ctx context.Context, git *workspace.Git, p ProjectData) (string, error) {
	remote, err := git.Remote(ctx, p.Upstream)
	if err != nil {
		return "", fmt.Errorf("find the remote of %s: %w", p.Upstream, err)
	}
	return git.Fetch(ctx, remote, p.BaseBranch)
}

func section(b *strings.Builder, title, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	fmt.Fprintf(b, "## %s\n\n%s\n\n", title, strings.TrimSpace(body))
}

func (f *Factory) planningContext(ctx context.Context, turn store.Turn) (store.Subject, ProjectData, Kind, *strings.Builder, map[string]store.Document, error) {
	var (
		ws      store.Subject
		project ProjectData
		kind    Kind
		docs    map[string]store.Document
		b       = &strings.Builder{}
	)
	err := f.Store.View(ctx, func(r *store.Reader) (err error) {
		if ws, err = r.Subject(turn.Subject); err != nil {
			return err
		}
		if _, project, err = f.Project(r, ws.Project); err != nil {
			return err
		}
		if kind, err = f.KindOf(ws); err != nil {
			return err
		}
		brief, err := r.Document(ws.Workgroup, briefPath, 0)
		if err != nil {
			return err
		}
		section(b, "The handed brief", brief.Content)
		if charter, err := r.Document(ws.Project, charterPath, 0); err == nil {
			section(b, "The project's charter", charter.Content)
		}
		docs, err = f.documents(r, ws.ID, kind.Documents())
		return err
	})
	return ws, project, kind, b, docs, err
}

func currentDocuments(b *strings.Builder, kind Kind, docs map[string]store.Document) {
	for _, path := range kind.Documents() {
		if d, ok := docs[path]; ok {
			section(b, fmt.Sprintf("Current %s (revision %d)", path, d.Revision), d.Content)
		}
	}
}

func recordDocuments(tx *store.Tx, ws store.Subject, kind Kind, documents map[string]string) error {
	for _, path := range kind.Documents() {
		current, err := tx.Reader().Document(ws.ID, path, 0)
		if err == nil && current.Content == documents[path] {
			continue
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if _, err := tx.PutDocument(ws.ID, path, documents[path], "architect", -1); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) draftMembers(tx *store.Tx, primary store.Subject, members map[string]map[string]string) error {
	r := tx.Reader()
	for _, id := range slices.Sorted(maps.Keys(members)) {
		ws, err := r.Subject(id)
		if err != nil || ws.Workgroup != primary.Workgroup || ws.Kind != string(machine.Workstream) || ws.State != string(machine.Handed) || ws.ID == primary.ID {
			return &core.Refused{Reason: "members must name other undrafted workstreams in this group"}
		}
		if why, err := f.Core.Blocked(r, ws); err != nil {
			return err
		} else if why != "" {
			return &core.Refused{Reason: ws.ID + " " + why}
		}
		active, err := r.ActiveTurnsOn(ws.ID)
		if err != nil {
			return err
		}
		if len(active) != 1 || active[0].State != store.TurnQueued || active[0].Type != "draft" || active[0].Note != "" {
			return &core.Refused{Reason: ws.ID + " has a separate drafting task"}
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return err
		}
		if err := kind.Validate(members[id]); err != nil {
			return &core.Refused{Reason: ws.ID + ": " + err.Error()}
		}
		if err := recordDocuments(tx, ws, kind, members[id]); err != nil {
			return err
		}
		if _, err := f.Core.Transition(tx, id, machine.Sketched, core.ServiceActor("intake"), "Drafted with "+primary.ID); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) submitDraft(turn store.Turn, ws store.Subject, kind Kind, reply bool) turns.Tool {
	properties := `"documents":{"type":"object","additionalProperties":{"type":"string"},"description":"Each document's full text, by path."}`
	required := []string{"documents"}
	if reply {
		properties += `,"reply":{"type":"string","description":"Your answer to each objection, in turn."}`
		required = append(required, "reply")
	} else {
		properties += `,"members":{"type":"object","description":"Submit other undrafted members in the same transaction, keyed by workstream ID, with each member's full document set.","additionalProperties":{"type":"object","additionalProperties":{"type":"string"}}}`
	}
	return turns.Tool{
		Name:        "submit_draft",
		Description: "Submit the full text of every document this workstream needs: " + strings.Join(kind.Documents(), ", ") + ". The service checks them and says what is wrong when it refuses one.",
		Schema:      schema(properties, required...),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct {
				Members   map[string]map[string]string
				Documents map[string]string
				Reply     string
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return "", &core.Refused{Reason: "submit_draft needs documents, an object of path to text"}
			}
			for _, path := range kind.Documents() {
				if strings.TrimSpace(in.Documents[path]) == "" {
					return "", &core.Refused{Reason: "the draft is missing " + path}
				}
			}
			if err := kind.Validate(in.Documents); err != nil {
				return "", &core.Refused{Reason: err.Error()}
			}
			if reply {
				var grown string
				if err := f.Store.View(ctx, func(r *store.Reader) error {
					before, err := f.documents(r, ws.ID, kind.Documents())
					if err != nil {
						return err
					}
					was := map[string]string{}
					for path, d := range before {
						was[path] = d.Content
					}
					grown = kind.Grown(was, in.Documents)
					return nil
				}); err != nil {
					return "", err
				}
				if grown != "" {
					return "", &core.Refused{Reason: "A debate cuts and sharpens a draft and does not enlarge it: " + grown + ". Answer an objection by rewording or removing what it is about. When an objection shows the work needs something the brief did not ask for, say so in your reply and leave it out; the owner decides whether to ask for it."}
				}
			}
			err := f.Store.Update(ctx, func(tx *store.Tx) error {
				if err := liveTurn(tx.Reader(), turn); err != nil {
					return err
				}
				if reply && len(in.Members) != 0 {
					return &core.Refused{Reason: "a debate reply concerns the member under discussion"}
				}
				if err := f.draftMembers(tx, ws, in.Members); err != nil {
					return err
				}
				if err := recordDocuments(tx, ws, kind, in.Documents); err != nil {
					return err
				}
				return turns.Record(tx, turn.ID, "drafted", draftReport{Reply: in.Reply})
			})
			if err != nil {
				return "", err
			}
			return "The documents are recorded. End your turn now.", nil
		},
	}
}

func (f *Factory) registerIntake() {
	c := f.Core

	c.On(machine.EnterDraft, func(tx *store.Tx, in core.Entered) error {
		if _, _, err := f.saveWorkstream(tx, in.Subject.ID, func(d *WorkstreamData) { d.Round, d.Debated, d.Objections, d.Reply = 0, false, nil, "" }); err != nil {
			return err
		}
		_, err := f.Queue(tx, in.Subject, "draft", "architect", architectThread(in.Subject.Workgroup), in.Note, "")
		return err
	})

	f.Turns.Register(turns.Type{Name: "draft", Role: "architect", Web: true, Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		ws, project, kind, b, docs, err := f.planningContext(ctx, turn)
		if err != nil {
			return turns.Prepared{}, err
		}
		git := f.Git(ws.Project, project)
		base, err := f.upstreamBase(ctx, git, project)
		if err != nil {
			return turns.Prepared{}, err
		}
		view, release, err := f.ExportView(ctx, git, turn, base, nil)
		if err != nil {
			return turns.Prepared{}, err
		}
		section(b, "The documents to draft", kind.Guidance())
		currentDocuments(b, kind, docs)
		section(b, "What this turn is for", firstNonEmpty(turn.Note, "Draft the documents from the brief."))
		tools := append([]turns.Tool{f.submitDraft(turn, ws, kind, false), f.AskTool(turn)}, f.MemoryTools(ws.Project)...)
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: tools}, nil
	}})
	f.WhenTurnEnds("draft", func(tx *store.Tx, turn store.Turn) error {
		if asked, err := f.Asked(tx, turn); asked || err != nil {
			return err
		}
		_, err := f.Core.Transition(tx, turn.Subject, machine.Sketched, core.ServiceActor("intake"), "")
		return err
	})

	c.On(machine.EnterShed, func(tx *store.Tx, in core.Entered) error {
		r := tx.Reader()
		group, err := r.Subject(in.Subject.Workgroup)
		if err != nil {
			return err
		}
		data, err := decode[WorkgroupData](group)
		if err != nil {
			return err
		}
		members, err := r.Members(group.ID)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.State == string(machine.Handed) {
				return nil
			}
		}
		if data.SkipDebate || f.Config.Shed.MaxRounds == 0 {
			return f.shedOutcome(tx, group)
		}
		for _, m := range members {
			if m.State != string(machine.Sketched) {
				continue
			}
			if _, err := f.Core.Transition(tx, m.ID, machine.InShed, core.ServiceActor("intake"), ""); err != nil {
				return err
			}
		}
		return nil
	})

	c.On(machine.EnterDebate, func(tx *store.Tx, in core.Entered) error {
		if _, _, err := f.saveWorkstream(tx, in.Subject.ID, func(d *WorkstreamData) {
			d.Epoch, d.Round, d.Debated, d.Objections, d.Reply = in.Subject.Version, 0, false, nil, ""
		}); err != nil {
			return err
		}
		return f.debateRound(tx, in.Subject, in.Note)
	})

	debateType := func(name, role string) turns.Type {
		return turns.Type{Name: name, Role: role, Web: true, Outcome: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
			ws, project, kind, b, docs, err := f.planningContext(ctx, turn)
			if err != nil {
				return turns.Prepared{}, err
			}
			data, err := Workstream(ws)
			if err != nil {
				return turns.Prepared{}, err
			}
			git := f.Git(ws.Project, project)
			base, err := f.upstreamBase(ctx, git, project)
			if err != nil {
				return turns.Prepared{}, err
			}
			view, release, err := f.ExportView(ctx, git, turn, base, nil)
			if err != nil {
				return turns.Prepared{}, err
			}
			currentDocuments(b, kind, docs)
			prepared := turns.Prepared{View: view, Release: release}
			if name == "debate" {
				section(b, "The architect's reply to the last round", data.Reply)
				section(b, "What this turn is for", fmt.Sprintf("This is debate round %d. %s", data.Round, turn.Note))
				prepared.Tools = append(f.debateTools(turn, false), f.MemoryTools(ws.Project)...)
			} else {
				section(b, "The objections of this round", renderObjections(data.Objections))
				prepared.Tools = []turns.Tool{f.submitDraft(turn, ws, kind, true)}
			}
			prepared.Prompt = b.String()
			return prepared, nil
		}}
	}
	f.Turns.Register(debateType("debate", "committee"), debateType("debate-reply", "architect"))

	f.WhenTurnEnds("debate", func(tx *store.Tx, turn store.Turn) error {
		r := tx.Reader()
		active, err := r.ActiveTurnsOn(turn.Subject)
		if err != nil {
			return err
		}
		for _, other := range active {
			if other.Type == "debate" {
				return nil
			}
		}
		ws, err := r.Subject(turn.Subject)
		if err != nil {
			return err
		}
		data, err := Workstream(ws)
		if err != nil {
			return err
		}
		all, err := r.TurnsOn(ws.ID)
		if err != nil {
			return err
		}
		var objections []Objection
		for _, t := range all {
			if t.Type != "debate" || t.State != store.TurnDone || t.Cause != roundCause(data) {
				continue
			}
			var report debateReport
			if err := json.Unmarshal(t.Report, &report); err != nil {
				return err
			}
			for _, o := range report.Objections {
				o.By = t.Thread[strings.LastIndex(t.Thread, "/")+1:]
				objections = append(objections, o)
			}
		}
		if _, _, err := f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) { d.Objections = objections }); err != nil {
			return err
		}
		if len(objections) == 0 {
			return f.debated(tx, ws.ID)
		}
		_, err = f.Queue(tx, ws, "debate-reply", "architect", architectThread(ws.Workgroup), "", roundCause(data))
		return err
	})

	f.WhenTurnEnds("debate-reply", func(tx *store.Tx, turn store.Turn) error {
		var report draftReport
		if err := json.Unmarshal(turn.Report, &report); err != nil {
			return err
		}
		ws, data, err := f.saveWorkstream(tx, turn.Subject, func(d *WorkstreamData) { d.Reply = report.Reply })
		if err != nil {
			return err
		}
		if data.Round >= f.Config.Shed.MaxRounds {
			return f.debated(tx, ws.ID)
		}
		return f.debateRound(tx, ws, "")
	})

	planning := func(to machine.State, from ...machine.State) core.Effect {
		return func(tx *store.Tx, in core.Entered) error {
			return f.eachMember(tx, in.Subject, func(m store.Subject) error {
				if !slices.Contains(from, machine.State(m.State)) {
					return nil
				}
				_, err := f.Core.Transition(tx, m.ID, to, in.Actor, in.Note)
				return err
			})
		}
	}
	c.On(machine.RunRatify, planning(machine.Ratified, machine.Sketched, machine.InShed))
	c.On(machine.RunRedraft, planning(machine.Handed, machine.Handed, machine.Sketched, machine.InShed))
	c.On(machine.RunDebate, planning(machine.InShed, machine.Sketched, machine.InShed))
	c.Liveness(machine.Workstream, awaitsSibling)

	c.On(machine.EnterSeal, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Start(tx, in.Subject, "seal", nil)
		return err
	})
	f.Act("seal", func(ctx context.Context, op store.Operation) (any, error) {
		var ws store.Subject
		var project ProjectData
		var references []reference
		if err := f.Store.View(ctx, func(r *store.Reader) (err error) {
			if ws, err = r.Subject(op.Subject); err != nil {
				return err
			}
			if _, project, err = f.Project(r, ws.Project); err != nil {
				return err
			}
			references, err = f.references(r, ws)
			return err
		}); err != nil {
			return nil, err
		}
		git := f.Git(ws.Project, project)
		base, err := f.upstreamBase(ctx, git, project)
		if err != nil {
			return nil, err
		}
		pinned := map[string]string{}
		sources := map[string]ReferenceSource{}
		for _, ref := range references {
			if err := f.pinReference(ctx, &ref); err != nil {
				return nil, fmt.Errorf("read the reference project %s: %w", ref.name, err)
			}
			pinned[ref.id], sources[ref.id] = ref.commit, ref.source
		}
		if data, err := Workstream(ws); err != nil {
			return nil, err
		} else if data.Base != "" {
			var on WorkstreamData
			err := f.Store.View(ctx, func(r *store.Reader) error {
				upstream, err := r.Subject(data.Base)
				if err == nil {
					on, err = Workstream(upstream)
				}
				return err
			})
			if err == nil && on.Head != "" {
				base = on.Head
			}
		}
		branch := BranchName(ws)
		if _, err := git.Acquire(ctx, vcs.Request{Name: ws.ID, Ref: base, Branch: branch}); err != nil {
			return nil, fmt.Errorf("create the feature branch: %w", err)
		}
		head, _, err := git.Branch(ctx, branch)
		if err != nil {
			return nil, err
		}
		return sealResult{Base: head, Branch: branch, References: pinned, ReferenceSources: sources}, git.Keep(ctx, head)
	}, func(tx *store.Tx, op store.Operation) error {
		var result sealResult
		if err := json.Unmarshal(op.Result, &result); err != nil {
			return err
		}
		r := tx.Reader()
		ws, err := r.Subject(op.Subject)
		if err != nil {
			return err
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return err
		}
		docs, err := f.documents(r, ws.ID, kind.Documents())
		if err != nil {
			return err
		}
		pins := map[string]int{}
		for path, d := range docs {
			pins[path] = d.Revision
		}
		if _, _, err := f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) {
			d.Seal, d.Branch, d.Head = &Seal{Base: result.Base, Pins: pins, References: result.References, ReferenceSources: result.ReferenceSources}, result.Branch, result.Base
			if d.Started.IsZero() {
				limits := f.effectiveBudget(*d)
				d.BudgetUSD, d.BudgetHours = limits.usd, limits.hours
				d.UnlimitedUSD, d.UnlimitedHours = false, false
				d.Started = tx.Now()
			}
		}); err != nil {
			return err
		}
		for path, d := range docs {
			if path != kind.PlanPath() {
				f.remember(tx, ws, path, "Ratified "+path+" of "+ws.Name, d.Content)
			}
		}
		members, err := r.Members(ws.Workgroup)
		if err != nil {
			return err
		}
		if ok, _, err := f.membersSealed(members); err != nil || !ok {
			return err
		}
		for _, m := range members {
			if m.State != string(machine.Ratified) {
				continue
			}
			if _, err := f.Core.Transition(tx, m.ID, machine.Building, core.ServiceActor("seal"), ""); err != nil {
				return err
			}
		}
		return nil
	})
	c.Require(machine.MembersSealed, func(r *store.Reader, s store.Subject) (bool, string, error) {
		members, err := r.Members(s.Workgroup)
		if err != nil {
			return false, "", err
		}
		return f.membersSealed(members)
	})

	c.On(machine.EnterBuild, func(tx *store.Tx, in core.Entered) error {
		if err := f.ensureEdges(tx, in.Subject); err != nil {
			return err
		}
		return f.Advance(tx, in.Subject.ID)
	})
	c.Require(machine.BuildSettled, func(r *store.Reader, s store.Subject) (bool, string, error) {
		kind, err := f.KindOf(s)
		if err != nil {
			return false, "", err
		}
		return kind.Settled(r, s)
	})
	c.Require(machine.WorkLeft, func(r *store.Reader, s store.Subject) (bool, string, error) {
		kind, err := f.KindOf(s)
		if err != nil {
			return false, "", err
		}
		settled, _, err := kind.Settled(r, s)
		if err != nil || !settled {
			return !settled, "", err
		}
		return false, "everything in its plan is built, so there is nothing to keep working on. Revise the plan to add the work that is missing, republish the branch or deliver it", nil
	})
	c.Require(machine.Idle, func(r *store.Reader, s store.Subject) (bool, string, error) {
		operations, err := r.ActiveOperationsIn(s.Workstream)
		if err != nil {
			return false, "", err
		}
		for _, op := range operations {
			if op.State == store.OperationRunning && !strings.HasPrefix(op.Action, "watch-") {
				return false, fmt.Sprintf("its %s operation is running; ask again when it has finished", op.Action), nil
			}
		}
		return true, "", nil
	})

	c.On(machine.RunAnswerAsker, func(tx *store.Tx, in core.Entered) error {
		d := in.Decision
		if d == nil || d.Asker == "" {
			return nil
		}
		thread, err := tx.Reader().Thread(d.Asker)
		if err != nil || len(thread) == 0 {
			return err
		}
		slices.Reverse(thread)
		at := slices.IndexFunc(thread, func(t store.Turn) bool {
			return d.Kind == string(machine.OwnerQuestion) || t.Subject == d.Subject && t.Outcome == "asked"
		})
		if at < 0 {
			return fmt.Errorf("question %s has no asking turn on %s", d.ID, d.Subject)
		}
		last := thread[at]
		subject, err := tx.Reader().Subject(last.Subject)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		note := fmt.Sprintf("You asked: %s\n\nThe %s answered: %s", d.Question, in.Answer.By, in.Note)
		_, err = f.Queue(tx, subject, last.Type, last.Role, last.Thread, note, d.ID)
		return err
	})
}

// MemoryTools returns the tools a turn reads project memory with. They
// read the project's entity in the source its records are posted to.
func (f *Factory) MemoryTools(project string) []turns.Tool {
	if f.Memory == nil || project == "" {
		return nil
	}
	return f.Memory.Tools(project, hearsay.EntityID(f.Config.Hearsay.Source, project, ""))
}

func roundCause(d WorkstreamData) string { return fmt.Sprintf("debate-%d-round-%d", d.Epoch, d.Round) }

func renderObjections(objections []Objection) string {
	var b strings.Builder
	for i, o := range objections {
		fmt.Fprintf(&b, "%d. (%s) %s", i+1, o.By, o.What)
		if o.Brief {
			b.WriteString(" An objection on the brief's grounds.")
		}
		if o.Cites != "" {
			fmt.Fprintf(&b, " Cites: %s.", o.Cites)
		}
		if o.Change != "" {
			fmt.Fprintf(&b, " Asked change: %s", o.Change)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (f *Factory) debateRound(tx *store.Tx, ws store.Subject, note string) error {
	ws, data, err := f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) { d.Round++ })
	if err != nil {
		return err
	}
	for member := 1; member <= f.Config.Shed.Committee; member++ {
		if _, err := f.Queue(tx, ws, "debate", "committee", committeeThread(ws.ID, member), note, roundCause(data)); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) debated(tx *store.Tx, workstream string) error {
	ws, _, err := f.saveWorkstream(tx, workstream, func(d *WorkstreamData) { d.Debated = true })
	if err != nil {
		return err
	}
	r := tx.Reader()
	members, err := r.Members(ws.Workgroup)
	if err != nil {
		return err
	}
	for _, m := range members {
		behind, err := beforeOutcome(m)
		if err != nil || behind {
			return err
		}
	}
	group, err := r.Subject(ws.Workgroup)
	if err != nil {
		return err
	}
	return f.shedOutcome(tx, group)
}

// beforeOutcome reports whether a member has not reached the point where its
// workgroup's shed outcome is decided: it is still being drafted, or its
// debate has not ended.
func beforeOutcome(m store.Subject) (bool, error) {
	switch machine.State(m.State) {
	case machine.Handed, machine.Sketched:
		return true, nil
	case machine.InShed:
		data, err := Workstream(m)
		return !data.Debated, err
	}
	return false, nil
}

// awaitsSibling reports whether a member waits for another member of its
// workgroup: a drafted one for a sibling still being drafted, a debated one
// for a sibling that has not reached the shed outcome, and a sealed one for
// a sibling that is not sealed. The sibling's own work, decisions or stall
// account for the sibling; this only says that the member itself is not
// stalled while it waits.
func awaitsSibling(r *store.Reader, s store.Subject) (machine.Liveness, error) {
	members, err := r.Members(s.Workgroup)
	if err != nil || len(members) < 2 {
		return machine.Liveness{}, err
	}
	data, err := Workstream(s)
	if err != nil {
		return machine.Liveness{}, err
	}
	for _, m := range members {
		if m.ID == s.ID {
			continue
		}
		sibling, err := Workstream(m)
		if err != nil {
			return machine.Liveness{}, err
		}
		behind, err := beforeOutcome(m)
		if err != nil {
			return machine.Liveness{}, err
		}
		waits := false
		switch machine.State(s.State) {
		case machine.Sketched:
			waits = m.State == string(machine.Handed)
		case machine.InShed:
			waits = data.Debated && behind
		case machine.Ratified:
			waits = data.Seal != nil && (behind || m.State == string(machine.InShed) || (m.State == string(machine.Ratified) && sibling.Seal == nil))
		}
		if waits {
			return machine.Liveness{Dependency: true}, nil
		}
	}
	return machine.Liveness{}, nil
}

func (f *Factory) shedOutcome(tx *store.Tx, group store.Subject) error {
	members, err := tx.Reader().Members(group.ID)
	if err != nil {
		return err
	}
	var detail strings.Builder
	standing := 0
	for _, m := range members {
		data, err := Workstream(m)
		if err != nil {
			return err
		}
		if len(data.Objections) == 0 {
			continue
		}
		standing += len(data.Objections)
		fmt.Fprintf(&detail, "Objections that stand on %s:\n%s", m.Name, renderObjections(data.Objections))
		if data.Reply != "" {
			fmt.Fprintf(&detail, "The architect replied: %s\n", data.Reply)
		}
	}
	spend, err := f.ratificationSpend(tx.Reader(), members)
	if err != nil {
		return err
	}
	question := fmt.Sprintf("The spec and plan of %q are drafted and no objection stands. Recommend ratification?", group.Name)
	if standing > 0 {
		question = fmt.Sprintf("Debate on %q ended with %d objections standing. Recommend ratification, redraft or debate again?", group.Name, standing)
	}
	_, err = f.Core.Open(tx, core.Ask{Kind: machine.ShedOutcome, Subject: group.ID, Question: question, Detail: detail.String(), Spend: spend})
	return err
}

func (f *Factory) eachMember(tx *store.Tx, group store.Subject, fn func(store.Subject) error) error {
	members, err := tx.Reader().Members(group.ID)
	if err != nil {
		return err
	}
	for _, m := range members {
		if err := fn(m); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) membersSealed(members []store.Subject) (bool, string, error) {
	for _, m := range members {
		if !slices.Contains([]string{string(machine.Ratified), string(machine.Building), string(machine.Assembled), string(machine.Delivered)}, m.State) {
			return false, fmt.Sprintf("%s is %s, not ratified", m.Name, m.State), nil
		}
		data, err := Workstream(m)
		if err != nil {
			return false, "", err
		}
		if data.Seal == nil {
			return false, fmt.Sprintf("%s is not sealed yet", m.Name), nil
		}
	}
	return true, "", nil
}

func (f *Factory) debateTools(turn store.Turn, revision bool) []turns.Tool {
	record := func(ctx context.Context, report debateReport) (string, error) {
		err := f.Store.Update(ctx, func(tx *store.Tx) error {
			return turns.Record(tx, turn.ID, "debated", report)
		})
		if err != nil {
			return "", err
		}
		return "Recorded. End your turn now.", nil
	}
	description := "Record every material objection you have to the spec and plan, in one call. Each says what is wrong, what it conflicts with and what change would resolve it."
	properties := `"what":{"type":"string"},"cites":{"type":"string"},"change":{"type":"string"}`
	if revision {
		description += " Set brief on an objection that a spec change contradicts the brief or goes beyond it, and cite the brief in cites."
		properties += `,"brief":{"type":"boolean","description":"The objection is on the brief's grounds."}`
	}
	return []turns.Tool{
		{
			Name:        "object",
			Description: description,
			Schema:      schema(`"objections":{"type":"array","minItems":1,"items":{"type":"object","properties":{`+properties+`},"required":["what","cites","change"]}}`, "objections"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in debateReport
				if err := json.Unmarshal(input, &in); err != nil || len(in.Objections) == 0 {
					return "", &core.Refused{Reason: "object needs at least one objection; call concede when you have none"}
				}
				for _, o := range in.Objections {
					if strings.TrimSpace(o.What) == "" || strings.TrimSpace(o.Cites) == "" {
						return "", &core.Refused{Reason: "each objection says what is wrong and cites what it conflicts with"}
					}
				}
				return record(ctx, debateReport{Objections: in.Objections})
			},
		},
		{
			Name:        "concede",
			Description: "Record that you have no material objection, with one line on why the documents are ready.",
			Schema:      schema(`"reason":{"type":"string"}`, "reason"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct{ Reason string }
				if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Reason) == "" {
					return "", &core.Refused{Reason: "concede needs a reason"}
				}
				return record(ctx, debateReport{Conceded: in.Reason})
			},
		},
	}
}
