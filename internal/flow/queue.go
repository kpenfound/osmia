package flow

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// QueueItem is a design waiting in the factory queue: one the owner queued
// from a design session, or one proposed from outside.
type QueueItem struct {
	ID string `json:"id"`
	// Status is proposed or ready. Only a ready item can be started.
	Status string `json:"status"`
	Title  string `json:"title"`
	// Projects are the projects the brief names, the primary project
	// first.
	Projects []string `json:"projects"`
	Kind     string   `json:"kind,omitempty"`
	// Plan is true when the work gets a spec and a plan of units before it
	// is built.
	Plan bool `json:"plan"`
	// Position is the item's place in the one factory-wide order: 1 is the
	// front of the queue.
	Position int `json:"position"`
}

// Proposal is a design proposed from outside the factory. The service
// accepts it into the queue as proposed.
type Proposal struct {
	Title string `json:"title"`
	// Brief is the Markdown brief, which becomes the item's brief
	// revision 1.
	Brief string `json:"brief"`
	// Projects are the identifiers of registered projects, the primary
	// project first.
	Projects []string `json:"projects"`
	// Kind is the kind of work; left out, it is an ordinary feature.
	Kind string `json:"kind,omitempty"`
	// Plan chooses whether the work gets a spec and a plan of units before
	// it is built; left out, it does, as any brief that did not come out of
	// a design session.
	Plan *bool `json:"plan,omitempty"`
}

const lineBreaks = "\n\r\v\f\u0085\u2028\u2029"

func waiting(s store.Subject) bool {
	return s.Kind == string(machine.Design) && (s.State == string(machine.Proposed) || s.State == string(machine.Ready))
}

// QueueOrder lists the queued designs among subjects in the order of their
// stored positions, which are unique, front first, with their positions
// numbered from 1.
func QueueOrder(subjects []store.Subject) ([]QueueItem, error) {
	type held struct {
		subject store.Subject
		data    DesignData
	}
	var queued []held
	for _, s := range subjects {
		if !waiting(s) {
			continue
		}
		data, err := decode[DesignData](s)
		if err != nil {
			return nil, err
		}
		queued = append(queued, held{s, data})
	}
	slices.SortFunc(queued, func(a, b held) int { return cmp.Compare(a.data.Position, b.data.Position) })
	items := make([]QueueItem, len(queued))
	for i, q := range queued {
		items[i] = QueueItem{ID: q.subject.ID, Status: q.subject.State, Title: q.subject.Name, Projects: q.data.Projects, Kind: q.data.Kind, Plan: q.data.Plan, Position: i + 1}
	}
	return items, nil
}

// ReadQueue reads the factory queue, front first.
func ReadQueue(r *store.Reader) ([]QueueItem, error) {
	designs, err := r.ByKind(string(machine.Design))
	if err != nil {
		return nil, err
	}
	return QueueOrder(designs)
}

func queueItem(r *store.Reader, id string) (QueueItem, error) {
	items, err := ReadQueue(r)
	if err != nil {
		return QueueItem{}, err
	}
	at := slices.IndexFunc(items, func(i QueueItem) bool { return i.ID == id })
	if at < 0 {
		return QueueItem{}, fmt.Errorf("queued design %s: %w", id, store.ErrNotFound)
	}
	return items[at], nil
}

// AlreadyStarted refuses an action on a design that is no longer in the queue
// because it started. Workgroup is the workgroup its start made, which a
// retried start reads here.
type AlreadyStarted struct {
	Workgroup string
}

// Error says that the design started and names its workgroup.
func (e *AlreadyStarted) Error() string {
	return fmt.Sprintf("that design is not in the queue: it already started as workgroup %s", e.Workgroup)
}

// Unwrap reports the refusal, so an AlreadyStarted error is a core.Refused.
func (e *AlreadyStarted) Unwrap() error { return &core.Refused{Reason: e.Error()} }

func queuedDesign(r *store.Reader, id string) (store.Subject, error) {
	s, err := r.Subject(id)
	if err == nil && s.Kind == string(machine.Design) && s.State == string(machine.Started) {
		data, err := decode[DesignData](s)
		if err != nil {
			return store.Subject{}, err
		}
		return store.Subject{}, &AlreadyStarted{Workgroup: data.Workgroup}
	}
	if errors.Is(err, store.ErrNotFound) || err == nil && !waiting(s) {
		return store.Subject{}, &core.Refused{Reason: "that design is not in the queue: it was started, redesigned or discarded"}
	}
	return s, err
}

func proposalTitle(title string) error {
	if !utf8.ValidString(title) || title == "" || strings.ContainsAny(title, lineBreaks) || utf8.RuneCountInString(title) > 200 {
		return &core.Refused{Reason: "a title is one line of 1 to 200 characters"}
	}
	return nil
}

