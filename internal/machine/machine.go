// Package machine holds the transition table: every state of every subject,
// the legal moves between states and the decisions that block a subject. It
// reads and writes nothing; internal/core applies it to stored state.
package machine

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Kind names a kind of subject, such as a workstream or a unit.
type Kind string

// State is one state of a subject. None is the state of a subject that does
// not exist yet.
type State string

// None is the state a subject is created from.
const None State = ""

// Authority is who may ask for a move. Owner may take every Manager move.
// Service moves are taken only by service code reacting to a recorded result.
type Authority string

// The authorities, from narrowest to widest among people.
const (
	Service Authority = "service"
	Manager Authority = "manager"
	Owner   Authority = "owner"
)

// Covers reports whether a holder of authority a may take a move that needs
// authority need.
func (a Authority) Covers(need Authority) bool {
	return a == need || a == Owner && need == Manager
}

// Requirement names a fact that must hold at the moment of a move. The caller
// of Table.Legal evaluates it against current state.
type Requirement string

// Entry names what the service does when a subject enters a state through a
// move. Effects are registered with internal/core by name.
type Entry string

// Move is one row of the table.
type Move struct {
	Subject  Kind
	From     State
	To       State
	Who      Authority
	Requires []Requirement
	Entry    Entry
}

// Table is the set of moves, the terminal states and the decision kinds.
type Table struct {
	moves       []Move
	terminal    map[Kind][]State
	ownerDriven []Kind
	decisions   map[DecisionKind]DecisionSpec
	labels      map[step]string
}

type step struct {
	subject  Kind
	from, to State
}

// Describe says what a move of subject to a state starts, in the words an
// answerer reads on the option that makes it. From is the state the move
// leaves; None describes the move from every state that has no words of its
// own.
func (t *Table) Describe(subject Kind, from, to State, label string) {
	if t.labels == nil {
		t.labels = map[step]string{}
	}
	t.labels[step{subject, from, to}] = label
}

// MoveLabel is the label of the option that moves subject from one state to
// another: what Describe recorded for the move, or the name of the state.
func (t *Table) MoveLabel(subject Kind, from, to State) string {
	if label := t.labels[step{subject, from, to}]; label != "" {
		return label
	}
	if label := t.labels[step{subject, None, to}]; label != "" {
		return label
	}
	if from == to {
		return "Restart " + show(to)
	}
	return "Move to " + show(to)
}

// ErrIllegal is the error of a move the table does not hold for the asker.
var ErrIllegal = errors.New("illegal move")

// Add appends rows for one subject kind. Each row's From may list several
// states; Add stores one Move per source state.
func (t *Table) Add(subject Kind, rows ...Row) {
	for _, r := range rows {
		for _, from := range r.From {
			t.moves = append(t.moves, Move{Subject: subject, From: from, To: r.To, Who: r.Who, Requires: r.Requires, Entry: r.Entry})
		}
	}
}

// Row is how a table is written: one target reached from several sources.
type Row struct {
	From     []State
	To       State
	Who      Authority
	Requires []Requirement
	Entry    Entry
}

// Terminal declares the states of subject that need no exit.
func (t *Table) Terminal(subject Kind, states ...State) {
	if t.terminal == nil {
		t.terminal = map[Kind][]State{}
	}
	t.terminal[subject] = append(t.terminal[subject], states...)
}

// OwnerDriven declares a subject kind that has no manager, such as a design
// session: its states need an owner exit only.
func (t *Table) OwnerDriven(subject Kind) { t.ownerDriven = append(t.ownerDriven, subject) }

// IsOwnerDriven reports whether subject was declared owner-driven.
func (t *Table) IsOwnerDriven(subject Kind) bool { return slices.Contains(t.ownerDriven, subject) }

// IsTerminal reports whether state is terminal for subject.
func (t *Table) IsTerminal(subject Kind, state State) bool {
	return slices.Contains(t.terminal[subject], state)
}

