package machine

import (
	"fmt"
	"slices"
)

// DecisionKind names a kind of decision.
type DecisionKind string

// Answerer is one party that may answer a decision.
type Answerer string

// The answerers, in the order a chain lists them.
const (
	AnswerJev       Answerer = "jev"
	AnswerArchitect Answerer = "architect"
	AnswerManager   Answerer = "manager"
	AnswerOwner     Answerer = "owner"
)

// Effect is what answering with an option does. Move moves the decision's
// subject. Open opens another decision on the same subject. Run names an
// entry effect of internal/core. An option may set more than one.
type Effect struct {
	Move State
	Open DecisionKind
	Run  Entry
}

// Option is one answer a decision offers. Needs is the least authority that
// may pick it; empty means the manager. Text marks an option whose answer
// carries words the answerer writes. Optional lets a
// Text option be answered with those words left blank.
type Option struct {
	Name     string
	Label    string
	Needs    Authority
	Text     bool
	Optional bool
	Effect   Effect
}

// DecisionSpec describes one kind of decision: the subjects it can block, who
// answers in what order, and its options. Chain always ends with the owner.
// OwnerThreshold holds a Jev pick to the owner threshold and gives it the
// owner's authority. Moves adds every move the answerer may ask of the subject
// to the options. Survives keeps the decision open when its subject moves;
// every other decision is voided by a move of its subject. Holds blocks every
// subject of the workstream or project the decision names, where another
// decision blocks only its own subject.
type DecisionSpec struct {
	Kind           DecisionKind
	Subjects       []Kind
	Chain          []Answerer
	OwnerThreshold bool
	Options        []Option
	Moves          bool
	Survives       bool
	Holds          bool
}

// Decide registers decision kinds.
func (t *Table) Decide(specs ...DecisionSpec) {
	if t.decisions == nil {
		t.decisions = map[DecisionKind]DecisionSpec{}
	}
	for _, s := range specs {
		t.decisions[s.Kind] = s
	}
}

// Blocks adds subject kinds to the kinds a registered decision can block. A
// workstream kind uses it to let the spine's decisions name its own subjects.
func (t *Table) Blocks(kind DecisionKind, subjects ...Kind) {
	s := t.decisions[kind]
	s.Subjects = append(slices.Clone(s.Subjects), subjects...)
	t.decisions[kind] = s
}

// Decision returns the spec of a decision kind.
func (t *Table) Decision(kind DecisionKind) (DecisionSpec, bool) {
	s, ok := t.decisions[kind]
	return s, ok
}

// DecisionKinds lists the registered decision kinds in name order.
func (t *Table) DecisionKinds() []DecisionKind {
	out := make([]DecisionKind, 0, len(t.decisions))
	for k := range t.decisions {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// AuthorityOf is the authority an answerer acts with on a decision of this
// kind. Jev stands in for the owner on a decision held to the owner threshold
// and for the manager on every other.
func (s DecisionSpec) AuthorityOf(a Answerer) Authority {
	switch a {
	case AnswerOwner:
		return Owner
	case AnswerJev:
		if s.OwnerThreshold {
			return Owner
		}
	}
	return Manager
}

// Next returns the answerer after a in the chain.
func (s DecisionSpec) Next(a Answerer) (Answerer, bool) {
	i := slices.Index(s.Chain, a)
	if i < 0 || i+1 >= len(s.Chain) {
		return "", false
	}
	return s.Chain[i+1], true
}

// Option returns the option named name.
func (s DecisionSpec) Option(name string) (Option, bool) {
	for _, o := range s.Options {
		if o.Name == name {
			return o, true
		}
	}
	return Option{}, false
}

// May reports whether answerer a may pick option o of this decision.
func (s DecisionSpec) May(a Answerer, o Option) bool {
	need := o.Needs
	if need == "" {
		need = Manager
	}
	if a == AnswerJev {
		if s.Kind == IntentRevision {
			return o.Name == "approve" || o.Name == "redraft" && o.Optional
		}
		if o.Text {
			return false
		}
	}
	return s.AuthorityOf(a).Covers(need)
}

func (t *Table) decisionFaults() []string {
	var faults []string
	for _, kind := range t.DecisionKinds() {
		s := t.decisions[kind]
		if len(s.Chain) == 0 || s.Chain[len(s.Chain)-1] != AnswerOwner {
			faults = append(faults, fmt.Sprintf("decision %s does not end with the owner", kind))
		}
		if len(s.Options) == 0 && !s.Moves {
			faults = append(faults, fmt.Sprintf("decision %s offers no option", kind))
		}
		for _, o := range s.Options {
			if o.Effect.Open != "" {
				if _, ok := t.decisions[o.Effect.Open]; !ok {
					faults = append(faults, fmt.Sprintf("decision %s option %s opens unknown decision %s", kind, o.Name, o.Effect.Open))
				}
			}
			if o.Effect.Move == None {
				continue
			}
			need := o.Needs
			if need == "" {
				need = Manager
			}
			reachable := false
			for _, m := range t.moves {
				if slices.Contains(s.Subjects, m.Subject) && m.To == o.Effect.Move && need.Covers(m.Who) {
					reachable = true
				}
			}
			if !reachable {
				faults = append(faults, fmt.Sprintf("decision %s option %s moves its subject to %s, which no %s move reaches", kind, o.Name, o.Effect.Move, need))
			}
		}
	}
	return faults
}