func (f *Factory) planFits(plan bool, kind string, projects []string, title, brief string) error {
	if plan {
		return nil
	}
	if len(projects) > 1 {
		return &core.Refused{Reason: "work in several projects is always planned; choose a plan"}
	}
	kind = cmp.Or(kind, "feature")
	if k, ok := f.kinds[kind]; ok && k.Direct(handInTitle(title, brief), brief) == nil {
		return &core.Refused{Reason: fmt.Sprintf("%s work cannot be built straight from this brief, so it is always planned; choose a plan", kind)}
	}
	return nil
}

func (f *Factory) moveNamed(tx *store.Tx, design string, revision int, plan *bool, to machine.State, actor core.Actor) error {
	r := tx.Reader()
	brief, err := r.Document(design, briefPath, 0)
	if err != nil {
		return &core.Refused{Reason: "the session has no brief yet; talk the work through with the designer first"}
	}
	if brief.Revision != revision {
		return &core.Refused{Reason: fmt.Sprintf("the brief is at revision %d, not the revision %d you saw; read it again before starting", brief.Revision, revision)}
	}
	if strings.TrimSpace(brief.Content) == "" {
		return &core.Refused{Reason: "the brief is blank; talk the work through with the designer first"}
	}
	s, err := r.Subject(design)
	if err != nil {
		return err
	}
	data, err := decode[DesignData](s)
	if err != nil {
		return err
	}
	if plan != nil {
		if to == machine.Ready {
			if err := f.planFits(*plan, data.Kind, data.Projects, s.Name, brief.Content); err != nil {
				return err
			}
		}
		data.Plan = *plan
	}
	data.Named = revision
	if _, err := tx.SetData(s, data); err != nil {
		return err
	}
	_, err = f.Core.Transition(tx, design, to, actor, "")
	return err
}

// QueueDesign puts an open design session's brief at the back of the factory
// queue, ready to start. Revision is the brief revision the owner saw; a
// brief that changed since, or a blank one, is refused. Plan is the owner's
// plan choice, which the item keeps until it starts. A choice of no plan is
// refused unless the hand-in builds the work straight from the brief, so work
// in several projects, and a kind that is always planned, are queued planned.
// The session's conversation is kept with the item as its design transcript,
// which its workgroup gets when the item starts.
func (f *Factory) QueueDesign(tx *store.Tx, session string, revision int, plan bool) (QueueItem, error) {
	s, err := tx.Reader().Subject(session)
	if err != nil {
		return QueueItem{}, err
	}
	if s.Kind != string(machine.Design) || s.State != string(machine.Open) {
		return QueueItem{}, &core.Refused{Reason: "that design session is not open"}
	}
	if err := f.moveNamed(tx, session, revision, &plan, machine.Ready, core.OwnerActor); err != nil {
		return QueueItem{}, err
	}
	return queueItem(tx.Reader(), session)
}

// Propose accepts a design proposed from outside into the back of the
// factory queue as proposed. Its brief is the item's brief revision 1, and
// its title is stored trimmed. It accepts only what a hand-in accepts, so it
// can be marked ready and started while its projects stay registered.
func (f *Factory) Propose(tx *store.Tx, p Proposal) (QueueItem, error) {
	if strings.TrimSpace(p.Brief) == "" {
		return QueueItem{}, &core.Refused{Reason: "a proposal needs a brief"}
	}
	title := strings.TrimSpace(p.Title)
	if err := proposalTitle(title); err != nil {
		return QueueItem{}, err
	}
	if len(p.Projects) == 0 {
		return QueueItem{}, &core.Refused{Reason: "a proposal names at least one project"}
	}
	if err := registered(tx.Reader(), p.Projects); err != nil {
		return QueueItem{}, err
	}
	if err := f.fits(cmp.Or(p.Kind, "feature"), p.Projects, ""); err != nil {
		return QueueItem{}, err
	}
	plan := true
	if p.Plan != nil {
		plan = *p.Plan
	}
	if err := f.planFits(plan, p.Kind, p.Projects, title, p.Brief); err != nil {
		return QueueItem{}, err
	}
	id := core.NewID("s")
	if _, err := f.Core.Create(tx, store.Subject{ID: id, Kind: string(machine.Design), Project: p.Projects[0], Name: title, State: string(machine.Proposed)}, DesignData{Projects: p.Projects, Kind: p.Kind, Plan: plan}, core.ServiceActor("queue"), ""); err != nil {
		return QueueItem{}, err
	}
	if _, err := tx.PutDocument(id, briefPath, p.Brief, "proposer", 0); err != nil {
		return QueueItem{}, err
	}
	return queueItem(tx.Reader(), id)
}

