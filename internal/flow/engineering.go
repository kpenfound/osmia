package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *Factory) intent(r *store.Reader, group store.Subject) (string, error) {
	brief, err := r.Document(group.ID, briefPath, 0)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Workgroup intent\n\n%s\n", brief.Content)
	answers, err := r.GroupAnswers(group.ID)
	if err != nil {
		return "", err
	}
	for _, d := range answers {
		if d.Answer == nil || d.Answer.By != string(machine.AnswerOwner) || d.Answer.Text == "" {
			continue
		}
		fmt.Fprintf(&b, "\n## Owner response %s on %s (%s)\n\nQuestion: %s\n\nOwner: %s\n", d.ID, d.Subject, d.Answer.Option, d.Question, d.Answer.Text)
	}
	thread, err := r.Thread(ManagerThread(group.ID))
	if err != nil {
		return "", err
	}
	for _, t := range thread {
		if t.Cause == "owner" && strings.HasPrefix(t.Note, ownerWrote) {
			fmt.Fprintf(&b, "\n## Owner message %s\n\n%s\n", t.ID, strings.TrimPrefix(t.Note, ownerWrote))
		}
	}
	members, err := r.Members(group.ID)
	if err != nil {
		return "", err
	}
	for _, ws := range members {
		data, err := Workstream(ws)
		if err != nil {
			return "", err
		}
		if data.Seal == nil {
			continue
		}
		kind, err := f.KindOf(ws)
		if err != nil {
			return "", err
		}
		for _, path := range kind.Documents() {
			if path == kind.PlanPath() {
				continue
			}
			doc, err := r.Document(ws.ID, path, data.Seal.Pins[path])
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "\n## Ratified obligations for %s (%s revision %d)\n\n%s\n", ws.ID, path, doc.Revision, doc.Content)
		}
	}
	return b.String(), nil
}

func designChanged(r *store.Reader, t store.Turn) (bool, error) {
	if t.Workstream == "" {
		return false, nil
	}
	ws, err := r.Subject(t.Workstream)
	if err != nil {
		return false, err
	}
	d, err := Workstream(ws)
	return d.Design > t.Design, err
}

func (f *Factory) observeDesign(ctx context.Context, t store.Turn, revision int, reason string) error {
	if revision == 0 && reason == "" {
		return nil
	}
	return f.Store.Update(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		if err := liveTurn(r, t); err != nil {
			return err
		}
		current, err := r.Turn(t.ID)
		if err != nil {
			return err
		}
		if reason != "" {
			doc, err := r.Document(t.Workgroup, engineeringPath, 0)
			if err != nil || doc.Revision != revision {
				return &core.Refused{Reason: "read the latest engineering.md first"}
			}
			if err := tx.Append(store.Event{Project: t.Project, Workgroup: t.Workgroup, Workstream: t.Workstream, Subject: t.Subject, Kind: "design-reconciled", Actor: t.Role, Summary: fmt.Sprintf("%s accounted for design %d: %s", t.Subject, revision, reason)}); err != nil {
				return err
			}
		}
		current.Design = revision
		return tx.SaveTurn(current, store.TurnRunning)
	})
}

func (f *Factory) reconcileDesign(t store.Turn) turns.Tool {
	return turns.Tool{Name: "reconcile_design", Description: "After a design update, state what changed for this work and how you accounted for it. Read engineering.md first.", Schema: schema(`"revision":{"type":"integer"},"account":{"type":"string"}`, "revision", "account"), Call: func(ctx context.Context, input json.RawMessage) (string, error) {
		var in struct {
			Revision int
			Account  string
		}
		if json.Unmarshal(input, &in) != nil || in.Revision < 1 || strings.TrimSpace(in.Account) == "" || len(in.Account) > 4096 {
			return "", &core.Refused{Reason: "give the current design revision and an account of the effect on this work"}
		}
		return "Reconciliation recorded.", f.observeDesign(ctx, t, in.Revision, in.Account)
	}}
}

