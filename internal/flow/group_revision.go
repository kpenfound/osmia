package flow

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// MemberRevision binds a sibling's proposed documents to the versions they replace.
type MemberRevision struct {
	Proposed map[string]string `json:"proposed"`
	Changed  []string          `json:"changed"`
	Pins     map[string]int    `json:"pins"`
}

func orderedMembers(d RevisionData) []string { return slices.Sorted(maps.Keys(d.Members)) }

func memberText(d RevisionData) string {
	var b strings.Builder
	for _, id := range orderedMembers(d) {
		change := d.Members[id]
		for _, path := range change.Changed {
			fmt.Fprintf(&b, "\n%s / %s (from revision %d):\n%s\n", id, path, change.Pins[path], change.Proposed[path])
		}
	}
	return b.String()
}

func (f *Factory) pendingRevision(r *store.Reader, ws store.Subject, charter bool) (store.Subject, error) {
	members, err := r.Members(ws.Workgroup)
	if err != nil {
		return store.Subject{}, err
	}
	for _, m := range members {
		subs, err := r.SubjectsOf(m.ID)
		if err != nil {
			return store.Subject{}, err
		}
		for _, s := range subs {
			if s.Kind != string(machine.Revision) || f.Core.Table.IsTerminal(machine.Revision, machine.State(s.State)) {
				continue
			}
			d, err := decode[RevisionData](s)
			if err != nil {
				return s, err
			}
			_, included := d.Members[ws.ID]
			if d.Charter == charter && (s.Workstream == ws.ID || included || !charter && s.State == string(machine.Drafting) && len(d.Proposed) == 0) {
				return s, nil
			}
		}
	}
	return store.Subject{}, nil
}

func (f *Factory) amendRevision(tx *store.Tx, rev store.Subject, member, reason string, actor core.Actor) (store.Subject, error) {
	d, err := decode[RevisionData](rev)
	if err != nil {
		return rev, err
	}
	note := fmt.Sprintf("%s on %s: %s", actor.Name, member, reason)
	if slices.Contains(d.Evidence, note) || rev.Workstream == member && d.Reason == reason && d.Opener == actor.Name {
		return rev, nil
	}
	d.Evidence = append(d.Evidence, note)
	updated, err := tx.SetData(rev, d)
	if err != nil {
		return rev, err
	}
	if rev.State == string(machine.Proposed) && actor != core.OwnerActor {
		open, err := tx.Reader().OpenDecisionsOn(rev.ID)
		if err != nil {
			return rev, err
		}
		for _, decision := range open {
			if decision.Kind == string(machine.IntentRevision) || decision.Kind == string(machine.PlanRevision) {
				decision.Detail += "\n\nAdditional evidence (does not amend the proposed documents):\n" + note
				if err := tx.SaveDecision(decision); err != nil {
					return rev, err
				}
			}
		}
		return updated, tx.Append(store.Event{Subject: rev.ID, Project: rev.Project, Workstream: rev.Workstream, Workgroup: rev.Workgroup, Actor: actor.Name, Kind: "revision-evidence", Summary: note})
	}
	return f.Core.Transition(tx, updated.ID, machine.Drafting, actor, note)
}

func (f *Factory) prepareMembers(r *store.Reader, ws, rev store.Subject, draft *RevisionData, changes map[string]map[string]string, current map[string]string) error {
	if draft.Charter && len(changes) > 0 {
		return &core.Refused{Reason: "a charter change is scoped to one project"}
	}
	scope := ws.ID
	if draft.Charter {
		scope = ws.Project
	}
	draft.BasePins = map[string]int{}
	for path, before := range current {
		doc, err := r.Document(scope, path, 0)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if before != doc.Content {
			return &core.Refused{Reason: "the approved documents changed; redraft against the latest version"}
		}
		draft.BasePins[path] = doc.Revision
	}
	draft.Members = map[string]MemberRevision{}
	for id, docs := range changes {
		member, err := r.Subject(id)
		if err != nil || member.Workgroup != ws.Workgroup || member.Kind != string(machine.Workstream) || id == ws.ID {
			return &core.Refused{Reason: "members must name other workstreams in this group"}
		}
		data, err := Workstream(member)
		if err != nil {
			return err
		}
		if data.Seal == nil {
			return &core.Refused{Reason: "only sealed members can be revised"}
		}
		existing, err := f.pendingRevision(r, member, false)
		if err != nil {
			return err
		}
		if existing.ID != "" && existing.ID != rev.ID {
			return &core.Refused{Reason: "reconcile the existing revision " + existing.ID + " first"}
		}
		kind, err := f.KindOf(member)
		if err != nil {
			return err
		}
		if err := kind.Validate(docs); err != nil {
			return &core.Refused{Reason: id + ": " + err.Error()}
		}
		part := MemberRevision{Proposed: docs, Pins: data.Seal.Pins}
		for _, path := range kind.Documents() {
			if strings.TrimSpace(docs[path]) == "" {
				return &core.Refused{Reason: id + " needs " + path}
			}
			doc, err := r.Document(id, path, part.Pins[path])
			if err != nil {
				return err
			}
			if docs[path] != doc.Content {
				part.Changed = append(part.Changed, path)
			}
		}
		if len(part.Changed) == 0 {
			return &core.Refused{Reason: "no change to " + id}
		}
		draft.Members[id] = part
	}
	return nil
}

func (f *Factory) applyDocuments(tx *store.Tx, id string, data RevisionData, actor, revision string) error {
	if len(data.Changed) == 0 {
		return nil
	}
	r := tx.Reader()
	ws, err := r.Subject(id)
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
	for path, want := range data.BasePins {
		doc, err := r.Document(scope, path, 0)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if doc.Revision != want {
			return &core.Refused{Reason: "the proposal is stale for " + scope + "/" + path + "; redraft against the current version"}
		}
	}
	pins := map[string]int{}
	for _, path := range data.Changed {
		doc, err := tx.PutDocument(scope, path, data.Proposed[path], "architect", -1)
		if err != nil {
			return err
		}
		pins[path] = doc.Revision
		if data.Charter || path != plan && strings.HasSuffix(path, ".md") {
			f.remember(tx, ws, firstNonEmpty(path, "charter"), fmt.Sprintf("Revision of %s approved by the %s: %s", path, actor, data.Reason), data.Proposed[path])
		}
	}
	if data.Charter {
		return nil
	}
	ws, _, err = f.saveWorkstream(tx, ws.ID, func(d *WorkstreamData) {
		for path, revision := range pins {
			d.Seal.Pins[path] = revision
		}
		if data.SpecChanged(plan) {
			d.IntentRevision = revision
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
}
