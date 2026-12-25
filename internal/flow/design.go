package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// DesignData is what a design session subject holds.
type DesignData struct {
	// Projects are the projects the brief names, the session's own first.
	Projects []string `json:"projects"`
	// Opened are the other projects whose code the designer asked to read.
	Opened []string `json:"opened,omitempty"`
	Kind   string   `json:"kind,omitempty"`
	// Plan is true when the work needs a spec and a plan of units before
	// it is built, as the designer judged or the owner chose at the start.
	Plan bool `json:"plan,omitempty"`
	// Workgroup is the workgroup the session started, once it has.
	Workgroup string `json:"workgroup,omitempty"`
	// Position orders a design while it waits in the factory queue: a
	// lower position is nearer the front. Queued designs hold unique
	// positions: a design entering the queue takes the position behind the
	// back, and a move renumbers the queue from 1.
	Position int `json:"position,omitempty"`
	// FromQueue is true for a session opened by redesigning a queued
	// design. Its brief revision 1 is the queued brief.
	FromQueue bool `json:"from_queue,omitempty"`
	// Named is the brief revision the operation that queues or starts the
	// design checked against the revision the owner or the service saw. It
	// is set only within that operation.
	Named int `json:"named,omitempty"`
}

const ownerWrote = "The owner wrote to you:\n\n"

const fromQueue = "Brief revision 1 of this session came from the factory queue: the owner took a queued design back into design to change it. The earlier conversation of this session is empty, and that is expected: the conversation that produced the brief is not carried into this session. Take the supplied brief revision 1, and the decisions it records as settled, as the starting point for the change the owner asks for. A later revision, when the brief has one, is the owner's own edit since."

// DesignThread is the thread of a design session's designer.
func DesignThread(session string) string { return session + "/designer" }

// OpenDesign opens a design session in a project.
func (f *Factory) OpenDesign(tx *store.Tx, project string) (store.Subject, error) {
	p, err := tx.Reader().Subject(project)
	if err != nil || p.Kind != string(machine.Project) {
		return store.Subject{}, &core.Refused{Reason: fmt.Sprintf("%q is not a registered project", project)}
	}
	id := core.NewID("s")
	return f.Core.Create(tx, store.Subject{ID: id, Kind: string(machine.Design), Project: project, Name: "New design", State: string(machine.Open)}, DesignData{Projects: []string{project}}, core.OwnerActor, "")
}

// Design queues the owner's message for a design session's designer.
func (f *Factory) Design(tx *store.Tx, session, message string) error {
	s, err := tx.Reader().Subject(session)
	if err != nil {
		return err
	}
	if s.Kind != string(machine.Design) || s.State != string(machine.Open) {
		return &core.Refused{Reason: "that design session is not open"}
	}
	if strings.TrimSpace(message) == "" {
		return &core.Refused{Reason: "a message needs text"}
	}
	_, err = f.Queue(tx, s, "design", "designer", DesignThread(s.ID), ownerWrote+message, "owner")
	return err
}

// StartDesign starts the work a design session's brief describes. Revision is
// the brief revision the owner saw; a brief that changed since is refused.
// Plan, when given, records the owner's plan choice as it is: the hand-in
// still plans a choice of no plan for work it cannot build straight from the
// brief, such as work in several projects or a kind that is always planned.
func (f *Factory) StartDesign(tx *store.Tx, session string, revision int, plan *bool) error {
	s, err := tx.Reader().Subject(session)
	if err != nil {
		return err
	}
	if waiting(s) {
		return &core.Refused{Reason: "that design waits in the factory queue; start it from the queue"}
	}
	return f.moveNamed(tx, session, revision, plan, machine.Started, core.OwnerActor)
}

func keptTranscript(r *store.Reader, design string) (string, error) {
	doc, err := r.Document(design, transcriptPath, 0)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return doc.Content, err
}