// Legal returns the move that takes subject from one state to another for an
// asker holding authority who. When several rows match, the one needing the
// least authority and the fewest requirements comes first. The caller still
// checks the returned move's requirements.
func (t *Table) Legal(subject Kind, from, to State, who Authority) ([]Move, error) {
	var found []Move
	denied := false
	for _, m := range t.moves {
		if m.Subject != subject || m.From != from || m.To != to {
			continue
		}
		if !who.Covers(m.Who) {
			denied = true
			continue
		}
		found = append(found, m)
	}
	if len(found) == 0 {
		if denied {
			return nil, fmt.Errorf("%w: moving a %s from %s to %s is not open to the %s", ErrIllegal, subject, show(from), show(to), who)
		}
		return nil, fmt.Errorf("%w: a %s cannot move from %s to %s; from %s it can move to %s", ErrIllegal, subject, show(from), show(to), show(from), strings.Join(t.targetNames(subject, from, who), ", "))
	}
	sort.SliceStable(found, func(i, j int) bool {
		if (found[i].Who == who) != (found[j].Who == who) {
			return found[i].Who == who
		}
		return len(found[i].Requires) < len(found[j].Requires)
	})
	return found, nil
}

// Targets lists the states an asker holding who may move subject to from a
// state, in table order without repeats.
func (t *Table) Targets(subject Kind, from State, who Authority) []State {
	var out []State
	for _, m := range t.moves {
		if m.Subject == subject && m.From == from && who.Covers(m.Who) && !slices.Contains(out, m.To) {
			out = append(out, m.To)
		}
	}
	return out
}

func (t *Table) targetNames(subject Kind, from State, who Authority) []string {
	var names []string
	for _, s := range t.Targets(subject, from, who) {
		names = append(names, show(s))
	}
	if len(names) == 0 {
		return []string{"nothing"}
	}
	return names
}

func show(s State) string {
	if s == None {
		return "(none)"
	}
	return string(s)
}

// States lists every state subject can be in, in table order.
func (t *Table) States(subject Kind) []State {
	var out []State
	add := func(s State) {
		if s != None && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, m := range t.moves {
		if m.Subject == subject {
			add(m.From)
			add(m.To)
		}
	}
	return out
}

// Kinds lists the subject kinds of the table, in table order.
func (t *Table) Kinds() []Kind {
	var out []Kind
	for _, m := range t.moves {
		if !slices.Contains(out, m.Subject) {
			out = append(out, m.Subject)
		}
	}
	return out
}

// Moves returns every row of the table.
func (t *Table) Moves() []Move { return slices.Clone(t.moves) }

// Validate checks the rule that keeps work from getting stuck: every
// non-terminal state of every subject has a move the manager may ask for,
// which the owner may ask for too. It also checks that every decision option
// names a move the table holds. It reports every fault it finds.
func (t *Table) Validate() error {
	var faults []string
	for _, kind := range t.Kinds() {
		for _, state := range t.States(kind) {
			if t.IsTerminal(kind, state) {
				continue
			}
			who := Manager
			if t.IsOwnerDriven(kind) {
				who = Owner
			}
			if len(t.Targets(kind, state, who)) == 0 {
				faults = append(faults, fmt.Sprintf("%s state %s has no move the %s may take", kind, state, who))
			}
		}
	}
	for _, kind := range t.Kinds() {
		for _, state := range t.terminal[kind] {
			for _, m := range t.moves {
				if m.Subject == kind && m.From == state && m.Who != Service {
					faults = append(faults, fmt.Sprintf("%s state %s is terminal but has a %s move to %s", kind, state, m.Who, m.To))
				}
			}
		}
	}
	faults = append(faults, t.decisionFaults()...)
	if len(faults) == 0 {
		return nil
	}
	return errors.New("transition table: " + strings.Join(faults, "; "))
}
