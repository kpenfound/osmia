package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// DesignData is what a design session subject holds.
type DesignData struct {
	// Projects are the projects the brief names, the session's own first.
	Projects []string `json:"projects"`
	Kind     string   `json:"kind,omitempty"`
	// Workgroup is the workgroup the session started, once it has.
	Workgroup string `json:"workgroup,omitempty"`
}

const ownerWrote = "The owner wrote to you:\n\n"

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
func (f *Factory) StartDesign(tx *store.Tx, session string, revision int) error {
	r := tx.Reader()
	brief, err := r.Document(session, briefPath, 0)
	if err != nil {
		return &core.Refused{Reason: "the session has no brief yet; talk the work through with the designer first"}
	}
	if brief.Revision != revision {
		return &core.Refused{Reason: fmt.Sprintf("the brief is at revision %d, not the revision %d you saw; read it again before starting", brief.Revision, revision)}
	}
	_, err = f.Core.Transition(tx, session, machine.Started, core.OwnerActor, "")
	return err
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
		group, _, err := f.HandIn(tx, HandIn{Key: in.Subject.ID, Projects: data.Projects, Brief: brief.Content, Title: in.Subject.Name, Kind: data.Kind})
		if err != nil {
			return err
		}
		transcript, err := f.transcript(r, in.Subject.ID)
		if err != nil {
			return err
		}
		if transcript != "" {
			if _, err := tx.PutDocument(group.ID, "design-transcript.md", transcript, "owner", 0); err != nil {
				return err
			}
		}
		data.Workgroup = group.ID
		_, err = tx.SetData(in.Subject, data)
		return err
	})

	f.Turns.Register(turns.Type{Name: "design", Role: "designer", Web: true, Prepare: func(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
		var (
			session store.Subject
			b       strings.Builder
			names   []string
			byName  = map[string]string{}
			sources = map[string]ProjectData{}
		)
		err := f.Store.View(ctx, func(r *store.Reader) (err error) {
			if session, err = r.Subject(turn.Subject); err != nil {
				return err
			}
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
			}
			if charter, err := r.Document(session.Project, charterPath, 0); err == nil {
				section(&b, "The project's charter", charter.Content)
			}
			if brief, err := r.Document(session.ID, briefPath, 0); err == nil {
				section(&b, fmt.Sprintf("The brief as it stands (revision %d)", brief.Revision), brief.Content)
			}
			return nil
		})
		if err != nil {
			return turns.Prepared{}, err
		}
		home := ""
		for name, id := range byName {
			if id == session.Project {
				home = name
			}
		}
		view, release, unread, err := f.projectsView(ctx, turn, byName, sources)
		if err != nil {
			return turns.Prepared{}, err
		}
		if why, failed := unread[home]; failed {
			release()
			return turns.Prepared{}, fmt.Errorf("read %s: %s", home, why)
		}
		var listed strings.Builder
		fmt.Fprintf(&listed, "Your view holds one directory for each registered project, named for it, with that project's code at its upstream base commit. This session's project is `%s`.\n\n", home)
		for _, name := range names {
			if why, failed := unread[name]; failed {
				fmt.Fprintf(&listed, "- `%s`: could not be read (%s). Its directory is missing. Do not judge whether the work touches it; tell the owner it could not be read.\n", name, why)
				continue
			}
			fmt.Fprintf(&listed, "- `%s`\n", name)
		}
		section(&b, "Registered projects", listed.String())
		section(&b, "The kinds of work", "Kinds: "+strings.Join(f.Kinds(), ", ")+". Leave the kind out for an ordinary feature.")
		section(&b, "What this turn is for", turn.Note)
		tool := turns.Tool{
			Name:        "draft_brief",
			Description: "Record the brief as it stands: the full text, a one-line title, and the registered projects the work touches, this session's project first. Call it whenever the picture changes; the latest call is the brief the owner starts work from.",
			Schema:      schema(`"title":{"type":"string"},"brief":{"type":"string"},"projects":{"type":"array","items":{"type":"string"}},"kind":{"type":"string"}`, "title", "brief"),
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				var in struct {
					Title, Brief, Kind string
					Projects           []string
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
					_, err = tx.SetData(current, DesignData{Projects: projects, Kind: in.Kind})
					return err
				})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("The brief is recorded as revision %d.", revision), nil
			},
		}
		return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: append([]turns.Tool{tool}, f.memory(session.Project)...)}, nil
	}})
}
