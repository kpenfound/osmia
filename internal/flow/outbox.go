package flow

import (
	"encoding/json"
	"time"

	hearsay "github.com/kpenfound/hearsay/client"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/outbox"
	"github.com/kpenfound/osmia/internal/store"
)

func (f *Factory) hearsay(tx *store.Tx, rec hearsay.Record) {
	if f.Config.Hearsay.URL == "" {
		return
	}
	rec.CreatedAt = tx.Now().UTC().Truncate(time.Second)
	payload, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tx.Enqueue(rec.Project, outbox.HearsayPrefix+f.Config.Hearsay.Source, json.RawMessage(payload))
}

// describe queues the project and the workstream a record belongs to.
func (f *Factory) describe(tx *store.Tx, s store.Subject) {
	if f.Config.Hearsay.URL == "" {
		return
	}
	if project, err := tx.Reader().Subject(s.Project); err == nil {
		f.hearsay(tx, hearsay.Record{Kind: "project", Project: s.Project, Name: firstNonEmpty(project.Name, s.Project)})
	}
	if s.Workstream == "" {
		return
	}
	if ws, err := tx.Reader().Subject(s.Workstream); err == nil {
		state := "started"
		switch machine.State(ws.State) {
		case machine.Handed, machine.Sketched, machine.InShed:
			state = "proposed"
		}
		f.hearsay(tx, hearsay.Record{Kind: "workstream", Project: s.Project, Workstream: ws.ID, Name: firstNonEmpty(ws.Name, ws.ID), State: state, Status: ws.State})
	}
}

// remember queues a document-shaped record for Hearsay: a ratified spec, an
// approved revision, a charter change.
func (f *Factory) remember(tx *store.Tx, s store.Subject, name, summary, body string) {
	if f.Config.Hearsay.URL == "" {
		return
	}
	f.describe(tx, s)
	f.hearsay(tx, hearsay.Record{Kind: "document", Project: s.Project, Workstream: s.Workstream, Document: s.ID + "/" + name, Name: summary, Body: body})
}

// decided queues the owner's answer to a question for Hearsay, as a decision
// the owner made. No other decision is project memory: the others record a step of
// one workstream, and what they approve is published as a document.
func (f *Factory) decided(tx *store.Tx, d store.Decision) {
	if f.Config.Hearsay.URL == "" || d.Answer == nil || d.Answer.By != string(machine.AnswerOwner) {
		return
	}
	if kind := machine.DecisionKind(d.Kind); kind != machine.Question && kind != machine.OwnerQuestion {
		return
	}
	s, err := tx.Reader().Subject(d.Subject)
	if err != nil {
		return
	}
	f.describe(tx, s)
	outcome := d.Answer.Option
	for _, o := range d.Options {
		if o.Name == d.Answer.Option {
			outcome = o.Label
		}
	}
	context := d.Question
	if d.Detail != "" {
		context += "\n\n" + d.Detail
	}
	f.hearsay(tx, hearsay.Record{Kind: "decision", Project: s.Project, Workstream: s.Workstream, Decision: d.ID, Context: context, Outcome: outcome, Rationale: d.Answer.Text, Decider: "owner"})
}

// notify queues a new owner decision for the notification webhook.
func (f *Factory) notify(tx *store.Tx, d store.Decision) {
	if f.Config.Notify.Webhook == "" {
		return
	}
	tx.Enqueue(d.Project, outbox.Webhook, map[string]string{"decision": d.ID, "kind": d.Kind, "question": d.Question, "recommendation": d.Recommendation, "workstream": d.Workstream, "workgroup": d.Workgroup})
}
