package flow

import (
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/outbox"
	"github.com/kpenfound/osmia/internal/store"
)

func (f *Factory) hearsay(tx *store.Tx, owner bool, wire outbox.Wire) {
	if f.Config.Hearsay.URL == "" {
		return
	}
	source := f.Config.Hearsay.WorkSource
	if owner {
		source = f.Config.Hearsay.OwnerSource
	}
	wire.CreatedAt = tx.Now().Format(time.RFC3339)
	tx.Enqueue(wire.Project, outbox.HearsayPrefix+source, wire.Marshal())
}

func (f *Factory) describe(tx *store.Tx, owner bool, s store.Subject) {
	if f.Config.Hearsay.URL == "" {
		return
	}
	if project, err := tx.Reader().Subject(s.Project); err == nil {
		f.hearsay(tx, owner, outbox.Wire{Kind: "project", Project: s.Project, Name: project.Name})
	}
	if s.Workstream == "" {
		return
	}
	if ws, err := tx.Reader().Subject(s.Workstream); err == nil {
		f.hearsay(tx, owner, outbox.Wire{Kind: "workstream", Project: s.Project, Workstream: ws.ID, Name: ws.Name, State: ws.State})
	}
}

// remember queues a document-shaped record for Hearsay: a ratified spec, an
// approved revision, a charter change.
func (f *Factory) remember(tx *store.Tx, s store.Subject, name, summary, body string) {
	if f.Config.Hearsay.URL == "" {
		return
	}
	f.describe(tx, true, s)
	f.hearsay(tx, true, outbox.Wire{Kind: "document", Project: s.Project, Workstream: s.Workstream, Document: s.ID + "/" + name, Name: summary, Body: body})
}

// decided queues an answered decision for Hearsay. The owner's answers go to
// the owner source; the manager's and Jev's go to the work source.
func (f *Factory) decided(tx *store.Tx, d store.Decision) {
	if f.Config.Hearsay.URL == "" || d.Answer == nil {
		return
	}
	switch machine.DecisionKind(d.Kind) {
	case machine.Question, machine.OwnerQuestion, machine.Ratify, machine.PlanRevision, machine.IntentRevision, machine.Deliver, machine.NoChangeNeeded:
	default:
		return
	}
	s, err := tx.Reader().Subject(d.Subject)
	if err != nil {
		return
	}
	owner := d.Answer.By == string(machine.AnswerOwner)
	f.describe(tx, owner, s)
	outcome := d.Answer.Option
	for _, o := range d.Options {
		if o.Name == d.Answer.Option {
			outcome = o.Label
		}
	}
	f.hearsay(tx, owner, outbox.Wire{Kind: "decision", Project: s.Project, Workstream: s.Workstream, Decision: d.ID, Question: d.Question, Context: d.Detail, Outcome: outcome, Rationale: d.Answer.Text, Decider: d.Answer.By})
}

// notify queues a new owner decision for the notification webhook.
func (f *Factory) notify(tx *store.Tx, d store.Decision) {
	if f.Config.Notify.Webhook == "" {
		return
	}
	tx.Enqueue(d.Project, outbox.Webhook, map[string]string{"decision": d.ID, "kind": d.Kind, "question": d.Question, "recommendation": d.Recommendation, "workstream": d.Workstream, "workgroup": d.Workgroup})
}