func (f *Factory) publishDesign(t store.Turn) turns.Tool {
	return turns.Tool{Name: "publish_design", Description: "Replace the workgroup engineering design within approved intent. Record shared contracts here, not in competing member plans. Give the current revision (0 to create), complete text, reason and affected workstream IDs. Account for completed work. Changing owner intent requires a separate revision.", Schema: schema(`"revision":{"type":"integer"},"text":{"type":"string"},"reason":{"type":"string"},"affected":{"type":"array","items":{"type":"string"}}`, "revision", "text", "reason", "affected"), Call: func(ctx context.Context, input json.RawMessage) (string, error) {
		var in struct {
			Revision     int
			Text, Reason string
			Affected     []string
		}
		if json.Unmarshal(input, &in) != nil || in.Revision < 0 || strings.TrimSpace(in.Text) == "" || len(in.Text) > readLimit || strings.TrimSpace(in.Reason) == "" || len(in.Reason) > 4096 || len(in.Affected) == 0 {
			return "", &core.Refused{Reason: "give a nonnegative revision, full text up to 64 KiB, reason and affected members"}
		}
		var doc store.Document
		err := f.Store.Update(ctx, func(tx *store.Tx) error {
			r := tx.Reader()
			if err := liveTurn(r, t); err != nil {
				return err
			}
			var err error
			doc, err = tx.PutDocument(t.Workgroup, engineeringPath, in.Text, "architect", in.Revision)
			if errors.Is(err, store.ErrConflict) {
				latest, err := r.Document(t.Workgroup, engineeringPath, 0)
				if err == nil && latest.Revision == in.Revision+1 && latest.Content == in.Text {
					for _, id := range in.Affected {
						ws, err := r.Subject(id)
						if err != nil || ws.Workgroup != t.Workgroup || ws.Kind != string(machine.Workstream) {
							return &core.Refused{Reason: "unknown member"}
						}
						data, err := Workstream(ws)
						if err != nil {
							return err
						}
						if data.Design != latest.Revision {
							return &core.Refused{Reason: "design changed; publish a new revision to extend its scope"}
						}
					}
					doc = latest
					return nil
				}
				return &core.Refused{Reason: "design changed; read engineering.md and reconcile the new evidence"}
			}
			if err != nil {
				return err
			}
			for _, id := range in.Affected {
				ws, err := r.Subject(id)
				if err != nil || ws.Workgroup != t.Workgroup || ws.Kind != string(machine.Workstream) {
					return &core.Refused{Reason: "affected must name workstreams of this workgroup"}
				}
				if ws.State == string(machine.Delivered) || ws.State == string(machine.Assembled) {
					return &core.Refused{Reason: "revise assembled or delivered work before changing its design"}
				}
				if _, _, err := f.saveWorkstream(tx, id, func(d *WorkstreamData) { d.Design = doc.Revision }); err != nil {
					return err
				}
			}
			if slices.Contains(in.Affected, t.Workstream) {
				current, err := r.Turn(t.ID)
				if err != nil {
					return err
				}
				current.Design = doc.Revision
				if err := tx.SaveTurn(current, store.TurnRunning); err != nil {
					return err
				}
			}
			body, _ := json.Marshal(map[string]any{"revision": doc.Revision, "affected": in.Affected})
			return tx.Append(store.Event{Workgroup: t.Workgroup, Subject: t.Workgroup, Actor: t.Role, Kind: "engineering-design", Summary: fmt.Sprintf("Design %d: %s", doc.Revision, in.Reason), Body: body})
		})
		return fmt.Sprintf("Published shared design revision %d.", doc.Revision), err
	}}
}

func (f *Factory) reconcileResult(tx *store.Tx, t store.Turn) (bool, error) {
	switch t.Role {
	case "builder", "reviewer", "integrator", "committee":
	default:
		return false, nil
	}
	if t.Type == "investigate" || t.Outcome == "asked" || t.Outcome == "" {
		return false, nil
	}
	changed, err := designChanged(tx.Reader(), t)
	if !changed && err == nil {
		ws, err := tx.Reader().Subject(t.Workstream)
		if err != nil {
			return false, err
		}
		data, err := Workstream(ws)
		if err != nil {
			return false, err
		}
		changed = data.IntentRevision != t.IntentRevision
	}
	if !changed || err != nil {
		return false, err
	}
	s, err := tx.Reader().Subject(t.Subject)
	if err != nil {
		return false, err
	}
	_, err = f.Queue(tx, s, t.Type, t.Role, t.Thread, "The shared design or approved intent changed before your result was accepted. Reconcile your work and verification against the current records.", t.Cause)
	return true, err
}
