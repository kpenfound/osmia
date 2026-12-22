// Package core is the only code that changes a subject's state. It applies
// the transition table of internal/machine to the rows of internal/store:
// moves, decisions, what blocks a subject and what leaves it stalled.
package core

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// Actor is who asks for a move: the authority it holds and the name history
// records.
type Actor struct {
	Authority machine.Authority
	Name      string
}

// The actors that are not service code.
var (
	OwnerActor   = Actor{machine.Owner, "owner"}
	ManagerActor = Actor{machine.Manager, "manager"}
)

// ServiceActor is service code reacting to a recorded result; part names the
// part of the service.
func ServiceActor(part string) Actor { return Actor{machine.Service, part} }

// Entered is what an entry effect is told about the move that ran it.
type Entered struct {
	Subject store.Subject
	From    machine.State
	Actor   Actor
	Note    string
	// Decision is the decision whose answer caused the move or effect, and
	// Answer that answer, when there is one.
	Decision *store.Decision
	Answer   *store.Answer
}

// Effect is what the service does when a subject enters a state or a decision
// option is picked. It runs inside the transaction of the move.
type Effect func(tx *store.Tx, in Entered) error

// Check evaluates one requirement of a move against current state. It returns
// why the requirement does not hold.
type Check func(r *store.Reader, s store.Subject) (ok bool, why string, err error)

// Live reports what, beyond turns, operations, decisions and a recorded wait,
// keeps a subject of one kind from being stalled.
type Live func(r *store.Reader, s store.Subject) (machine.Liveness, error)

// Core applies a table to a store.
type Core struct {
	Table *machine.Table
	// StallAfter is how long a decision may wait on the manager before it
	// moves to the owner. Zero never moves it.
	StallAfter time.Duration
	// Jev is true when Jev is configured. Without it a decision whose
	// chain starts with Jev opens at the next answerer.
	Jev bool
	// Moved is called in the transaction of every move, after the subject
	// has its new state and before the move's entry effect runs.
	Moved func(tx *store.Tx, s store.Subject) error
	// Waiting is called in the transaction that makes a decision wait on
	// an answerer: when it opens and when it is passed.
	Waiting func(tx *store.Tx, d store.Decision) error
	// Answered is called in the transaction that answers a decision,
	// before the answer's effect runs.
	Answered func(tx *store.Tx, d store.Decision) error

	effects map[machine.Entry]Effect
	checks  map[machine.Requirement]Check
	live    map[machine.Kind]Live
	shapes  map[machine.DecisionKind]Shape
}

// Shape adjusts a decision of one kind as it opens, from what is true of its
// subject then: it may add to the detail and leave out options that cannot
// apply.
type Shape func(r *store.Reader, s store.Subject, ask *Ask) error

// Shaping registers the shape of a decision kind.
func (c *Core) Shaping(kind machine.DecisionKind, shape Shape) {
	if c.shapes == nil {
		c.shapes = map[machine.DecisionKind]Shape{}
	}
	c.shapes[kind] = shape
}

// New returns a core over table with no effects or checks registered.
func New(table *machine.Table) *Core {
	return &Core{Table: table, effects: map[machine.Entry]Effect{}, checks: map[machine.Requirement]Check{}, live: map[machine.Kind]Live{}}
}

// On registers the effect of an entry.
func (c *Core) On(entry machine.Entry, effect Effect) { c.effects[entry] = effect }

// Require registers the check of a requirement.
func (c *Core) Require(requirement machine.Requirement, check Check) { c.checks[requirement] = check }

// Liveness registers what keeps subjects of a kind live.
func (c *Core) Liveness(kind machine.Kind, live Live) { c.live[kind] = live }

// Ready checks that the table is valid and that every entry and requirement
// it names is registered. The service refuses to start when it fails.
func (c *Core) Ready() error {
	if err := c.Table.Validate(); err != nil {
		return err
	}
	var missing []string
	note := func(what string, name string) {
		if entry := what + " " + name; !slices.Contains(missing, entry) {
			missing = append(missing, entry)
		}
	}
	for _, m := range c.Table.Moves() {
		if m.Entry != "" && c.effects[m.Entry] == nil {
			note("effect", string(m.Entry))
		}
		for _, r := range m.Requires {
			if c.checks[r] == nil {
				note("requirement", string(r))
			}
		}
	}
	for _, kind := range c.Table.DecisionKinds() {
		spec, _ := c.Table.Decision(kind)
		for _, o := range spec.Options {
			if o.Effect.Run != "" && c.effects[o.Effect.Run] == nil {
				note("effect", string(o.Effect.Run))
			}
		}
	}
	if len(missing) != 0 {
		slices.Sort(missing)
		return errors.New("transition table names what nothing implements: " + strings.Join(missing, ", "))
	}
	return nil
}

// NewID returns a new identifier with a prefix that names what it identifies.
func NewID(prefix string) string { return prefix + "_" + strings.ToLower(rand.Text()) }

// Refused is the error of a move or answer that current state does not allow.
// It changes nothing.
type Refused struct{ Reason string }

func (e *Refused) Error() string { return e.Reason }

func refuse(format string, args ...any) error { return &Refused{fmt.Sprintf(format, args...)} }

type transitionBody struct {
	SubjectKind string `json:"subject_kind"`
	Name        string `json:"name,omitempty"`
	From        string `json:"from"`
	To          string `json:"to"`
	Note        string `json:"note,omitempty"`
}

func event(s store.Subject, kind string, actor Actor, summary string, body any) store.Event {
	e := store.Event{Project: s.Project, Workgroup: s.Workgroup, Workstream: s.Workstream, Subject: s.ID, Kind: kind, Actor: actor.Name, Summary: summary}
	if body != nil {
		e.Body, _ = json.Marshal(body)
	}
	return e
}

