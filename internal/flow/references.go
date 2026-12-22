package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// ReferenceSource records where and when Osmia fetched a reference commit.
type ReferenceSource struct {
	Upstream string    `json:"upstream"`
	Branch   string    `json:"branch"`
	Fetched  time.Time `json:"fetched"`
}

func (s ReferenceSource) describe(commit string) string {
	if s.Fetched.IsZero() {
		return fmt.Sprintf("commit `%s` (fetch source and time not recorded)", commit)
	}
	return fmt.Sprintf("`%s` at commit `%s`, fetched as the tip of `refs/heads/%s` at %s (not a live branch check)", s.Upstream, commit, s.Branch, s.Fetched.Format(time.RFC3339Nano))
}

type reference struct {
	source           ReferenceSource
	id, name, commit string
	project          ProjectData
}

func (f *Factory) references(r *store.Reader, ws store.Subject) ([]reference, error) {
	if ws.Kind != string(machine.Workstream) {
		return nil, nil
	}
	group, err := r.Subject(ws.Workgroup)
	if err != nil {
		return nil, err
	}
	held, err := decode[WorkgroupData](group)
	if err != nil {
		return nil, err
	}
	data, err := Workstream(ws)
	if err != nil {
		return nil, err
	}
	var out []reference
	for _, id := range held.References {
		p, project, err := f.Project(r, id)
		if err != nil {
			return nil, err
		}
		ref := reference{id: id, name: p.Name, project: project}
		if data.Seal != nil {
			ref.commit = data.Seal.References[id]
			ref.source = data.Seal.ReferenceSources[id]
		}
		out = append(out, ref)
	}
	return out, nil
}

func (f *Factory) addReferences(ctx context.Context, turn store.Turn, prepared *turns.Prepared) error {
	if turn.Workstream == "" || prepared.View == "" {
		return nil
	}
	var references, unopened, peers []reference
	err := f.Store.View(ctx, func(r *store.Reader) error {
		ws, err := r.Subject(turn.Workstream)
		if err != nil {
			return err
		}
		if references, err = f.references(r, ws); err != nil || ws.Kind != string(machine.Workstream) {
			return err
		}
		members, err := r.Members(ws.Workgroup)
		if err != nil {
			return err
		}
		if f.Turns.Types[turn.Type].UsesGit() {
			for _, m := range members {
				if m.ID == ws.ID {
					continue
				}
				d, err := Workstream(m)
				if err != nil {
					return err
				}
				if d.Head == "" {
					continue
				}
				project, p, err := f.Project(r, m.Project)
				if err != nil {
					return err
				}
				peers = append(peers, reference{id: m.Project, name: project.Name, project: p, commit: d.Head})
			}
		}
		projects, err := r.ByKind(string(machine.Project))
		if err != nil {
			return err
		}
		for _, p := range projects {
			if slices.ContainsFunc(members, func(m store.Subject) bool { return m.Project == p.ID }) || slices.ContainsFunc(references, func(ref reference) bool { return ref.id == p.ID }) {
				continue
			}
			project, err := decode[ProjectData](p)
			if err != nil {
				return err
			}
			unopened = append(unopened, reference{id: p.ID, name: p.Name, project: project})
		}
		return nil
	})
	if err != nil {
		return err
	}
	var b strings.Builder
	if len(peers) > 0 {
		var listed strings.Builder
		listed.WriteString("These are disposable snapshots of sibling branch heads for integration checks, not proof of a merge. Report which combinations you verified and what remains unverified.\n")
		for _, peer := range peers {
			if err := f.Git(peer.id, peer.project).Export(ctx, peer.commit, filepath.Join(prepared.View, ReferencesDir, peer.name)); err != nil {
				return fmt.Errorf("export sibling %s at %s: %w", peer.name, peer.commit, err)
			}
			fmt.Fprintf(&listed, "- %s/%s/ %s at %s\n", ReferencesDir, peer.name, peer.project.Upstream, peer.commit)
		}
		section(&b, "Integration candidates", listed.String())
		snapshots := map[string]string{}
		for _, peer := range peers {
			snapshots[peer.id] = peer.commit
		}
		if err := f.Store.Update(ctx, func(tx *store.Tx) error {
			current, err := tx.Reader().Turn(turn.ID)
			if err != nil {
				return err
			}
			current.Assignment, _ = json.Marshal(snapshots)
			return tx.SaveTurn(current, store.TurnRunning)
		}); err != nil {
			return err
		}
	}
	if len(references) != 0 {
		var listed strings.Builder
		fmt.Fprintf(&listed, "This work reads these projects and does not change them. Your view holds each one's code under `%s/`, in a directory named for it:\n\n", ReferencesDir)
		for _, ref := range references {
			git := f.Git(ref.id, ref.project)
			if ref.commit == "" {
				if err := f.fetchReference(ctx, &ref); err != nil {
					return fmt.Errorf("read the reference project %s: %w", ref.name, err)
				}
			}
			if err := git.Export(ctx, ref.commit, filepath.Join(prepared.View, ReferencesDir, ref.name)); err != nil {
				return fmt.Errorf("export the reference project %s at %s: %w", ref.name, ref.commit, err)
			}
			fmt.Fprintf(&listed, "- `%s/%s/`: %s\n", ReferencesDir, ref.name, ref.source.describe(ref.commit))
		}
		listed.WriteString("\nThat directory is not part of this project. Nothing in it is delivered, and a change made there is discarded.")
		section(&b, "Projects this work reads", listed.String())
	}
	if (turn.Role == "builder" || turn.Role == "architect") && len(unopened) != 0 {
		var listed strings.Builder
		fmt.Fprintf(&listed, "When the work depends on code of another project that you were not given, such as the API of a service it calls, call `open_project` with that project's name. Your turn ends there, and the same turn starts again with the project's code under `%s/`. The projects you can open:\n\n", ReferencesDir)
		for _, p := range unopened {
			fmt.Fprintf(&listed, "- `%s` (`%s`)\n", p.name, p.project.Upstream)
		}
		section(&b, "Projects you can ask to read", listed.String())
		prepared.Tools = append(prepared.Tools, f.openProjectTool(turn, unopened))
	}
	prepared.Prompt = b.String() + prepared.Prompt
	return nil
}

