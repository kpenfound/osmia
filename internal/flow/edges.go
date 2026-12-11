package flow

import (
	"fmt"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// EdgeData is what an edge subject holds: the workstream its own workstream
// waits on, and how that workstream ended once it has.
type EdgeData struct {
	Upstream string `json:"upstream"`
	Name     string `json:"name"`
	// Project is the name of the upstream workstream's project.
	Project string `json:"project,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func (f *Factory) edges(r *store.Reader, workstream string) ([]store.Subject, error) {
	all, err := r.SubjectsOf(workstream)
	if err != nil {
		return nil, err
	}
	var out []store.Subject
	for _, s := range all {
		if s.Kind == string(machine.Edge) {
			out = append(out, s)
		}
	}
	return out, nil
}

// mergeFirst names what a workstream still waits on to merge before it may:
// each waiting edge's upstream, as its pull request's address when it has one
// and by name otherwise.
func (f *Factory) mergeFirst(r *store.Reader, workstream string) ([]string, error) {
	edges, err := f.edges(r, workstream)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range edges {
		if e.State != string(machine.Waiting) {
			continue
		}
		held, err := decode[EdgeData](e)
		if err != nil {
			return nil, err
		}
		name := held.Name
		if upstream, err := r.Subject(held.Upstream); err == nil {
			if data, err := Workstream(upstream); err == nil && data.PullRequest != nil && data.PullRequest.URL != "" {
				name = data.PullRequest.URL
			}
		}
		out = append(out, name)
	}
	return out, nil
}

// ensureEdges creates the edges a workstream's base and documents name. It
// creates each edge once.
func (f *Factory) ensureEdges(tx *store.Tx, ws store.Subject) error {
	r := tx.Reader()
	data, err := Workstream(ws)
	if err != nil {
		return err
	}
	kind, err := f.KindOf(ws)
	if err != nil {
		return err
	}
	upstreams, projects := map[string]string{}, map[string]string{}
	if data.Base != "" {
		if base, err := r.Subject(data.Base); err == nil {
			upstreams[base.ID] = base.Name
			if project, err := r.Subject(base.Project); err == nil {
				projects[base.ID] = project.Name
			}
		}
	}
	after, err := kind.After(r, ws)
	if err != nil {
		return err
	}
	members, err := r.Members(ws.Workgroup)
	if err != nil {
		return err
	}
	for _, name := range after {
		for _, m := range members {
			project, err := r.Subject(m.Project)
			if err != nil {
				return err
			}
			if project.Name == name && m.ID != ws.ID {
				upstreams[m.ID], projects[m.ID] = m.Name+" in "+project.Name, project.Name
			}
		}
	}
	existing, err := f.edges(r, ws.ID)
	if err != nil {
		return err
	}
	for _, e := range existing {
		held, err := decode[EdgeData](e)
		if err != nil {
			return err
		}
		delete(upstreams, held.Upstream)
	}
	for upstream, name := range upstreams {
		if _, err := f.Core.Create(tx, store.Subject{ID: core.NewID("e"), Kind: string(machine.Edge), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: "after " + name, State: string(machine.Waiting)}, EdgeData{Upstream: upstream, Name: name, Project: projects[upstream]}, core.ServiceActor("edges"), ""); err != nil {
			return err
		}
	}
	return nil
}

// Awaited lists the projects whose workstream a workstream still waits on:
// the upstream project of each of its edges that is waiting.
func (f *Factory) Awaited(r *store.Reader, ws store.Subject) ([]string, error) {
	edges, err := f.edges(r, ws.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range edges {
		if e.State != string(machine.Waiting) {
			continue
		}
		held, err := decode[EdgeData](e)
		if err != nil {
			return nil, err
		}
		out = append(out, held.Project)
	}
	return out, nil
}

// releaseEdges settles the edges that wait on a workstream that is ending.
// A merged upstream satisfies its edges. Any other ending asks what to do
// with each edge.
func (f *Factory) releaseEdges(tx *store.Tx, upstream store.Subject, outcome string) error {
	all, err := tx.Reader().ByKind(string(machine.Edge))
	if err != nil {
		return err
	}
	for _, e := range all {
		held, err := decode[EdgeData](e)
		if err != nil {
			return err
		}
		if held.Upstream != upstream.ID || e.State != string(machine.Waiting) {
			continue
		}
		held.Outcome = outcome
		if e, err = tx.SetData(e, held); err != nil {
			return err
		}
		if outcome == "merged" {
			if _, err := f.Core.Transition(tx, e.ID, machine.Satisfied, core.ServiceActor("edges"), ""); err != nil {
				return err
			}
			continue
		}
		if _, err := f.Core.Open(tx, core.Ask{Kind: machine.EdgeEnded, Subject: e.ID,
			Question: fmt.Sprintf("%s ended as %s without merging, and this workstream waits on it. Drop the dependency or keep waiting?", held.Name, firstNonEmpty(outcome, "abandoned"))}); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) registerEdges() {
	c := f.Core
	c.On(machine.EnterSatisfied, func(tx *store.Tx, in core.Entered) error {
		held, err := decode[EdgeData](in.Subject)
		if err != nil {
			return err
		}
		if in.Subject.State == string(machine.Dropped) {
			held.Reason = in.Note
			if _, err = tx.SetData(in.Subject, held); err != nil {
				return err
			}
		}
		return f.Advance(tx, in.Subject.Workstream)
	})
	f.Require(machine.EdgesSettled, func(r *store.Reader, s store.Subject) (bool, string, error) {
		edges, err := f.edges(r, s.ID)
		if err != nil {
			return false, "", err
		}
		for _, e := range edges {
			if e.State == string(machine.Waiting) {
				return false, fmt.Sprintf("it must merge %s; that has not merged yet", e.Name), nil
			}
		}
		return true, "", nil
	})
	f.Require(machine.BaseMerged, func(r *store.Reader, s store.Subject) (bool, string, error) {
		data, err := Workstream(s)
		if err != nil || data.Base == "" {
			return err == nil, "", err
		}
		edges, err := f.edges(r, s.ID)
		if err != nil {
			return false, "", err
		}
		for _, e := range edges {
			held, err := decode[EdgeData](e)
			if err != nil {
				return false, "", err
			}
			if e.State == string(machine.Waiting) && held.Upstream == data.Base {
				return false, fmt.Sprintf("it is built on top of %s, which has not merged yet, so its pull request still shows that work too", held.Name), nil
			}
		}
		return true, "", nil
	})
	c.Liveness(machine.Edge, func(r *store.Reader, s store.Subject) (machine.Liveness, error) {
		held, err := decode[EdgeData](s)
		if err != nil {
			return machine.Liveness{}, err
		}
		_, err = r.Subject(held.Upstream)
		return machine.Liveness{Dependency: err == nil}, nil
	})
}
