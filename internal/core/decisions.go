package core

import (
	"fmt"
	"slices"
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

// Ask describes a decision to open.
type Ask struct {
	Technical bool
	Kind      machine.DecisionKind
	Subject   string
	Question  string
	// Detail is the raw detail the card shows beneath the question.
	Detail string
	// Departures lists what a revision of intent changes that rests on
	// neither the brief nor the owner, one line each.
	Departures []string
	// Spend says what ratifying spends.
	Spend string
	// Recommendation is the option the opener recommends, with its reason,
	// and RecommendationBy the answerer who wrote it, when one did.
	Recommendation   string
	RecommendationBy machine.Answerer
	// Asker is the thread that asked, for a question an agent raised.
	Asker string
	// SkipJev opens the decision at the first answerer after Jev.
	SkipJev bool
	// Omit names options of the decision's kind that this decision does
	// not offer, because they cannot apply to its subject.
	Omit []string
	// Owner makes every option the owner's to pick, so that the answerers
	// before the owner can only pass the decision on with a recommendation.
	Owner bool
}

const movePrefix = "move:"

// recommender names the answerer whose pass set the option a decision carries
// as its recommendation, or "" when it carries none from a pass.
func recommender(d store.Decision) string {
	for i := len(d.Passed) - 1; i >= 0; i-- {
		if d.Passed[i].Option != "" && d.Passed[i].Option == d.Recommended {
			return d.Passed[i].By
		}
	}
	return ""
}

func (c *Core) options(spec machine.DecisionSpec, s store.Subject) []store.Option {
	var out []store.Option
	for _, o := range spec.Options {
		out = append(out, store.Option{Name: o.Name, Label: o.Label, Needs: string(o.Needs), Text: o.Text, Optional: o.Optional})
	}
	if !spec.Moves {
		return out
	}
	kind, from := machine.Kind(s.Kind), machine.State(s.State)
	manager := c.Table.Targets(kind, from, machine.Manager)
	for _, to := range c.Table.Targets(kind, from, machine.Owner) {
		o := store.Option{Name: movePrefix + string(to), Label: c.Table.MoveLabel(kind, from, to), Text: true, Move: string(to)}
		if !slices.Contains(manager, to) {
			o.Needs = string(machine.Owner)
		}
		out = append(out, o)
	}
	return out
}

// Open opens a decision that blocks a subject. Opening a decision of a kind
// the same asker already has open on the subject returns that decision.
func (c *Core) Open(tx *store.Tx, ask Ask) (store.Decision, error) {
	spec, ok := c.Table.Decision(ask.Kind)
	if !ok {
		return store.Decision{}, fmt.Errorf("unknown decision kind %s", ask.Kind)
	}
	r := tx.Reader()
	s, err := r.Subject(ask.Subject)
	if err != nil {
		return store.Decision{}, err
	}
	if !slices.Contains(spec.Subjects, machine.Kind(s.Kind)) {
		return store.Decision{}, fmt.Errorf("a %s decision cannot block a %s", ask.Kind, s.Kind)
	}
	open, err := r.OpenDecisionsOn(s.ID)
	if err != nil {
		return store.Decision{}, err
	}
	for _, d := range open {
		if d.Kind == string(ask.Kind) && d.Asker == ask.Asker {
			return d, nil
		}
	}
	answerer := spec.Chain[0]
	if answerer == machine.AnswerArchitect && !ask.Technical {
		answerer = spec.Chain[1]
	}
	if answerer == machine.AnswerJev && (ask.SkipJev || !c.Jev) {
		answerer = spec.Chain[1]
	}
	if shape := c.shapes[ask.Kind]; shape != nil {
		if err := shape(r, s, &ask); err != nil {
			return store.Decision{}, err
		}
	}
	options := slices.DeleteFunc(c.options(spec, s), func(o store.Option) bool { return slices.Contains(ask.Omit, o.Name) })
	if ask.Owner {
		for i := range options {
			options[i].Needs = string(machine.Owner)
		}
	}
	d, err := tx.OpenDecision(store.Decision{
		ID: NewID("d"), Kind: string(ask.Kind), Subject: s.ID, Project: s.Project, Workgroup: s.Workgroup, Workstream: s.Workstream,
		Answerer: string(answerer), Question: ask.Question, Detail: ask.Detail, Departures: ask.Departures, Spend: ask.Spend, Options: options,
		Recommendation: ask.Recommendation, RecommendationBy: string(ask.RecommendationBy), Asker: ask.Asker,
	})
	if err != nil {
		return d, err
	}
	if err := tx.Append(event(s, "decision-open", ServiceActor("core"), fmt.Sprintf("%s decision for the %s: %s", d.Kind, d.Answerer, d.Question), map[string]string{"decision": d.ID, "decision_kind": d.Kind, "answerer": d.Answerer})); err != nil {
		return d, err
	}
	if err := c.recordDecisionTiming(tx, s, d, "opened", "", time.Time{}); err != nil {
		return d, err
	}
	return d, c.waiting(tx, d)
}

func (c *Core) waiting(tx *store.Tx, d store.Decision) error {
	if c.Waiting == nil {
		return nil
	}
	return c.Waiting(tx, d)
}

// JevMay reports whether Jev may choose this option as offered on the decision.
func JevMay(spec machine.DecisionSpec, o store.Option) bool {
	return spec.May(machine.AnswerJev, machine.Option{Name: o.Name, Needs: machine.Authority(o.Needs), Text: o.Text, Optional: o.Optional})
}

func option(d store.Decision, name string) (store.Option, bool) {
	for _, o := range d.Options {
		if o.Name == name {
			return o, true
		}
	}
	return store.Option{}, false
}

// Answer answers an open decision. The answerer must be the one the decision
// waits on, or the owner, who may answer any decision. Answering runs the
// option's effect in the same transaction, and it is the only way a subject
// blocked on the decision resumes.
func (c *Core) Answer(tx *store.Tx, id string, by machine.Answerer, name, text string, confidence float64) error {
	r := tx.Reader()
	d, err := r.Decision(id)
	if err != nil {
		return err
	}
	if d.State != store.DecisionOpen {
		return refuse("decision %s is already %s", d.ID, d.State)
	}
	spec, ok := c.Table.Decision(machine.DecisionKind(d.Kind))
	if !ok {
		return fmt.Errorf("unknown decision kind %s", d.Kind)
	}
	if string(by) != d.Answerer && by != machine.AnswerOwner {
		return refuse("the %s decision waits on the %s, not the %s", d.Kind, d.Answerer, by)
	}
	chosen, ok := option(d, name)
	if !ok {
		var names []string
		for _, o := range d.Options {
			names = append(names, o.Name)
		}
		return refuse("the %s decision has no option %q; its options are %v", d.Kind, name, names)
	}
	authority := spec.AuthorityOf(by)
	need := machine.Authority(chosen.Needs)
	if need == "" {
		need = machine.Manager
	}
	if !authority.Covers(need) {
		return refuse("option %q of the %s decision is the %s's to pick", name, d.Kind, need)
	}
	if by == machine.AnswerJev && (!JevMay(spec, chosen) || text != "") {
		return refuse("Jev cannot give this answer to the %s decision", d.Kind)
	}
	answer := &store.Answer{Option: name, Text: text, By: string(by), Confidence: confidence}
	d.State, d.Answer, d.Closed = store.DecisionAnswered, answer, tx.Now()
	if err := tx.SaveDecision(d); err != nil {
		return err
	}
	s, err := r.Subject(d.Subject)
	if err != nil {
		return err
	}
	actor := Actor{authority, string(by)}
	if err := tx.Append(event(s, "decision-answered", actor, fmt.Sprintf("%s answered %s: %s", by, d.Kind, chosen.Label), map[string]any{"decision": d.ID, "decision_kind": d.Kind, "option": name, "by": string(by), "confidence": confidence, "started": d.Opened, "text": text, "question": d.Question, "label": chosen.Label, "recommended": d.Recommended, "recommended_by": recommender(d)})); err != nil {
		return err
	}
	if err := c.recordDecisionTiming(tx, s, d, "answered", "", d.Held); err != nil {
		return err
	}
	if c.Answered != nil {
		if err := c.Answered(tx, d); err != nil {
			return err
		}
	}
	if chosen.Move != "" {
		_, err := c.transition(tx, s.ID, machine.State(chosen.Move), actor, text, &d, answer)
		return err
	}
	declared, _ := spec.Option(name)
	effect := declared.Effect
	if effect.Move != machine.None {
		if _, err := c.transition(tx, s.ID, effect.Move, actor, text, &d, answer); err != nil {
			return err
		}
	}
	if effect.Open != "" {
		ask := Ask{Kind: effect.Open, Subject: s.ID, Question: d.Question, Detail: d.Detail, Departures: d.Departures, Spend: d.Spend}
		if text != "" {
			ask.Recommendation, ask.RecommendationBy = text, by
		} else if effect.Open != machine.Ratify {
			ask.Recommendation, ask.RecommendationBy = d.Recommendation, machine.Answerer(d.RecommendationBy)
		}
		if _, err := c.Open(tx, ask); err != nil {
			return err
		}
	}
	if effect.Run != "" {
		run := c.effects[effect.Run]
		if run == nil {
			return fmt.Errorf("effect %s is not implemented", effect.Run)
		}
		return run(tx, Entered{Subject: s, From: machine.State(s.State), Actor: actor, Note: text, Decision: &d, Answer: answer})
	}
	return nil
}

// Withdraw voids one open decision without moving its subject, for a cause
// that is gone while the subject stays where it is. Why says what changed. A
// decision that is not open is refused.
func (c *Core) Withdraw(tx *store.Tx, id, why string) error {
	r := tx.Reader()
	d, err := r.Decision(id)
	if err != nil {
		return err
	}
	if d.State != store.DecisionOpen {
		return refuse("decision %s is already %s", d.ID, d.State)
	}
	s, err := r.Subject(d.Subject)
	if err != nil {
		return err
	}
	return c.withdraw(tx, s, d, why, "withdrawn")
}

// Pass hands an open decision to the next answerer in its chain. The current
// answerer passes it, as does service code when the answerer did not answer
// in time. Recommendation, when not empty, replaces the card's recommendation,
// and recommended names the option it recommends, when it is one of them.
func (c *Core) Pass(tx *store.Tx, id string, by machine.Answerer, why, recommendation, recommended string) (store.Decision, error) {
	d, err := tx.Reader().Decision(id)
	if err != nil {
		return d, err
	}
	if d.State != store.DecisionOpen {
		return d, refuse("decision %s is already %s", d.ID, d.State)
	}
	if string(by) != d.Answerer {
		return d, refuse("the %s decision waits on the %s, not the %s", d.Kind, d.Answerer, by)
	}
	spec, _ := c.Table.Decision(machine.DecisionKind(d.Kind))
	next, ok := spec.Next(by)
	if !ok {
		return d, refuse("the %s decision has nobody after the %s", d.Kind, by)
	}
	held := d.Held
	d.Passed = append(d.Passed, store.Pass{By: string(by), Why: why, Option: recommended, At: tx.Now()})
	d.Answerer, d.Held = string(next), tx.Now()
	if recommended != "" && !slices.ContainsFunc(d.Options, func(o store.Option) bool { return o.Name == recommended }) {
		return d, refuse("%q is not an option of the %s decision", recommended, d.Kind)
	}
	if recommendation != "" || recommended != "" {
		d.Recommended = recommended
	}
	if recommendation != "" {
		d.Recommendation, d.RecommendationBy = recommendation, string(by)
	}
	if err := tx.SaveDecision(d); err != nil {
		return d, err
	}
	s, err := tx.Reader().Subject(d.Subject)
	if err != nil {
		return d, err
	}
	if err := tx.Append(event(s, "decision-passed", Actor{Name: string(by)}, fmt.Sprintf("%s decision passed from the %s to the %s", d.Kind, by, next), map[string]any{"decision": d.ID, "decision_kind": d.Kind, "by": string(by), "answerer": string(next), "started": d.Held, "why": why})); err != nil {
		return d, err
	}
	if err := c.recordDecisionTiming(tx, s, d, "transferred", string(by), held); err != nil {
		return d, err
	}
	return d, c.waiting(tx, d)
}

// Blocked reports why a subject may not run work now: an open decision names
// it, or a decision that holds its whole workstream or project is open. An
// empty reason means nothing blocks it.
func (c *Core) Blocked(r *store.Reader, s store.Subject) (string, error) {
	for _, id := range []string{s.ID, s.Workstream, s.Project} {
		if id == "" {
			continue
		}
		open, err := r.OpenDecisionsOn(id)
		if err != nil {
			return "", err
		}
		for _, d := range open {
			spec, _ := c.Table.Decision(machine.DecisionKind(d.Kind))
			if id == s.ID || spec.Holds {
				return fmt.Sprintf("waits on the %s to answer a %s decision", d.Answerer, d.Kind), nil
			}
		}
	}
	return "", nil
}

func (c *Core) inProgress(s store.Subject) bool {
	kind := machine.Kind(s.Kind)
	return !c.Table.IsTerminal(kind, machine.State(s.State)) && !c.Table.IsOwnerDriven(kind)
}

func (c *Core) liveChild(s store.Subject) bool {
	return s.Workstream != "" && s.Workstream != s.ID && c.inProgress(s)
}

// Sweep finds what the stuck policy acts on. It opens a stalled decision for
// every non-terminal subject that has no work, no open decision, no live
// dependency and no running wait. It voids a stalled decision whose subject
// has something moving it again, so a recovery question never stands beside
// the work or the decision that made it moot. It passes to the owner every
// decision that has waited on the manager longer than StallAfter. It returns
// how many it opened and how many it passed.
func (c *Core) Sweep(tx *store.Tx, now time.Time) (stalled, passed int, err error) {
	r := tx.Reader()
	subjects, err := r.All()
	if err != nil {
		return 0, 0, err
	}
	turns, err := r.ActiveTurns()
	if err != nil {
		return 0, 0, err
	}
	operations, err := r.ActiveOperations()
	if err != nil {
		return 0, 0, err
	}
	decisions, err := r.OpenDecisions()
	if err != nil {
		return 0, 0, err
	}
	work, waiting, children := map[string]int{}, map[string]int{}, map[string]int{}
	recovery, void := map[string][]store.Decision{}, map[string]bool{}
	for _, u := range turns {
		work[u.Subject]++
	}
	watchingPull := map[string]bool{}
	for _, o := range operations {
		if o.Action == machine.WatchPullRequest {
			watchingPull[o.Subject] = true
		} else {
			work[o.Subject]++
		}
	}
	for _, d := range decisions {
		if d.Kind == string(machine.Stalled) {
			recovery[d.Subject] = append(recovery[d.Subject], d)
			continue
		}
		waiting[d.Subject]++
	}
	kinds := c.Table.Kinds()
	subjects = slices.DeleteFunc(subjects, func(s store.Subject) bool { return !slices.Contains(kinds, machine.Kind(s.Kind)) })
	for _, s := range subjects {
		if c.liveChild(s) {
			children[s.Workstream]++
		}
	}
	for _, s := range subjects {
		if !c.inProgress(s) {
			continue
		}
		live := machine.Liveness{Work: work[s.ID], Decisions: waiting[s.ID], Until: s.Wait}
		if s.Kind == string(machine.Workstream) {
			if s.State == string(machine.Delivered) && watchingPull[s.ID] {
				live.Work++
			}
			live.Decisions += waiting[s.Workgroup]
			live.Dependency = children[s.ID] > 0
		}
		if extra := c.live[machine.Kind(s.Kind)]; extra != nil {
			more, err := extra(r, s)
			if err != nil {
				return stalled, passed, err
			}
			live.Work += more.Work
			live.Dependency = live.Dependency || more.Dependency
			if more.Until.After(live.Until) {
				live.Until = more.Until
			}
		}
		if !live.Stalled(now) {
			for _, d := range recovery[s.ID] {
				if err := c.withdraw(tx, s, d, fmt.Sprintf("the %s is moving again", s.Kind), "withdrawn"); err != nil {
					return stalled, passed, err
				}
				void[d.ID] = true
			}
			continue
		}
		if len(recovery[s.ID]) != 0 {
			continue
		}
		if _, err := c.Open(tx, Ask{Kind: machine.Stalled, Subject: s.ID, Question: fmt.Sprintf("%s %s is %s and nothing is moving it. What should happen?", s.Kind, label(s), s.State)}); err != nil {
			return stalled, passed, err
		}
		stalled++
	}
	if c.StallAfter <= 0 {
		return stalled, passed, nil
	}
	for _, d := range decisions {
		by := machine.Answerer(d.Answerer)
		if void[d.ID] || by != machine.AnswerManager && by != machine.AnswerArchitect || now.Sub(d.Held) < c.StallAfter {
			continue
		}
		if _, err := c.Pass(tx, d.ID, by, fmt.Sprintf("the %s did not answer within %s", by, c.StallAfter), "", ""); err != nil {
			return stalled, passed, err
		}
		passed++
	}
	return stalled, passed, nil
}
