package core

import (
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

func decisionTiming(s store.Subject, d store.Decision, event string) store.Timing {
	return store.Timing{
		Kind: store.TimingDecision, Project: s.Project, Workgroup: s.Workgroup, Workstream: s.Workstream,
		Subject: s.ID, Coverage: store.TimingComplete,
		Fields: map[string]string{
			"subject_kind": s.Kind, "decision": d.ID, "decision_kind": d.Kind, "event": event, "holder": d.Answerer,
		},
	}
}

func (c *Core) recordDecisionTiming(tx *store.Tx, s store.Subject, d store.Decision, event, previous string, held time.Time) error {
	m := decisionTiming(s, d, event)
	if event == "opened" {
		m.EventAt = d.Opened
	} else {
		m.Start, m.End = held, tx.Now()
		if held.IsZero() || held.After(m.End) {
			m.Coverage = store.TimingPartial
		}
	}
	m.Fields["previous_holder"] = previous
	if d.Answer != nil {
		m.Fields["answered_by"] = d.Answer.By
	}
	if err := tx.AppendTiming(m); err != nil {
		return err
	}

	const owner = string(machine.AnswerOwner)
	wasOwner, isOwner := previous == owner, d.Answerer == owner
	if d.State != store.DecisionOpen {
		wasOwner, isOwner = isOwner, false
	}
	if wasOwner == isOwner {
		return nil
	}
	if s.Kind == string(machine.Workgroup) && ratificationDecision(d) {
		members, err := tx.Reader().Members(s.ID)
		if err != nil {
			return err
		}
		for _, member := range members {
			if atRatificationGate(member) {
				if err := recordOwnerGate(tx, member, d, "ratification", isOwner); err != nil {
					return err
				}
			}
		}
	}
	spec, _ := c.Table.Decision(machine.DecisionKind(d.Kind))
	if s.Kind == string(machine.Project) && (spec.Holds || d.Kind == string(machine.StorageRepair)) {
		return recordOwnerGate(tx, s, d, d.Kind, isOwner)
	}
	return nil
}

func ratificationDecision(d store.Decision) bool {
	return d.Kind == string(machine.Ratify) || d.Kind == string(machine.ShedOutcome)
}

func atRatificationGate(s store.Subject) bool {
	return s.Kind == string(machine.Workstream) && (s.State == string(machine.Sketched) || s.State == string(machine.InShed))
}

func recordRatificationMove(tx *store.Tx, from, to store.Subject) error {
	entering := atRatificationGate(to)
	if atRatificationGate(from) == entering || to.Workgroup == "" {
		return nil
	}
	open, err := tx.Reader().OpenDecisionsOn(to.Workgroup)
	if err != nil {
		return err
	}
	for _, d := range open {
		if ratificationDecision(d) && d.Answerer == string(machine.AnswerOwner) {
			if err := recordOwnerGate(tx, to, d, "ratification", entering); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordOwnerGate(tx *store.Tx, s store.Subject, d store.Decision, kind string, starts bool) error {
	event := "gate-end"
	if starts {
		event = "gate-start"
	}
	m := decisionTiming(s, d, event)
	m.EventAt = tx.Now()
	m.Fields["gate"], m.Fields["gate_kind"] = d.ID, kind
	m.Fields["holder"] = string(machine.AnswerOwner)
	return tx.AppendTiming(m)
}