// Create inserts a subject through the table's move from no state. The
// subject's State field names the state to create it in.
func (c *Core) Create(tx *store.Tx, s store.Subject, data any, actor Actor, note string) (store.Subject, error) {
	to := machine.State(s.State)
	move, err := c.legal(tx.Reader(), s, machine.None, to, actor)
	if err != nil {
		return store.Subject{}, err
	}
	created, err := tx.Create(s, data)
	if err != nil {
		return store.Subject{}, err
	}
	if err := tx.Append(event(created, "transition", actor, fmt.Sprintf("%s created %s", created.Kind, to), transitionBody{created.Kind, created.Name, "", string(to), note})); err != nil {
		return store.Subject{}, err
	}
	if c.liveChild(created) {
		open, err := tx.Reader().OpenDecisionsOn(created.Workstream)
		if err != nil {
			return created, err
		}
		for _, d := range open {
			if d.Kind == string(machine.Stalled) {
				if err := c.Withdraw(tx, d.ID, "the workstream now has a live "+created.Kind); err != nil {
					return created, err
				}
			}
		}
	}
	return created, c.enter(tx, move, Entered{Subject: created, From: machine.None, Actor: actor, Note: note})
}

// Transition moves a subject to a target state for an actor. It is the one
// way a subject changes state. A move the table does not hold for the actor,
// or whose requirements do not hold now, is refused with the reason and
// changes nothing. A move voids the subject's open decisions, except those
// whose kind survives a move.
func (c *Core) Transition(tx *store.Tx, id string, to machine.State, actor Actor, note string) (store.Subject, error) {
	return c.transition(tx, id, to, actor, note, nil, nil)
}

func (c *Core) legal(r *store.Reader, s store.Subject, from, to machine.State, actor Actor) (machine.Move, error) {
	moves, err := c.Table.Legal(machine.Kind(s.Kind), from, to, actor.Authority)
	if err != nil {
		return machine.Move{}, &Refused{strings.TrimPrefix(err.Error(), machine.ErrIllegal.Error()+": ")}
	}
	var reasons []string
	for _, m := range moves {
		unmet := ""
		for _, requirement := range m.Requires {
			check := c.checks[requirement]
			if check == nil {
				return machine.Move{}, fmt.Errorf("requirement %s has no check", requirement)
			}
			ok, why, err := check(r, s)
			if err != nil {
				return machine.Move{}, err
			}
			if !ok {
				unmet = why
				break
			}
		}
		if unmet == "" {
			return m, nil
		}
		reasons = append(reasons, unmet)
	}
	target := string(to)
	return machine.Move{}, refuse("%s %s stays %s and was not moved to %s: %s", s.Kind, label(s), display(from), target, strings.Join(reasons, "; "))
}

func display(s machine.State) string {
	if s == machine.None {
		return "uncreated"
	}
	return string(s)
}

func label(s store.Subject) string {
	if s.Name != "" {
		return s.Name
	}
	return s.ID
}

func (c *Core) transition(tx *store.Tx, id string, to machine.State, actor Actor, note string, cause *store.Decision, answer *store.Answer) (store.Subject, error) {
	r := tx.Reader()
	s, err := r.Subject(id)
	if err != nil {
		return s, err
	}
	from := machine.State(s.State)
	move, err := c.legal(r, s, from, to, actor)
	if err != nil {
		return s, err
	}
	moved, err := tx.SetState(s, string(to))
	if err != nil {
		return s, err
	}
	if err := c.void(tx, moved, cause, fmt.Sprintf("the %s moved to %s", moved.Kind, to)); err != nil {
		return s, err
	}
	if c.Moved != nil {
		if err := c.Moved(tx, moved); err != nil {
			return s, err
		}
	}
	summary := fmt.Sprintf("%s %s: %s to %s", moved.Kind, label(moved), from, to)
	if err := tx.Append(event(moved, "transition", actor, summary, transitionBody{moved.Kind, moved.Name, string(from), string(to), note})); err != nil {
		return s, err
	}
	if err := recordRatificationMove(tx, s, moved); err != nil {
		return s, err
	}
	return moved, c.enter(tx, move, Entered{Subject: moved, From: from, Actor: actor, Note: note, Decision: cause, Answer: answer})
}

func (c *Core) enter(tx *store.Tx, move machine.Move, in Entered) error {
	if move.Entry == "" {
		return nil
	}
	effect := c.effects[move.Entry]
	if effect == nil {
		return fmt.Errorf("entry %s has no effect", move.Entry)
	}
	return effect(tx, in)
}

func (c *Core) void(tx *store.Tx, s store.Subject, except *store.Decision, why string) error {
	open, err := tx.Reader().OpenDecisionsOn(s.ID)
	if err != nil {
		return err
	}
	for _, d := range open {
		if except != nil && d.ID == except.ID {
			continue
		}
		if spec, ok := c.Table.Decision(machine.DecisionKind(d.Kind)); ok && spec.Survives {
			continue
		}
		if err := c.withdraw(tx, s, d, why, "voided"); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) withdraw(tx *store.Tx, s store.Subject, d store.Decision, why, timingEvent string) error {
	d.State, d.Closed = store.DecisionVoid, tx.Now()
	if err := tx.SaveDecision(d); err != nil {
		return err
	}
	if err := tx.Append(event(s, "decision-void", ServiceActor("core"), fmt.Sprintf("%s decision void: %s", d.Kind, why), map[string]string{"decision": d.ID, "decision_kind": d.Kind, "answerer": d.Answerer})); err != nil {
		return err
	}
	return c.recordDecisionTiming(tx, s, d, timingEvent, "", d.Held)
}
