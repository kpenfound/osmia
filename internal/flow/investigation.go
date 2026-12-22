package flow

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/redact"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type investigation struct {
	Requester       string
	Unit, Placement string
	Host            config.BuilderHost
	Commits         map[string]string
	Notify          string
}

func (f *Factory) investigate(group store.Subject, t store.Turn) turns.Tool {
	return turns.Tool{Name: "investigate", Description: "Commission an independent builder experiment, without changing the candidate. Supply a stable key and question. Uses current branch heads, optionally a saved unit candidate in the primary workstream. Give a workers placement name for a native requirement. Optionally notify a builder unit ID.", Schema: schema(`"workstream":{"type":"string"},"key":{"type":"string"},"question":{"type":"string"},"placement":{"type":"string"},"unit":{"type":"string"},"notify":{"type":"string"}`, "workstream", "key", "question"), Call: func(ctx context.Context, raw json.RawMessage) (string, error) {
		var in struct{ Workstream, Key, Question, Placement, Unit, Notify string }
		if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Question) == "" || len(in.Question) > 8192 {
			return "", &core.Refused{Reason: "provide a key, workstream and question up to 8192 bytes"}
		}
		id := fmt.Sprintf("t_%x", sha256.Sum256([]byte(group.ID+"\x00"+participant(t)+"\x00"+in.Key)))[:28]
		err := f.Store.Update(ctx, func(tx *store.Tx) error {
			r := tx.Reader()
			if err := liveTurn(r, t); err != nil {
				return err
			}
			if old, err := r.Turn(id); err == nil {
				var prior investigation
				if json.Unmarshal(old.Assignment, &prior) != nil || prior.Unit != in.Unit || prior.Placement != in.Placement || prior.Notify != in.Notify || old.Note != in.Question || old.Workstream != in.Workstream {
					return &core.Refused{Reason: "key already used for different work"}
				}
				return nil
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			ws, err := f.inGroup(r, group, in.Workstream)
			if err != nil || ws.Kind != string(machine.Workstream) || f.Core.Table.IsTerminal(machine.Workstream, machine.State(ws.State)) {
				return &core.Refused{Reason: "choose a live workstream"}
			}
			task := investigation{Unit: in.Unit, Placement: in.Placement, Requester: participant(t), Commits: map[string]string{}, Notify: in.Notify}
			if in.Notify != "" {
				u, err := f.inGroup(r, group, in.Notify)
				if err != nil || u.Kind != "unit" {
					return &core.Refused{Reason: "notify a builder in this group"}
				}
			}
			if in.Placement != "" {
				_, p, err := f.Project(r, ws.Project)
				if err != nil {
					return err
				}
				h, ok := f.Config.BuilderHosts[in.Placement]
				if !ok || h.Upstream != p.Upstream {
					return &core.Refused{Reason: "placement is not authorized for this project"}
				}
				task.Host = h
			}
			members, err := r.Members(group.ID)
			if err != nil {
				return err
			}
			for _, m := range members {
				d, err := Workstream(m)
				if err != nil {
					return err
				}
				if d.Head != "" {
					task.Commits[m.Project] = d.Head
				} else if d.Seal != nil {
					task.Commits[m.Project] = d.Seal.Base
				}
			}
			if in.Unit != "" {
				u, err := f.inGroup(r, group, in.Unit)
				var data struct{ Candidate string }
				if err != nil || u.Workstream != ws.ID || u.Kind != "unit" || u.Decode(&data) != nil || data.Candidate == "" {
					return &core.Refused{Reason: "no saved candidate for that unit"}
				}
				task.Commits[ws.Project] = data.Candidate
			}
			assignment, _ := json.Marshal(task)
			_, err = tx.QueueTurn(store.Turn{ID: id, Subject: group.ID, Workgroup: group.ID, Workstream: ws.ID, Project: ws.Project, Type: "investigate", Role: "builder", Thread: group.ID + "/" + id, Note: in.Question, Assignment: assignment, Cause: t.ID})
			if err != nil {
				return err
			}
			return tx.Append(store.Event{Project: ws.Project, Workstream: ws.ID, Workgroup: group.ID, Subject: group.ID, Actor: t.Role, Kind: "investigation", Summary: in.Question, Body: assignment})
		})
		return "Investigation " + id + "; evidence returns to team_inbox.", err
	}}
}

func (f *Factory) registerInvestigation() {
	f.Turns.Register(turns.Type{Name: "investigate", Role: "builder", Writable: true, Execute: true, Web: true, Outcome: true, Failure: func(tx *store.Tx, t store.Turn, final bool) error {
		if !final {
			return nil
		}
		t.Report, _ = json.Marshal("Investigation could not run: " + redact.Scrub(t.Error))
		return f.returnEvidence(tx, t)
	}, Prepare: f.prepareInvestigation})
	f.WhenTurnEnds("investigate", f.returnEvidence)
}