// MarkReady marks a proposed item ready to start. It keeps its place in the
// queue.
func (f *Factory) MarkReady(tx *store.Tx, item string) (QueueItem, error) {
	s, err := queuedDesign(tx.Reader(), item)
	if err != nil {
		return QueueItem{}, err
	}
	if s.State == string(machine.Ready) {
		return QueueItem{}, &core.Refused{Reason: "that design is already ready"}
	}
	if _, err := f.Core.Transition(tx, item, machine.Ready, core.OwnerActor, ""); err != nil {
		return QueueItem{}, err
	}
	return queueItem(tx.Reader(), item)
}

// WriteDocument writes the next revision of a document as the owner.
// Revision is the revision the owner read, 0 for a document that does not
// exist yet. The brief of a design waiting in the queue does not change: it
// starts as it was queued or accepted, and a redesign takes it back into
// design to change it. A design's transcript is the service's record of its
// conversation, kept when it is queued, and no one writes it.
func (f *Factory) WriteDocument(tx *store.Tx, scope, path, content string, revision int) (store.Document, error) {
	s, err := tx.Reader().Subject(scope)
	if err != nil {
		return store.Document{}, err
	}
	if waiting(s) && path == briefPath {
		return store.Document{}, &core.Refused{Reason: "a queued design's brief does not change while it waits; redesign it to change the brief"}
	}
	if s.Kind == string(machine.Design) && path == transcriptPath {
		return store.Document{}, &core.Refused{Reason: "a design's transcript is the service's record of its conversation and is not written by hand"}
	}
	return tx.PutDocument(scope, path, content, "owner", revision)
}

// MoveQueued moves a queued item to the place the owner chose, named by its
// neighbours there: after is the item it lands behind and before the item it
// lands in front of, either empty at that end of the queue. The place is
// checked against the queue as it stands in tx: with the moved item set
// aside, after and before must still be queued and adjacent in that order,
// or the one named must still be at its end. A place that no longer exists
// is refused and nothing is written. The other items keep their order, and
// the stored positions are renumbered 1 to n, so they stay unique. It
// returns the queue order tx holds after the move, front first.
func (f *Factory) MoveQueued(tx *store.Tx, item, after, before string) ([]QueueItem, error) {
	r := tx.Reader()
	if _, err := queuedDesign(r, item); err != nil {
		return nil, err
	}
	if after == item || before == item {
		return nil, &core.Refused{Reason: "a design's place is named by the designs beside it, not by the design itself"}
	}
	items, err := ReadQueue(r)
	if err != nil {
		return nil, err
	}
	from := slices.IndexFunc(items, func(i QueueItem) bool { return i.ID == item })
	moved := items[from]
	items = slices.Delete(items, from, from+1)
	to, ok := gap(items, after, before)
	if !ok {
		return nil, &core.Refused{Reason: "the queue changed since you chose that place, so the order is unchanged: the designs named beside it are no longer queued next to each other in that order"}
	}
	items = slices.Insert(items, to, moved)
	for i, it := range items {
		s, err := r.Subject(it.ID)
		if err != nil {
			return nil, err
		}
		data, err := decode[DesignData](s)
		if err != nil {
			return nil, err
		}
		if data.Position == i+1 {
			continue
		}
		data.Position = i + 1
		if _, err := tx.SetData(s, data); err != nil {
			return nil, err
		}
	}
	return ReadQueue(r)
}

func gap(items []QueueItem, after, before string) (int, bool) {
	at := func(id string) int { return slices.IndexFunc(items, func(i QueueItem) bool { return i.ID == id }) }
	to := 0
	if after != "" {
		i := at(after)
		if i < 0 {
			return 0, false
		}
		to = i + 1
	}
	if before == "" {
		return to, to == len(items)
	}
	return to, to < len(items) && items[to].ID == before
}