func (f *Factory) fetchReference(ctx context.Context, ref *reference) error {
	commit, err := f.upstreamBase(ctx, f.Git(ref.id, ref.project), ref.project)
	if err != nil {
		return err
	}
	ref.commit = commit
	ref.source = ReferenceSource{Upstream: ref.project.Upstream, Branch: ref.project.BaseBranch, Fetched: f.Now().UTC()}
	return nil
}

func (f *Factory) pinReference(ctx context.Context, ref *reference) error {
	if err := f.fetchReference(ctx, ref); err != nil {
		return err
	}
	return f.Git(ref.id, ref.project).Keep(ctx, ref.commit)
}

type openedReport struct {
	Source  ReferenceSource `json:"source"`
	Project string          `json:"project"`
	Name    string          `json:"name"`
	Commit  string          `json:"commit"`
}

func recordStorageGateApplicability(tx *store.Tx, group store.Subject, project string) error {
	return tx.AppendTiming(store.Timing{
		Kind: store.TimingDecision, Project: project, Workgroup: group.ID, Subject: group.ID,
		EventAt: tx.Now(), Coverage: store.TimingComplete,
		Fields: map[string]string{
			"subject_kind": group.Kind, "gate_kind": string(machine.StorageRepair), "event": "gate-applies",
		},
	})
}

func (f *Factory) openProjectTool(turn store.Turn, unopened []reference) turns.Tool {
	return turns.Tool{
		Name:        "open_project",
		Description: "Ask for a registered project's code that the work reads and does not change. Give the project's name as your task lists it. Your turn ends here, and the same turn starts again with that project's code in your view. A project that cannot be read is refused, and your turn goes on.",
		Schema:      schema(`"project":{"type":"string"}`, "project"),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct{ Project string }
			if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Project) == "" {
				return "", &core.Refused{Reason: "open_project needs a project"}
			}
			at := slices.IndexFunc(unopened, func(p reference) bool { return p.name == strings.TrimSpace(in.Project) })
			if at < 0 {
				names := make([]string, len(unopened))
				for i, p := range unopened {
					names[i] = p.name
				}
				return "", &core.Refused{Reason: fmt.Sprintf("%q is not a project you can open; the ones you can are %s", in.Project, strings.Join(names, ", "))}
			}
			p := unopened[at]
			if err := f.pinReference(ctx, &p); err != nil {
				return "", &core.Refused{Reason: fmt.Sprintf("%s could not be read: %v", p.name, err)}
			}
			if err := f.Store.Update(ctx, func(tx *store.Tx) error {
				return turns.Record(tx, turn.ID, "opened", openedReport{Project: p.id, Name: p.name, Commit: p.commit, Source: p.source})
			}); err != nil {
				return "", err
			}
			return fmt.Sprintf("%s is recorded. End your turn now; it starts again with %s at `%s/%s/`.", p.name, p.name, ReferencesDir, p.name), nil
		},
	}
}

func (f *Factory) opened(tx *store.Tx, turn store.Turn) (bool, error) {
	if turn.Outcome != "opened" {
		return false, nil
	}
	var report openedReport
	if err := json.Unmarshal(turn.Report, &report); err != nil {
		return true, err
	}
	r := tx.Reader()
	group, err := r.Subject(turn.Workgroup)
	if err != nil {
		return true, err
	}
	held, err := decode[WorkgroupData](group)
	if err != nil {
		return true, err
	}
	if !slices.Contains(held.References, report.Project) {
		held.References = append(held.References, report.Project)
		if _, err := tx.SetData(group, held); err != nil {
			return true, err
		}
		if err := recordStorageGateApplicability(tx, group, report.Project); err != nil {
			return true, err
		}
	}
	members, err := r.Members(group.ID)
	if err != nil {
		return true, err
	}
	for _, m := range members {
		data, err := Workstream(m)
		if err != nil {
			return true, err
		}
		if data.Seal == nil || data.Seal.References[report.Project] != "" {
			continue
		}
		if _, _, err := f.saveWorkstream(tx, m.ID, func(d *WorkstreamData) {
			if d.Seal.References == nil {
				d.Seal.References = map[string]string{}
			}
			d.Seal.References[report.Project] = report.Commit
			if !report.Source.Fetched.IsZero() {
				if d.Seal.ReferenceSources == nil {
					d.Seal.ReferenceSources = map[string]ReferenceSource{}
				}
				d.Seal.ReferenceSources[report.Project] = report.Source
			}
		}); err != nil {
			return true, err
		}
	}
	body, err := json.Marshal(map[string]string{"reference": report.Name, "reference_project": report.Project, "commit": report.Commit, "turn": turn.ID, "type": turn.Type, "role": turn.Role})
	if err != nil {
		return true, err
	}
	if err := tx.Append(store.Event{Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Subject: turn.Subject, Kind: "reference-opened", Actor: turn.Role, Body: body,
		Summary: fmt.Sprintf("the %s opened %s to read, at %s", turn.Role, report.Name, report.Commit)}); err != nil {
		return true, err
	}
	subject, err := r.Subject(turn.Subject)
	if err != nil {
		return true, err
	}
	_, err = f.Queue(tx, subject, turn.Type, turn.Role, turn.Thread, turn.Note, turn.Cause)
	return true, err
}