func (f *Factory) prepareInvestigation(ctx context.Context, t store.Turn) (turns.Prepared, error) {
	var task investigation
	if err := json.Unmarshal(t.Assignment, &task); err != nil {
		return turns.Prepared{}, err
	}
	projects := map[string]ProjectData{}
	names := map[string]string{}
	err := f.Store.View(ctx, func(r *store.Reader) error {
		for _, id := range append(slices.Sorted(maps.Keys(task.Commits)), t.Project) {
			s, p, err := f.Project(r, id)
			if err != nil {
				return err
			}
			names[id], projects[id] = s.Name, p
		}
		return nil
	})
	if err != nil {
		return turns.Prepared{}, err
	}
	git := f.Git(t.Project, projects[t.Project])
	if task.Commits[t.Project] == "" {
		tip, err := f.upstreamBase(ctx, git, projects[t.Project])
		if err != nil {
			return turns.Prepared{}, err
		}
		task.Commits[t.Project] = tip
		err = f.Store.Update(ctx, func(tx *store.Tx) error {
			current, err := tx.Reader().Turn(t.ID)
			if err != nil {
				return err
			}
			current.Assignment, _ = json.Marshal(task)
			return tx.SaveTurn(current, store.TurnRunning)
		})
		if err != nil {
			return turns.Prepared{}, err
		}
	}
	view, release, err := f.ExportView(ctx, git, t, task.Commits[t.Project], nil)
	if err != nil {
		return turns.Prepared{}, err
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "%s\nPrimary snapshot: %s at %s\n", t.Note, names[t.Project], task.Commits[t.Project])
	for _, id := range slices.Sorted(maps.Keys(task.Commits)) {
		if id == t.Project {
			continue
		}
		path := filepath.Join(ReferencesDir, names[id])
		if err := f.Git(id, projects[id]).Export(ctx, task.Commits[id], filepath.Join(view, path)); err != nil {
			release()
			return turns.Prepared{}, err
		}
		fmt.Fprintf(&prompt, "%s: %s at %s\n", path, projects[id].Upstream, task.Commits[id])
	}
	tool := turns.Tool{Name: "report_evidence", Description: "Record evidence and limitations, including what could not be verified. End your turn.", Schema: schema(`"report":{"type":"string"}`, "report"), Call: func(ctx context.Context, input json.RawMessage) (string, error) {
		var in struct{ Report string }
		if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.Report) == "" || len(in.Report) > readLimit {
			return "", &core.Refused{Reason: "give an account of up to 64 KiB"}
		}
		return "Evidence recorded.", f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, t.ID, "evidence", redact.Scrub(in.Report)) })
	}}
	return turns.Prepared{Prompt: prompt.String(), View: view, Release: release, Tools: []turns.Tool{tool}}, nil
}

// Unavailable records why a requested assignment cannot run without relaxing policy.
func (f *Factory) Unavailable(tx *store.Tx, t store.Turn, why string) error {
	if t.Type != "investigate" {
		_, err := f.Core.Open(tx, core.Ask{Kind: machine.WorkStuck, Subject: t.Subject, Question: why + " Choose a permitted placement before retrying."})
		return err
	}
	t.State, t.Error, t.Ended = store.TurnFailed, why, tx.Now()
	if err := tx.SaveTurn(t, store.TurnQueued); err != nil {
		return err
	}
	t.Report, _ = json.Marshal(why)
	return f.returnEvidence(tx, t)
}

func (f *Factory) returnEvidence(tx *store.Tx, t store.Turn) error {
	var task investigation
	if err := json.Unmarshal(t.Assignment, &task); err != nil {
		return err
	}
	var report string
	if err := json.Unmarshal(t.Report, &report); err != nil {
		return err
	}
	commits, _ := json.Marshal(task.Commits)
	text := fmt.Sprintf("%s\nWorker: %s. Requested environment: %s. Design: %d. Assignment commits: %s.\n%s", t.Note, firstNonEmpty(t.Client, "not recorded"), firstNonEmpty(task.Host.Environment, "default"), t.Design, commits, report)
	if _, err := tx.PutDocument(t.Workgroup, "evidence/"+t.ID+".md", text, "builder", 0); err != nil {
		return err
	}
	for _, to := range []string{task.Requester, task.Notify} {
		if to == "" {
			continue
		}
		if _, _, err := tx.Send(t.Workgroup, to, store.Message{From: t.ID, To: to, Text: text}); err != nil {
			return err
		}
	}
	if task.Requester == "manager" {
		return f.wakeManager(tx, t.Workgroup, "", "investigation")
	}
	group, err := tx.Reader().Subject(t.Workgroup)
	if err != nil {
		return err
	}
	ws, err := tx.Reader().Subject(t.Workstream)
	if err != nil {
		return err
	}
	return f.wakeArchitect(tx, group, ws)
}