func (f *Factory) transcript(r *store.Reader, session string) (string, error) {
	thread, err := r.Thread(DesignThread(session))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, turn := range thread {
		if text, ok := strings.CutPrefix(turn.Note, ownerWrote); ok {
			fmt.Fprintf(&b, "Owner: %s\n\n", text)
		}
		if turn.Response == "" {
			continue
		}
		reply, err := f.Store.Blob(turn.Response)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "Designer: %s\n\n", reply)
	}
	return b.String(), nil
}

func (f *Factory) registerDesign() {
	f.Core.On(machine.EnterStart, func(tx *store.Tx, in core.Entered) error {
		r := tx.Reader()
		data, err := decode[DesignData](in.Subject)
		if err != nil {
			return err
		}
		brief, err := r.Document(in.Subject.ID, briefPath, 0)
		if err != nil {
			return err
		}
		references := slices.DeleteFunc(slices.Clone(data.Opened), func(id string) bool { return slices.Contains(data.Projects, id) })
		group, _, err := f.handIn(tx, HandIn{Projects: data.Projects, Brief: brief.Content, Title: in.Subject.Name, Kind: data.Kind, Direct: !data.Plan, References: references}, startIDs(in.Subject.ID))
		if err != nil {
			return err
		}
		var transcript string
		if in.From == machine.Open {
			transcript, err = f.transcript(r, in.Subject.ID)
		} else {
			transcript, err = keptTranscript(r, in.Subject.ID)
		}
		if err != nil {
			return err
		}
		if transcript != "" {
			if _, err := tx.PutDocument(group.ID, transcriptPath, transcript, "owner", 0); err != nil {
				return err
			}
		}
		data.Workgroup, data.Named = group.ID, 0
		if _, err := tx.SetData(in.Subject, data); err != nil {
			return err
		}
		return tx.AdvanceSuggestion(in.Subject.Project, in.Subject.ID, store.SuggestionChange{Status: in.Subject.State, Workgroup: group.ID})
	})

	f.Turns.Register(turns.Type{Name: "design", Role: "designer", Web: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		var (
			session   store.Subject
			earlier   bool
			queued    string
			b         strings.Builder
			names     []string
			byName    = map[string]string{}
			sources   = map[string]ProjectData{}
			summaries = map[string]string{}
		)
		err := f.Store.View(ctx, func(r *store.Reader) (err error) {
			if session, err = r.Subject(turn.Subject); err != nil {
				return err
			}
			thread, err := r.Thread(turn.Thread)
			if err != nil {
				return err
			}
			earlier = slices.ContainsFunc(thread, func(t store.Turn) bool { return t.ID != turn.ID && t.State == store.TurnDone })
			projects, err := r.ByKind(string(machine.Project))
			if err != nil {
				return err
			}
			for _, p := range projects {
				names = append(names, p.Name)
				byName[p.Name] = p.ID
				if sources[p.Name], err = decode[ProjectData](p); err != nil {
					return err
				}
				if charter, err := r.Document(p.ID, charterPath, 0); err == nil {
					summaries[p.Name] = gist(charter.Content)
				}
			}
			if charter, err := r.Document(session.Project, charterPath, 0); err == nil {
				section(&b, "The project's charter", charter.Content)
			}
			if brief, err := r.Document(session.ID, briefPath, 0); err == nil {
				section(&b, fmt.Sprintf("The brief as it stands (revision %d)", brief.Revision), brief.Content)
				if brief.Revision != 1 {
					if first, err := r.Document(session.ID, briefPath, 1); err == nil {
						queued = first.Content
					}
				}
			}
			return nil
		})
		if err != nil {
			return turns.Prepared{}, err
		}
		nameOf := map[string]string{}
		for name, id := range byName {
			nameOf[id] = name
		}
		home := nameOf[session.Project]
		held, err := decode[DesignData](session)
		if err != nil {
			return turns.Prepared{}, err
		}
		wanted := map[string]ProjectData{}
		for name, id := range byName {
			if id == session.Project || slices.Contains(held.Projects, id) || slices.Contains(held.Opened, id) {
				wanted[name] = sources[name]
			}
		}
		view, release, unread, err := f.projectsView(ctx, turn, byName, wanted)
		if err != nil {
			return turns.Prepared{}, err
		}
		needed := []string{session.Project}
		if held.FromQueue && !earlier {
			needed = held.Projects
		}
		for _, id := range needed {
			name := nameOf[id]
			if name == "" {
				release()
				return turns.Prepared{}, fmt.Errorf("project %s is not registered", id)
			}
			if why, failed := unread[name]; failed {
				release()
				return turns.Prepared{}, fmt.Errorf("read %s: %s", name, why)
			}
		}
		for name, data := range sources {
			if summaries[name] == "" {
				summaries[name] = f.readmeGist(ctx, byName[name], data)
			}
		}
		var (
			mu     sync.Mutex
			open   = map[string]bool{}
			listed strings.Builder
		)
		fmt.Fprintf(&listed, "Your view holds one directory for each open project, named for it, with that project's code at its upstream base commit. The running factory, described below, can be built from other code. This session's project is `%s`. Call `open_project` to add another to your view.\n\n", home)
		for _, name := range names {
			facts, about := f.ProjectFacts(sources[name]), ""
			if summary := summaries[name]; summary != "" {
				about = " About it: " + summary
			}
			_, asked := wanted[name]
			why, failed := unread[name]
			switch {
			case failed:
				fmt.Fprintf(&listed, "- `%s` (%s) could not be read: %s. Do not judge whether the work touches it; tell the owner it could not be read.%s\n", name, facts, why, about)
			case asked:
				open[name] = true
				fmt.Fprintf(&listed, "- `%s` (%s) is open at `%s/`.%s\n", name, facts, name, about)
			default:
				fmt.Fprintf(&listed, "- `%s` (%s) is not open.%s\n", name, facts, about)
			}
		}
		section(&b, "Registered projects", listed.String())
		b.WriteString(f.RunningFactory())
		opener := turns.Tool{
			Name:        "open_project",
			Description: "Add a registered project's code to your view so you can read it, at its upstream base commit. Opening a project commits to nothing: open one to find out whether the work touches it. It stays open for the rest of the session.",
			Schema:      schema(`"project":{"type":"string"}`, "project"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct{ Project string }
				if err := json.Unmarshal(input, &in); err != nil {
					return "", &core.Refused{Reason: "open_project needs a project"}
				}
				id, ok := byName[in.Project]
				if !ok {
					return "", &core.Refused{Reason: fmt.Sprintf("%q is not a registered project; the projects are %s", in.Project, strings.Join(names, ", "))}
				}
				mu.Lock()
				already := open[in.Project]
				mu.Unlock()
				if already {
					return fmt.Sprintf("%s is already open at `%s/`.", in.Project, in.Project), nil
				}
				git := f.Git(id, sources[in.Project])
				base, err := f.upstreamBase(ctx, git, sources[in.Project])
				if err == nil {
					err = git.Export(ctx, base, filepath.Join(view, in.Project))
				}
				if err != nil {
					os.RemoveAll(filepath.Join(view, in.Project))
					return "", &core.Refused{Reason: fmt.Sprintf("%s could not be read: %v. Do not judge whether the work touches it; tell the owner it could not be read", in.Project, err)}
				}
				err = f.Store.Update(ctx, func(tx *store.Tx) error {
					current, err := tx.Reader().Subject(session.ID)
					if err != nil {
						return err
					}
					data, err := decode[DesignData](current)
					if err != nil {
						return err
					}
					if !slices.Contains(data.Opened, id) {
						data.Opened = append(data.Opened, id)
					}
					_, err = tx.SetData(current, data)
					return err
				})
				if err != nil {
					return "", err
				}
				mu.Lock()
				open[in.Project] = true
				mu.Unlock()
				return fmt.Sprintf("%s is open at `%s/` in your view. If the directory is not there, end your turn by telling the owner you opened it; it is there on your next turn.", in.Project, in.Project), nil
			},
		}
		section(&b, "The kinds of work", "Kinds: "+strings.Join(f.Kinds(), ", ")+". Leave the kind out for an ordinary feature.")
		if held.FromQueue && !earlier {
			if queued != "" {
				section(&b, "Brief revision 1, from the factory queue", queued)
			}
			section(&b, "Where the brief came from", fromQueue)
		}
		section(&b, "What this turn is for", turn.Note)
		tool := turns.Tool{
			Name:        "draft_brief",
			Description: "Record the brief as it stands: the full text, a one-line title, and the registered projects the work touches, this session's project first. Call it whenever the picture changes; the latest call is the brief the owner starts work from.",
			Schema:      schema(`"title":{"type":"string"},"brief":{"type":"string"},"projects":{"type":"array","items":{"type":"string"}},"kind":{"type":"string"},"plan":{"type":"boolean","description":"True when the work needs an architect's spec and a plan of several units before it is built. Leave it out for work one builder can do from the brief."}`, "title", "brief"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct {
					Title, Brief, Kind string
					Projects           []string
					Plan               bool
				}
				if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Brief) == "" {
					return "", &core.Refused{Reason: "draft_brief needs a title and the brief's full text"}
				}
				title := strings.TrimSpace(in.Title)
				if title == "" || strings.Contains(title, "\n") || len(title) > 200 {
					return "", &core.Refused{Reason: "a title is one non-empty line of at most 200 characters"}
				}
				if in.Kind != "" {
					if _, ok := f.kinds[in.Kind]; !ok {
						return "", &core.Refused{Reason: fmt.Sprintf("kind %q is not registered; the kinds are %s", in.Kind, strings.Join(f.Kinds(), ", "))}
					}
				}
				projects := []string{session.Project}
				for _, name := range in.Projects {
					id, ok := byName[name]
					if !ok {
						return "", &core.Refused{Reason: fmt.Sprintf("%q is not a registered project; the projects are %s", name, strings.Join(names, ", "))}
					}
					mu.Lock()
					read := open[name]
					mu.Unlock()
					if !read {
						return "", &core.Refused{Reason: fmt.Sprintf("%s is not open. Open it with open_project and read what shows the work touches it before you name it in the brief", name)}
					}
					if id != session.Project {
						projects = append(projects, id)
					}
				}
				var revision int
				err := f.Store.Update(ctx, func(tx *store.Tx) error {
					current, err := tx.Reader().Subject(session.ID)
					if err != nil {
						return err
					}
					if current.State != string(machine.Open) {
						return &core.Refused{Reason: "this session already started its work; the brief can no longer change"}
					}
					doc, err := tx.PutDocument(session.ID, briefPath, in.Brief, "designer", -1)
					if err != nil {
						return err
					}
					revision = doc.Revision
					if err := tx.Rename(current, title); err != nil {
						return err
					}
					data, err := decode[DesignData](current)
					if err != nil {
						return err
					}
					data.Projects, data.Kind, data.Plan = projects, in.Kind, in.Plan
					_, err = tx.SetData(current, data)
					return err
				})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("The brief is recorded as revision %d.", revision), nil
			},
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: append([]turns.Tool{tool, opener}, f.MemoryTools(session.Project)...)}, nil
	}})
}

// readmeGist says what a project is from the README at its base branch as
// Osmia last fetched it. It fetches nothing, and a project with no
// README there has no gist.
func (f *Factory) readmeGist(ctx context.Context, id string, p ProjectData) string {
	git := f.Git(id, p)
	remote, err := git.Remote(ctx, p.Upstream)
	if err != nil {
		return ""
	}
	tree, err := git.Tree(ctx, "refs/remotes/"+remote+"/"+p.BaseBranch)
	if err != nil {
		return ""
	}
	for _, name := range []string{"README.md", "README", "readme.md", "README.rst", "README.txt"} {
		if text, err := fs.ReadFile(tree, name); err == nil {
			return gist(string(text))
		}
	}
	return ""
}

// gist is the first line of prose in a text: not blank, and not a heading,
// a badge, an image, markup or a rule. It is cut to a length a list can hold.
func gist(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.ContainsAny(line[:1], "#<![=-|>`") {
			continue
		}
		if runes := []rune(line); len(runes) > 160 {
			return string(runes[:160]) + "…"
		}
		return line
	}
	return ""
}