// QueuedStartRefusal reports why a start of a queued design would be refused
// now, whatever brief revision the starter named: it is not in the queue or
// not ready, its brief is missing or blank, or its kind and projects no
// longer pass the hand-in's rules, such as a project unregistered since it
// was admitted. It returns "" when the design can start. It writes nothing,
// and StartQueued makes the same check before it writes.
func (f *Factory) QueuedStartRefusal(r *store.Reader, item string) (string, error) {
	var refused *core.Refused
	s, err := queuedDesign(r, item)
	if errors.As(err, &refused) {
		return refused.Reason, nil
	}
	if err != nil {
		return "", err
	}
	if s.State != string(machine.Ready) {
		return "a proposed design starts only once it is marked ready", nil
	}
	brief, err := r.Document(item, briefPath, 0)
	if errors.Is(err, store.ErrNotFound) {
		return "the design has no brief; redesign it to write one", nil
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(brief.Content) == "" {
		return "the brief is blank; redesign it to write one", nil
	}
	data, err := decode[DesignData](s)
	if err != nil {
		return "", err
	}
	err = f.handInFits(r, data)
	if errors.As(err, &refused) {
		return refused.Reason, nil
	}
	return "", err
}

func (f *Factory) handInFits(r *store.Reader, data DesignData) error {
	if err := f.fits(cmp.Or(data.Kind, "feature"), data.Projects, ""); err != nil {
		return err
	}
	return registered(r, data.Projects)
}

// StartQueued starts a ready item: it leaves the queue and its brief is
// handed in as one workgroup, as starting a design session does. Revision is
// the brief revision the starter saw; a brief at another revision is
// refused. The owner starts an item whatever its place in the queue, and the
// service starts one as itself, naming the item's current revision.
func (f *Factory) StartQueued(tx *store.Tx, item string, revision int, actor core.Actor) (string, error) {
	r := tx.Reader()
	if _, err := queuedDesign(r, item); err != nil {
		return "", err
	}
	why, err := f.QueuedStartRefusal(r, item)
	if err != nil {
		return "", err
	}
	if why != "" {
		return "", &core.Refused{Reason: why}
	}
	if err := f.moveNamed(tx, item, revision, nil, machine.Started, actor); err != nil {
		return "", err
	}
	started, err := r.Subject(item)
	if err != nil {
		return "", err
	}
	data, err := decode[DesignData](started)
	return data.Workgroup, err
}

// Redesign takes a queued item back into design. It opens a new design
// session with an empty conversation, named with the item's title and
// holding its projects, kind and plan choice, whose brief revision 1 is the
// queued brief. The item leaves the queue. No designer turn is queued: the
// designer runs when the owner first writes.
func (f *Factory) Redesign(tx *store.Tx, item string) (store.Subject, error) {
	r := tx.Reader()
	s, err := queuedDesign(r, item)
	if err != nil {
		return store.Subject{}, err
	}
	data, err := decode[DesignData](s)
	if err != nil {
		return store.Subject{}, err
	}
	brief, err := r.Document(item, briefPath, 0)
	if err != nil {
		return store.Subject{}, err
	}
	session, err := f.Core.Create(tx, store.Subject{ID: core.NewID("s"), Kind: string(machine.Design), Project: data.Projects[0], Name: s.Name, State: string(machine.Open)},
		DesignData{Projects: data.Projects, Kind: data.Kind, Plan: data.Plan, FromQueue: true}, core.OwnerActor, "redesign of "+item)
	if err != nil {
		return store.Subject{}, err
	}
	if _, err := tx.PutDocument(session.ID, briefPath, brief.Content, "queue", 0); err != nil {
		return store.Subject{}, err
	}
	if err := tx.AdvanceSuggestion(s.Project, item, store.SuggestionChange{Status: "redesigned", Design: session.ID}); err != nil {
		return store.Subject{}, err
	}
	if _, err := f.Core.Transition(tx, item, machine.Gone, core.OwnerActor, "redesigned as "+session.ID); err != nil {
		return store.Subject{}, err
	}
	return session, nil
}

func (f *Factory) registerQueue() {
	f.Core.On(machine.EnterQueue, func(tx *store.Tx, in core.Entered) error {
		designs, err := tx.Reader().ByKind(string(machine.Design))
		if err != nil {
			return err
		}
		back := 0
		for _, s := range designs {
			if s.ID == in.Subject.ID || !waiting(s) {
				continue
			}
			data, err := decode[DesignData](s)
			if err != nil {
				return err
			}
			back = max(back, data.Position)
		}
		data, err := decode[DesignData](in.Subject)
		if err != nil {
			return err
		}
		data.Position, data.Named = back+1, 0
		if _, err := tx.SetData(in.Subject, data); err != nil {
			return err
		}
		if in.From != machine.Open {
			return nil
		}
		transcript, err := f.transcript(tx.Reader(), in.Subject.ID)
		if err != nil || transcript == "" {
			return err
		}
		_, err = tx.PutDocument(in.Subject.ID, transcriptPath, transcript, "service", -1)
		return err
	})
	f.Core.Require(machine.BriefNamed, func(r *store.Reader, s store.Subject) (bool, string, error) {
		data, err := decode[DesignData](s)
		if err != nil {
			return false, "", err
		}
		brief, err := r.Document(s.ID, briefPath, 0)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, "", err
		}
		if data.Named == 0 || err != nil || brief.Revision != data.Named {
			return false, "the brief revision the owner saw is named by queueing or starting the design, not by a bare move", nil
		}
		return true, "", nil
	})
	f.Core.Require(machine.HandInFits, func(r *store.Reader, s store.Subject) (bool, string, error) {
		data, err := decode[DesignData](s)
		if err != nil {
			return false, "", err
		}
		err = f.handInFits(r, data)
		var refused *core.Refused
		if errors.As(err, &refused) {
			return false, refused.Reason, nil
		}
		return err == nil, "", err
	})
}
