package feature

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/checkreport"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

// Unit is the subject kind of a unit of work.
const Unit machine.Kind = "unit"

// Unit states.
const (
	Planned      machine.State = "planned"
	Ready        machine.State = "ready"
	Implementing machine.State = "implementing"
	Checking     machine.State = "checking"
	Reviewing    machine.State = "reviewing"
	Approved     machine.State = "approved"
	Merged       machine.State = "merged"
	Removed      machine.State = "removed"
)

// Requirements of unit moves.
const (
	// DependenciesMerged holds when every unit the unit depends on merged.
	DependenciesMerged machine.Requirement = "unit-dependencies-merged"
	// Candidate holds when the unit has a recorded candidate.
	Candidate machine.Requirement = "unit-candidate"
	// Checked holds when a check run completed for the unit's candidate.
	Checked machine.Requirement = "unit-checked"
	// NotLanding holds while the unit's landing is not running.
	NotLanding machine.Requirement = "unit-not-landing"
)

const (
	enterImplement machine.Entry = "unit-implement"
	enterCheck     machine.Entry = "unit-check"
	enterReview    machine.Entry = "unit-review"
	enterApprove   machine.Entry = "unit-land"
	enterMerged    machine.Entry = "unit-landed"
)

// UnitStuck is the decision of a unit whose send-back budget is spent.
const UnitStuck machine.DecisionKind = "unit-stuck"

// sinceLastReview is the file of a follow-up reviewer's view that holds what
// the builder changed since the last review.
const sinceLastReview = "since-last-review.patch"

// checkOutputLimit bounds how much of a failed check run a builder is shown.
const checkOutputLimit = 48 << 10

// Verdict is a unit reviewer's verdict.
type Verdict struct {
	Decision string         `json:"decision"`
	Summary  string         `json:"summary"`
	Findings []flow.Finding `json:"findings,omitempty"`
	// Notes are remarks that do not send the unit back.
	Notes []string `json:"notes,omitempty"`
	// Title and Body are the pull request's title and description, which
	// the reviewer of a direct workstream writes.
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
	// Candidate is the commit the verdict is about, and Base the feature
	// branch commit that candidate was built on.
	Candidate string `json:"candidate"`
	Base      string `json:"base,omitempty"`
}

// UnitData is what a unit subject holds.
type UnitData struct {
	PlanUnit
	// Base is the feature branch commit the candidate was built on.
	Base      string            `json:"base,omitempty"`
	Candidate string            `json:"candidate,omitempty"`
	Report    string            `json:"report,omitempty"`
	Checks    *flow.CheckResult `json:"checks,omitempty"`
	// CheckedCandidate is the candidate Checks is about.
	CheckedCandidate string   `json:"checked_candidate,omitempty"`
	Verdict          *Verdict `json:"verdict,omitempty"`
	SendBacks        int      `json:"send_backs,omitempty"`
	// Stuck counts the times the unit ran out of send-backs.
	Stuck int `json:"stuck,omitempty"`
	// Reviewed counts the reviews of the unit that had findings.
	Reviewed int `json:"reviewed,omitempty"`
	// Open are the findings of the unit's last review that it landed
	// with, because it had used its reviews.
	Open []flow.Finding `json:"open,omitempty"`
	// Notes are the remarks of every review of the unit that did not send
	// it back.
	Notes []string `json:"notes,omitempty"`
	// Approval names who approved the candidate in place of a verdict.
	Approval string `json:"approval,omitempty"`
	Merged   string `json:"merged,omitempty"`
}

// Kind is the feature kind.
type Kind struct {
	f *flow.Factory
}

// Register adds the feature kind to a factory: its unit rows, its decision,
// its turn types and its operations.
func Register(f *flow.Factory) *Kind {
	k := &Kind{f: f}
	t := f.Core.Table
	started := []machine.State{Implementing, Checking, Reviewing, Approved}
	t.Add(Unit,
		machine.Row{From: []machine.State{machine.None}, To: Planned, Who: machine.Service},
		machine.Row{From: []machine.State{Planned}, To: Ready, Who: machine.Service},
		machine.Row{From: []machine.State{Planned}, To: Ready, Who: machine.Manager, Requires: []machine.Requirement{DependenciesMerged}},
		machine.Row{From: []machine.State{Ready}, To: Planned, Who: machine.Manager},
		machine.Row{From: []machine.State{Ready}, To: Implementing, Who: machine.Service, Entry: enterImplement},
		machine.Row{From: []machine.State{Implementing}, To: Checking, Who: machine.Service, Entry: enterCheck},
		machine.Row{From: []machine.State{Checking}, To: Reviewing, Who: machine.Service, Entry: enterReview},
		machine.Row{From: []machine.State{Checking, Reviewing, Approved}, To: Implementing, Who: machine.Service, Entry: enterImplement},
		machine.Row{From: []machine.State{Reviewing}, To: Approved, Who: machine.Service, Entry: enterApprove},
		machine.Row{From: []machine.State{Approved}, To: Reviewing, Who: machine.Service, Entry: enterReview},
		machine.Row{From: []machine.State{Approved}, To: Merged, Who: machine.Service, Entry: enterMerged},
		machine.Row{From: started, To: Implementing, Who: machine.Manager, Requires: []machine.Requirement{NotLanding}, Entry: enterImplement},
		machine.Row{From: started, To: Checking, Who: machine.Manager, Requires: []machine.Requirement{NotLanding, Candidate}, Entry: enterCheck},
		machine.Row{From: started, To: Reviewing, Who: machine.Manager, Requires: []machine.Requirement{NotLanding, Candidate, Checked}, Entry: enterReview},
		machine.Row{From: []machine.State{Implementing, Checking, Reviewing}, To: Approved, Who: machine.Owner, Requires: []machine.Requirement{Candidate}, Entry: enterApprove},
		machine.Row{From: []machine.State{Approved}, To: Approved, Who: machine.Manager, Requires: []machine.Requirement{NotLanding, Candidate}, Entry: enterApprove},
		machine.Row{From: []machine.State{Planned, Ready, Implementing, Checking, Reviewing}, To: Removed, Who: machine.Service},
		machine.Row{From: []machine.State{Removed}, To: Planned, Who: machine.Service},
	)
	t.Terminal(Unit, Merged, Removed)
	t.Decide(machine.DecisionSpec{Kind: UnitStuck, Subjects: []machine.Kind{Unit}, Chain: []machine.Answerer{machine.AnswerJev, machine.AnswerManager, machine.AnswerOwner}, Moves: true})
	for _, kind := range []machine.DecisionKind{machine.Question, machine.WorkStuck, machine.Stalled} {
		t.Blocks(kind, Unit)
	}

	c := f.Core
	c.Require(DependenciesMerged, k.dependenciesMerged)
	c.Require(Candidate, func(_ *store.Reader, s store.Subject) (bool, string, error) {
		data, err := unit(s)
		return data.Candidate != "", "it has no candidate yet: its builder has not finished a turn", err
	})
	c.Require(Checked, func(_ *store.Reader, s store.Subject) (bool, string, error) {
		data, err := unit(s)
		return data.Checks != nil && data.CheckedCandidate == data.Candidate, "no check run completed for its current candidate; move it to checking first", err
	})
	c.Require(NotLanding, func(r *store.Reader, s store.Subject) (bool, string, error) {
		operations, err := r.OperationsOn(s.ID)
		for _, op := range operations {
			if op.Action == "land" && op.State == store.OperationRunning {
				return false, "its landing is running; ask again when it has finished", err
			}
		}
		return true, "", err
	})
	c.Liveness(Unit, k.liveness)

	c.On(enterImplement, func(tx *store.Tx, in core.Entered) error {
		data, err := unit(in.Subject)
		if err != nil {
			return err
		}
		if in.Actor.Authority == machine.Owner && (data.SendBacks != 0 || data.Stuck != 0 || data.Reviewed != 0) {
			data.SendBacks, data.Stuck, data.Reviewed, data.Open = 0, 0, 0, nil
			if _, err := tx.SetData(in.Subject, data); err != nil {
				return err
			}
		}
		_, err = f.Queue(tx, in.Subject, "implement", "builder", in.Subject.Workstream+"/builder/"+in.Subject.Name, in.Note, "")
		return err
	})
	c.On(enterCheck, func(tx *store.Tx, in core.Entered) error {
		_, project, err := f.Project(tx.Reader(), in.Subject.Project)
		if err != nil {
			return err
		}
		if project.Checks == flow.AgentChecks {
			_, err = f.Queue(tx, in.Subject, "check-unit", "builder", in.Subject.Workstream+"/checker/"+in.Subject.Name, in.Note, "")
			return err
		}
		_, err = f.Start(tx, in.Subject, "unit-checks", nil)
		return err
	})
	c.On(enterReview, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "review-unit", "reviewer", in.Subject.Workstream+"/reviewer/"+in.Subject.Name, in.Note, "")
		return err
	})
	c.On(enterApprove, func(tx *store.Tx, in core.Entered) error {
		if in.Actor.Authority == machine.Owner {
			data, err := unit(in.Subject)
			if err != nil {
				return err
			}
			data.Approval = "owner"
			if _, err := tx.SetData(in.Subject, data); err != nil {
				return err
			}
		}
		_, err := f.Start(tx, in.Subject, "land", nil)
		return err
	})
	c.On(enterMerged, func(tx *store.Tx, in core.Entered) error {
		return f.Advance(tx, in.Subject.Workstream)
	})

	f.Turns.Register(
		turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true, Outcome: true, Recap: recapImplementation, Prepare: k.prepareImplement},
		turns.Type{Name: "check-unit", Role: "builder", Writable: true, Execute: true, Outcome: true, Prepare: k.prepareCheck},
		turns.Type{Name: "review-unit", Role: "reviewer", Outcome: true, Recap: recapVerdict, Prepare: k.prepareReview},
	)
	f.WhenTurnEnds("implement", k.implemented)
	f.WhenTurnEnds("check-unit", k.reported)
	f.WhenTurnEnds("review-unit", k.reviewed)
	f.Act("unit-checks", k.check, k.checked)
	f.Act("land", k.land, k.landed)
	f.AddKind(k)
	return k
}

func unit(s store.Subject) (UnitData, error) {
	var data UnitData
	err := s.Decode(&data)
	return data, err
}

// Name is the kind's name.
func (k *Kind) Name() string { return "feature" }

// Documents are the spec and the plan.
func (k *Kind) Documents() []string { return []string{SpecPath, PlanPath} }

// Validate checks a drafted spec and plan together.
func (k *Kind) Validate(documents map[string]string) error {
	return Validate(documents[SpecPath], documents[PlanPath])
}

// Guidance tells the architect what the two documents hold.
func (k *Kind) Guidance() string {
	return "`spec.md` is markdown with the intended behaviour, what the work must not do, and acceptance criteria as one numbered list. `plan.json` is a JSON object with a `units` list. A unit is one whole component, never a layer or a step of one. Each unit has `id` (lower-case letters, digits and hyphens), `title`, `task`, `acceptance` (a list of conditions someone using or reading the finished work could observe; each names behaviour, never a test that would prove it), `criteria` (the numbers of the spec criteria it serves), `depends_on` (unit ids) and `footprint` (path globs). Every criterion is served by at least one unit. A unit that can only be built once another project of this workgroup has merged names that project in `after` (a list of project names), and waits for it. A plan whose pull request must merge after another project's, with nothing waiting to be built, names that project in a top-level `after`."
}

func (k *Kind) units(r *store.Reader, workstream string) ([]store.Subject, error) {
	all, err := r.SubjectsOf(workstream)
	if err != nil {
		return nil, err
	}
	var out []store.Subject
	for _, s := range all {
		if s.Kind == string(Unit) {
			out = append(out, s)
		}
	}
	return out, nil
}

func inFlight(state string) bool {
	return slices.Contains([]string{string(Implementing), string(Checking), string(Reviewing), string(Approved)}, state)
}

// Step creates the units of the sealed plan, readies units whose
// dependencies merged and starts ready units whose footprints overlap no
// unit in flight.
func (k *Kind) Step(tx *store.Tx, ws store.Subject) (bool, error) {
	r := tx.Reader()
	units, err := k.units(r, ws.ID)
	if err != nil {
		return false, err
	}
	service := core.ServiceActor("feature")
	if len(units) == 0 {
		data, err := flow.Workstream(ws)
		if err != nil {
			return false, err
		}
		if data.Seal == nil {
			return false, errors.New("the workstream is building without a seal")
		}
		doc, err := r.Document(ws.ID, PlanPath, data.Seal.Pins[PlanPath])
		if err != nil {
			return false, err
		}
		plan, err := ParsePlan(doc.Content)
		if err != nil {
			return false, err
		}
		for _, u := range plan.Units {
			created, err := k.f.Core.Create(tx, store.Subject{ID: core.NewID("u"), Kind: string(Unit), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: u.ID, State: string(Planned)}, UnitData{PlanUnit: u}, service, "")
			if err != nil {
				return false, err
			}
			units = append(units, created)
		}
	}
	state := map[string]string{}
	for _, u := range units {
		state[u.Name] = u.State
	}
	for i, u := range units {
		if u.State != string(Planned) {
			continue
		}
		data, err := unit(u)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(data.DependsOn, func(dep string) bool { return state[dep] != string(Merged) }) {
			continue
		}
		if waits, err := k.awaited(r, ws, data); err != nil || len(waits) != 0 {
			if err != nil {
				return false, err
			}
			continue
		}
		if units[i], err = k.f.Core.Transition(tx, u.ID, Ready, service, ""); err != nil {
			return false, err
		}
	}
	var busy [][]string
	for _, u := range units {
		if inFlight(u.State) {
			data, err := unit(u)
			if err != nil {
				return false, err
			}
			busy = append(busy, data.Footprint)
		}
	}
	complete := true
	for _, u := range units {
		if u.State != string(Merged) && u.State != string(Removed) {
			complete = false
		}
		if u.State != string(Ready) {
			continue
		}
		data, err := unit(u)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(busy, func(other []string) bool { return Overlap(data.Footprint, other) }) {
			continue
		}
		if _, err := k.f.Core.Transition(tx, u.ID, Implementing, service, ""); err != nil {
			return false, err
		}
		busy = append(busy, data.Footprint)
	}
	return complete && len(units) > 0, nil
}

// PlanPath is the plan document.
func (k *Kind) PlanPath() string { return PlanPath }

func (k *Kind) plan(r *store.Reader, ws store.Subject) (Plan, error) {
	data, err := flow.Workstream(ws)
	if err != nil {
		return Plan{}, err
	}
	revision := 0
	if data.Seal != nil {
		revision = data.Seal.Pins[PlanPath]
	}
	doc, err := r.Document(ws.ID, PlanPath, revision)
	if err != nil {
		return Plan{}, err
	}
	return ParsePlan(doc.Content)
}

// After reads the projects the plan says must merge first.
func (k *Kind) After(r *store.Reader, ws store.Subject) ([]string, error) {
	plan, err := k.plan(r, ws)
	return plan.Waits(), err
}

// Revised brings the units in line with the plan a revision pinned: it adds
// the plan's new units, updates units that have not started, removes units
// the plan dropped unless they are approved or merged, and returns removed
// units the plan names again. A started unit the plan keeps is left with its
// task and its work.
func (k *Kind) Revised(tx *store.Tx, ws store.Subject) error {
	r := tx.Reader()
	plan, err := k.plan(r, ws)
	if err != nil {
		return err
	}
	units, err := k.units(r, ws.ID)
	if err != nil {
		return err
	}
	service := core.ServiceActor("feature")
	existing := map[string]store.Subject{}
	for _, u := range units {
		existing[u.Name] = u
	}
	planned := map[string]bool{}
	for _, p := range plan.Units {
		planned[p.ID] = true
		u, ok := existing[p.ID]
		switch {
		case !ok:
			if _, err := k.f.Core.Create(tx, store.Subject{ID: core.NewID("u"), Kind: string(Unit), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: p.ID, State: string(Planned)}, UnitData{PlanUnit: p}, service, ""); err != nil {
				return err
			}
		case u.State == string(Removed):
			if u, err = tx.SetData(u, UnitData{PlanUnit: p}); err != nil {
				return err
			}
			if _, err := k.f.Core.Transition(tx, u.ID, Planned, service, ""); err != nil {
				return err
			}
		case u.State == string(Planned) || u.State == string(Ready):
			if _, err := tx.SetData(u, UnitData{PlanUnit: p}); err != nil {
				return err
			}
		}
	}
	for _, u := range units {
		if !planned[u.Name] && slices.Contains([]string{string(Planned), string(Ready), string(Implementing), string(Checking), string(Reviewing)}, u.State) {
			if _, err := k.f.Core.Transition(tx, u.ID, Removed, service, "an applied revision dropped the unit"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Settled reports whether no unit is in flight.
func (k *Kind) Settled(r *store.Reader, ws store.Subject) (bool, string, error) {
	units, err := k.units(r, ws.ID)
	if err != nil {
		return false, "", err
	}
	var names []string
	for _, u := range units {
		if u.State != string(Merged) && u.State != string(Removed) {
			names = append(names, u.Name+" ("+u.State+")")
		}
	}
	if len(names) != 0 {
		return false, "these units have not merged: " + strings.Join(names, ", "), nil
	}
	return true, "", nil
}

// Summary lists the merged units with the criteria each serves.
func (k *Kind) Summary(r *store.Reader, ws store.Subject) (string, error) {
	units, err := k.units(r, ws.ID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	reported := false
	for _, u := range units {
		if u.State != string(Merged) {
			continue
		}
		data, err := unit(u)
		if err != nil {
			return "", err
		}
		var criteria []string
		for _, n := range data.Criteria {
			criteria = append(criteria, fmt.Sprint(n))
		}
		fmt.Fprintf(&b, "- %s (criteria %s)\n", data.Title, strings.Join(criteria, ", "))
		reported = reported || (data.Checks != nil && data.Checks.Reported)
	}
	if reported {
		b.WriteString("\nAn agent session ran each unit's tests and reported the result. The service ran no check of its own.\n")
	}
	return b.String(), nil
}

// Direct returns the spec and plan of a workstream built straight from its
// brief: the brief as the spec, and one unit that does what it asks.
func (k *Kind) Direct(title, brief string) map[string]string {
	spec := "# " + strings.TrimSpace(title) + "\n\n" + strings.TrimSpace(brief) + "\n"
	if len(Criteria(spec)) == 0 {
		spec += "\n## Acceptance\n\n1. The finished work does what this brief asks.\n"
	}
	plan, err := json.MarshalIndent(Plan{Units: []PlanUnit{{
		ID:         "work",
		Title:      strings.TrimSpace(title),
		Task:       "Do what the spec asks. The spec is the owner's brief, handed in to be built directly, with no architect's plan between it and you. Keep to what it asks for.",
		Acceptance: []string{"The finished work does what the brief asks, and nothing the brief does not ask for."},
		Criteria:   Criteria(spec),
	}}}, "", "  ")
	if err != nil || Validate(spec, string(plan)) != nil {
		return nil
	}
	return map[string]string{SpecPath: spec, PlanPath: string(plan)}
}

// Reviewed returns the review a direct workstream's units ended with.
func (k *Kind) Reviewed(r *store.Reader, ws store.Subject) (flow.DirectReview, error) {
	units, err := k.units(r, ws.ID)
	if err != nil {
		return flow.DirectReview{}, err
	}
	var out flow.DirectReview
	for _, u := range units {
		data, err := unit(u)
		if err != nil {
			return flow.DirectReview{}, err
		}
		if u.State != string(Merged) {
			continue
		}
		out.Open = append(out.Open, data.Open...)
		if v := data.Verdict; v != nil {
			out.Summary = strings.TrimSpace(out.Summary + "\n\n" + v.Summary)
			if v.Title != "" {
				out.Title, out.Body = v.Title, v.Body
			}
		}
	}
	return out, nil
}

// Grown says which of a draft's counts a redraft raised: its numbered
// criteria, its units, or the acceptance items of its units.
func (k *Kind) Grown(before, after map[string]string) string {
	count := func(docs map[string]string) (criteria, units, acceptance int) {
		criteria = len(Criteria(docs[SpecPath]))
		if plan, err := ParsePlan(docs[PlanPath]); err == nil {
			units = len(plan.Units)
			for _, u := range plan.Units {
				acceptance += len(u.Acceptance)
			}
		}
		return
	}
	wasCriteria, wasUnits, wasAcceptance := count(before)
	criteria, units, acceptance := count(after)
	var grown []string
	for _, c := range []struct {
		what    string
		was, is int
	}{{"numbered criteria", wasCriteria, criteria}, {"units", wasUnits, units}, {"acceptance items", wasAcceptance, acceptance}} {
		if c.was > 0 && c.is > c.was {
			grown = append(grown, fmt.Sprintf("the %s went from %d to %d", c.what, c.was, c.is))
		}
	}
	return strings.Join(grown, ", and ")
}

// Notes lists what the unit reviewers recorded without sending a unit back.
func (k *Kind) Notes(r *store.Reader, ws store.Subject) (string, error) {
	units, err := k.units(r, ws.ID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, u := range units {
		data, err := unit(u)
		if err != nil {
			return "", err
		}
		if u.State != string(Merged) {
			continue
		}
		for _, note := range data.Notes {
			fmt.Fprintf(&b, "- %s: %s\n", data.Title, note)
		}
		for _, finding := range data.Open {
			fmt.Fprintf(&b, "- %s: left open when the unit had used its reviews: %s Asked: %s\n", data.Title, finding.What, finding.Action)
		}
	}
	return b.String(), nil
}

func (k *Kind) dependenciesMerged(r *store.Reader, s store.Subject) (bool, string, error) {
	data, err := unit(s)
	if err != nil {
		return false, "", err
	}
	units, err := k.units(r, s.Workstream)
	if err != nil {
		return false, "", err
	}
	for _, other := range units {
		if slices.Contains(data.DependsOn, other.Name) && other.State != string(Merged) {
			return false, fmt.Sprintf("it depends on unit %s, which is %s", other.Name, other.State), nil
		}
	}
	ws, err := r.Subject(s.Workstream)
	if err != nil {
		return false, "", err
	}
	if waits, err := k.awaited(r, ws, data); err != nil || len(waits) != 0 {
		return false, fmt.Sprintf("it waits for the %s workstream of this workgroup to merge", strings.Join(waits, " and the ")), err
	}
	return true, "", nil
}

// awaited lists the projects a unit names in after whose workstream of the
// workgroup has not merged.
func (k *Kind) awaited(r *store.Reader, ws store.Subject, data UnitData) ([]string, error) {
	if len(data.After) == 0 {
		return nil, nil
	}
	pending, err := k.f.Awaited(r, ws)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range data.After {
		if slices.Contains(pending, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func (k *Kind) liveness(r *store.Reader, s store.Subject) (machine.Liveness, error) {
	if s.State != string(Planned) && s.State != string(Ready) {
		return machine.Liveness{}, nil
	}
	data, err := unit(s)
	if err != nil {
		return machine.Liveness{}, err
	}
	units, err := k.units(r, s.Workstream)
	if err != nil {
		return machine.Liveness{}, err
	}
	if s.State == string(Planned) && len(data.After) != 0 {
		ws, err := r.Subject(s.Workstream)
		if err != nil {
			return machine.Liveness{}, err
		}
		if waits, err := k.awaited(r, ws, data); err != nil || len(waits) != 0 {
			return machine.Liveness{Dependency: true}, err
		}
	}
	for _, other := range units {
		if other.ID == s.ID {
			continue
		}
		waitsOn := s.State == string(Planned) && slices.Contains(data.DependsOn, other.Name) && other.State != string(Merged) && other.State != string(Removed)
		if !waitsOn && s.State == string(Ready) && inFlight(other.State) {
			otherData, err := unit(other)
			if err != nil {
				return machine.Liveness{}, err
			}
			waitsOn = Overlap(data.Footprint, otherData.Footprint)
		}
		if waitsOn {
			return machine.Liveness{Dependency: true}, nil
		}
	}
	return machine.Liveness{}, nil
}

type unitContext struct {
	unit    store.Subject
	data    UnitData
	ws      store.Subject
	wsData  flow.WorkstreamData
	project flow.ProjectData
	spec    string
	charter string
	others  []store.Subject
	git     *workspace.Git
}

func (k *Kind) context(ctx context.Context, id string) (unitContext, error) {
	var c unitContext
	err := k.f.Store.View(ctx, func(r *store.Reader) (err error) {
		if c.unit, err = r.Subject(id); err != nil {
			return err
		}
		if c.data, err = unit(c.unit); err != nil {
			return err
		}
		if c.ws, err = r.Subject(c.unit.Workstream); err != nil {
			return err
		}
		if c.wsData, err = flow.Workstream(c.ws); err != nil {
			return err
		}
		if _, c.project, err = k.f.Project(r, c.ws.Project); err != nil {
			return err
		}
		if c.wsData.Seal != nil {
			if spec, err := r.Document(c.ws.ID, SpecPath, c.wsData.Seal.Pins[SpecPath]); err == nil {
				c.spec = spec.Content
			}
		}
		if charter, err := r.Document(c.ws.Project, "charter.md", 0); err == nil {
			c.charter = charter.Content
		}
		units, err := k.units(r, c.ws.ID)
		for _, u := range units {
			if u.ID != c.unit.ID && u.State != string(Removed) {
				c.others = append(c.others, u)
			}
		}
		return err
	})
	c.git = k.f.Git(c.ws.Project, c.project)
	return c, err
}

func (c unitContext) featureHead(ctx context.Context) (string, error) {
	head, found, err := c.git.Branch(ctx, c.wsData.Branch)
	if err != nil || !found {
		return "", fmt.Errorf("read the feature branch %s: %w", c.wsData.Branch, err)
	}
	return head, nil
}

func recapImplementation(turn store.Turn) (string, error) {
	if turn.Outcome != "done" {
		return "", nil
	}
	var summary string
	if err := json.Unmarshal(turn.Report, &summary); err != nil {
		return "", err
	}
	return "Builder: " + summary, nil
}

func recapVerdict(turn store.Turn) (string, error) {
	if turn.Outcome != "verdict" {
		return "", nil
	}
	var v Verdict
	if err := json.Unmarshal(turn.Report, &v); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Unit review of %s (%s): %s", v.Candidate, v.Decision, v.Summary)
	for i, finding := range v.Findings {
		fmt.Fprintf(&b, "\n%d. %s %s Asked: %s", i+1, finding.What, finding.Where, finding.Action)
	}
	return b.String(), nil
}

func (k *Kind) task(ctx context.Context, c unitContext, b *strings.Builder) error {
	if err := k.f.Store.View(ctx, func(r *store.Reader) error {
		return k.f.CorrectionContext(r, c.ws, b)
	}); err != nil {
		return err
	}
	if c.charter != "" {
		fmt.Fprintf(b, "## The project's charter\n\n%s\n\n", c.charter)
	}
	fmt.Fprintf(b, "## The spec\n\n%s\n\n## Your unit: %s\n\n%s\n\nAcceptance:\n", c.spec, c.data.Title, c.data.Task)
	for _, item := range c.data.Acceptance {
		fmt.Fprintf(b, "- %s\n", item)
	}
	b.WriteString("\n")
	if len(c.others) == 0 {
		return nil
	}
	b.WriteString("## The other units of the plan\n\nEach is a component of its own, built by another builder.\n\n")
	for _, u := range c.others {
		data, err := unit(u)
		if err != nil {
			continue
		}
		task := strings.Join(strings.Fields(data.Task), " ")
		if runes := []rune(task); len(runes) > 400 {
			task = string(runes[:400]) + "…"
		}
		fmt.Fprintf(b, "- %s (%s): %s. %s", u.Name, u.State, data.Title, task)
		if len(data.Footprint) != 0 {
			fmt.Fprintf(b, " It builds in %s.", strings.Join(data.Footprint, ", "))
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
	return nil
}

func (k *Kind) replayUnit(ctx context.Context, c unitContext, w workspace.Worktree, head string) (string, []string, error) {
	base, conflicts, err := c.git.ResumeUntilConflict(ctx, w)
	for err == nil && len(conflicts) == 0 {
		if base != "" {
			head, err = c.featureHead(ctx)
			if err != nil || head == base {
				break
			}
		}
		base = head
		_, conflicts, err = c.git.ReplayIn(ctx, w, base, k.f.Now())
	}
	return base, conflicts, err
}

func (k *Kind) prepareImplement(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
	c, err := k.context(ctx, turn.Subject)
	if err != nil {
		return turns.Prepared{}, err
	}
	head, err := c.featureHead(ctx)
	if err != nil {
		return turns.Prepared{}, err
	}
	acquired, err := c.git.Acquire(ctx, vcs.Request{Name: c.unit.ID, Ref: head, Branch: c.wsData.Branch + "--" + c.unit.Name})
	if err != nil {
		return turns.Prepared{}, fmt.Errorf("open the unit workspace: %w", err)
	}
	w := acquired.(workspace.Worktree)
	base, conflicts, err := k.replayUnit(ctx, c, w, head)
	if err != nil {
		return turns.Prepared{}, fmt.Errorf("bring the unit workspace onto the feature branch: %w", err)
	}
	view, capture, release, err := k.f.WritableView(turn, w)
	if err != nil {
		return turns.Prepared{}, err
	}
	var b strings.Builder
	if err := k.task(ctx, c, &b); err != nil {
		release()
		return turns.Prepared{}, err
	}
	if len(conflicts) != 0 {
		fmt.Fprintf(&b, "## Conflicts to resolve first\n\nThe feature branch moved under this unit and these files hold conflict markers: %s. Resolve them so that both the landed work and yours stand, and remove every marker.\n\n", strings.Join(conflicts, ", "))
	}
	if checks := c.data.Checks; checks != nil && checks.State == "failed" && checks.Output != "" {
		output, err := k.f.Store.Blob(checks.Output)
		if err != nil {
			release()
			return turns.Prepared{}, fmt.Errorf("read the failed checks' output: %w", err)
		}
		who := "The service ran the project's checks on your last candidate and they failed. This is their output, without the lines of the checks that passed"
		if checks.Reported {
			who = "An agent session ran the project's tests on your last candidate and reported that they failed. This is the output it reported"
		}
		fmt.Fprintf(&b, "## Output of the checks that failed\n\n%s:\n\n```text\n%s\n```\n\n", who, checkreport.Failures(string(output), checkOutputLimit))
	}
	fmt.Fprintf(&b, "## What this turn is for\n\n%s\n", firstNonEmpty(turn.Note, "Build the unit."))
	done := turns.Tool{
		Name:        "done",
		Description: "End your work on the unit. summary says what you changed and how you checked each acceptance item. The service then records your changes, has the project's checks run on them and gives them to a reviewer.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string"}},"required":["summary"]}`),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct{ Summary string }
			if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Summary) == "" {
				return "", &core.Refused{Reason: "done needs a summary of what you changed and how you checked it"}
			}
			if err := k.f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, turn.ID, "done", in.Summary) }); err != nil {
				return "", err
			}
			return "Recorded. End your turn now.", nil
		},
	}
	return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{done, k.f.AskTool(turn)}, Capture: func(ctx context.Context) error {
		if err := capture(); err != nil {
			return err
		}
		if len(conflicts) != 0 {
			_, left, err := c.git.ContinueReplay(ctx, w, k.f.Now())
			if err != nil {
				return fmt.Errorf("the conflicts are not resolved: %w", err)
			}
			if len(left) != 0 {
				return fmt.Errorf("these files still conflict with the feature branch: %s", strings.Join(left, ", "))
			}
		}
		candidate, err := c.git.Snapshot(ctx, w, base)
		if err != nil {
			return fmt.Errorf("record the unit's changes: %w", err)
		}
		return k.f.Store.Update(ctx, func(tx *store.Tx) error {
			current, err := tx.Reader().Subject(c.unit.ID)
			if err != nil {
				return err
			}
			data, err := unit(current)
			if err != nil {
				return err
			}
			data.Base, data.Candidate = base, candidate
			_, err = tx.SetData(current, data)
			return err
		})
	}}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (k *Kind) implemented(tx *store.Tx, turn store.Turn) error {
	if asked, err := k.f.Asked(tx, turn); asked || err != nil {
		return err
	}
	s, err := tx.Reader().Subject(turn.Subject)
	if err != nil {
		return err
	}
	data, err := unit(s)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(turn.Report, &data.Report); err != nil {
		return err
	}
	if _, err := tx.SetData(s, data); err != nil {
		return err
	}
	_, err = k.f.Core.Transition(tx, s.ID, Checking, core.ServiceActor("feature"), "")
	return err
}

func (k *Kind) sendBack(tx *store.Tx, s store.Subject, data UnitData, why, note string) error {
	data.SendBacks++
	stuck := data.SendBacks > k.f.Config.Budget.SendBacks
	if stuck {
		data.Stuck++
	}
	if _, err := tx.SetData(s, data); err != nil {
		return err
	}
	if stuck {
		question := fmt.Sprintf("Unit %s was sent back %d times, most recently because %s. What should happen to it?", s.Name, data.SendBacks, why)
		if data.Stuck > 1 {
			question = fmt.Sprintf("Unit %s is stuck again after %d send-backs, most recently because %s. It is the owner's to say whether it lands as it is, is built again or changes.", s.Name, data.SendBacks, why)
		}
		_, err := k.f.Core.Open(tx, core.Ask{Kind: UnitStuck, Subject: s.ID, Question: question, Detail: note, Owner: data.Stuck > 1})
		return err
	}
	_, err := k.f.Core.Transition(tx, s.ID, Implementing, core.ServiceActor("feature"), note)
	return err
}

func (k *Kind) check(ctx context.Context, op store.Operation) (any, error) {
	c, err := k.context(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	if c.data.Candidate == "" {
		return nil, errors.New("the unit has no candidate to check")
	}
	runner, ok := k.f.ChecksOf(c.project)
	if !ok {
		return nil, fmt.Errorf("this service has no runner for the project's checks, %q; set the project's checks and move the unit to checking again", c.project.Checks)
	}
	dir, err := os.MkdirTemp("", "osmia-checks-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := c.git.Export(ctx, c.data.Candidate, dir); err != nil {
		return nil, err
	}
	diff, err := c.git.Diff(ctx, c.data.Base, c.data.Candidate)
	if err != nil {
		return nil, err
	}
	started := k.f.Now()
	result, output, err := runner.Run(ctx, c.project, dir, diff)
	if err != nil {
		return nil, err
	}
	if output != "" {
		if result.Output, err = k.f.Store.PutBlob(c.ws.ID, []byte(output)); err != nil {
			return nil, err
		}
	}
	return checkRun{Candidate: c.data.Candidate, Started: started, Result: result}, nil
}

type checkRun struct {
	Candidate string           `json:"candidate"`
	Started   time.Time        `json:"started,omitzero"`
	Result    flow.CheckResult `json:"result"`
}

func (k *Kind) checked(tx *store.Tx, op store.Operation) error {
	var run checkRun
	if err := json.Unmarshal(op.Result, &run); err != nil {
		return err
	}
	return k.recordChecks(tx, op.Subject, run, op.Attempts, op.Started)
}

func (k *Kind) recordChecks(tx *store.Tx, id string, run checkRun, attempt int, started time.Time) error {
	s, err := tx.Reader().Subject(id)
	if err != nil {
		return err
	}
	if s.State != string(Checking) {
		return nil
	}
	data, err := unit(s)
	if err != nil {
		return err
	}
	data.Checks, data.CheckedCandidate = &run.Result, run.Candidate
	body, _ := json.Marshal(map[string]any{"unit": s.Name, "state": run.Result.State, "selected": run.Result.Selection != "", "selection": run.Result.Selection,
		"failed": len(run.Result.Failed), "flaky": len(run.Result.Flaky), "reported": run.Result.Reported, "attempt": attempt, "started": started})
	if err := tx.Append(store.Event{Project: s.Project, Workgroup: s.Workgroup, Workstream: s.Workstream, Subject: s.ID, Kind: "check", Actor: "service",
		Summary: fmt.Sprintf("checks %s for unit %s", run.Result.State, s.Name), Body: body}); err != nil {
		return err
	}
	if run.Result.State == "passed" {
		if _, err := tx.SetData(s, data); err != nil {
			return err
		}
		if len(run.Result.Flaky) != 0 {
			ws, err := tx.Reader().Subject(s.Workstream)
			if err != nil {
				return err
			}
			if err := tx.RecordFlake(ws, s.Name, run.Result.Selection, run.Result.Output, run.Started); err != nil {
				return err
			}
		}
		_, err = k.f.Core.Transition(tx, s.ID, Reviewing, core.ServiceActor("feature"), "")
		return err
	}
	note := fmt.Sprintf("The project's checks failed on your candidate: %s. Their output is given with your task.", strings.Join(run.Result.Failed, ", "))
	return k.sendBack(tx, s, data, "its checks failed", note)
}

type command struct {
	Command  string `json:"command"`
	ExitCode int    `json:"exit_code"`
}

type checkReport struct {
	State    string    `json:"state"`
	Commands []command `json:"commands"`
	Output   string    `json:"output,omitempty"`
}

func (k *Kind) prepareCheck(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
	c, err := k.context(ctx, turn.Subject)
	if err != nil {
		return turns.Prepared{}, err
	}
	if c.data.Candidate == "" {
		return turns.Prepared{}, errors.New("the unit has no candidate to check")
	}
	diff, err := c.git.Diff(ctx, c.data.Base, c.data.Candidate)
	if err != nil {
		return turns.Prepared{}, err
	}
	view, release, err := k.f.ExportView(ctx, c.git, turn, c.data.Candidate, map[string]string{"diff.patch": diff})
	if err != nil {
		return turns.Prepared{}, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## The unit: %s\n\n%s\n\n## The builder's summary\n\n%s\n\n", c.data.Title, c.data.Task, c.data.Report)
	fmt.Fprintf(&b, "## What this turn is for\n\n%s\n", firstNonEmpty(turn.Note, "Run the project's tests on this candidate and report the result."))
	candidate := c.data.Candidate
	report := turns.Tool{
		Name:        "check_result",
		Description: "Report the check run on the exact candidate of this turn. commands lists every command you ran to check the candidate, each with the exit code you read. state is passed when every one exited 0 and failed otherwise. output holds what the failing commands printed, which the builder is given; leave it out when the checks passed.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"state":{"type":"string","enum":["passed","failed"]},"commands":{"type":"array","items":{"type":"object","properties":{"command":{"type":"string"},"exit_code":{"type":"integer"}},"required":["command","exit_code"]}},"output":{"type":"string"}},"required":["state","commands"]}`),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in checkReport
			if err := json.Unmarshal(input, &in); err != nil {
				return "", &core.Refused{Reason: "check_result needs state and commands"}
			}
			failing := slices.ContainsFunc(in.Commands, func(ran command) bool { return ran.ExitCode != 0 })
			switch {
			case in.State != "passed" && in.State != "failed":
				return "", &core.Refused{Reason: "state is passed or failed"}
			case len(in.Commands) == 0 || slices.ContainsFunc(in.Commands, func(ran command) bool { return strings.TrimSpace(ran.Command) == "" }):
				return "", &core.Refused{Reason: "commands lists every command you ran, each with its exit code; when the project has nothing you can run, call ask"}
			case in.State == "passed" && failing:
				return "", &core.Refused{Reason: "a command you list exited with a code other than 0, so the state is failed"}
			case in.State == "failed" && !failing:
				return "", &core.Refused{Reason: "every command you list exited 0; list the command that failed with its exit code, or report passed"}
			case in.State == "failed" && strings.TrimSpace(in.Output) == "":
				return "", &core.Refused{Reason: "output holds what the failing commands printed; the builder fixes the failure from it"}
			}
			result := flow.CheckResult{State: in.State, Reported: true}
			var listing strings.Builder
			for _, ran := range in.Commands {
				fmt.Fprintf(&listing, "$ %s\nexit status %d\n", ran.Command, ran.ExitCode)
				if ran.ExitCode != 0 {
					result.Failed = append(result.Failed, ran.Command)
				}
			}
			if result.Output, err = k.f.Store.PutBlob(turn.Workstream, []byte(listing.String()+"\n"+in.Output)); err != nil {
				return "", err
			}
			if err := k.f.Store.Update(ctx, func(tx *store.Tx) error {
				return turns.Record(tx, turn.ID, "checked", checkRun{Candidate: candidate, Result: result})
			}); err != nil {
				return "", err
			}
			return "Recorded. End your turn now.", nil
		},
	}
	return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{report, k.f.AskTool(turn)}}, nil
}

func (k *Kind) reported(tx *store.Tx, turn store.Turn) error {
	if asked, err := k.f.Asked(tx, turn); asked || err != nil {
		return err
	}
	var run checkRun
	if err := json.Unmarshal(turn.Report, &run); err != nil {
		return err
	}
	return k.recordChecks(tx, turn.Subject, run, turn.Attempt, turn.Started)
}

func (k *Kind) prepareReview(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
	c, err := k.context(ctx, turn.Subject)
	if err != nil {
		return turns.Prepared{}, err
	}
	if c.data.Candidate == "" {
		return turns.Prepared{}, errors.New("the unit has no candidate to review")
	}
	diff, err := c.git.Diff(ctx, c.data.Base, c.data.Candidate)
	if err != nil {
		return turns.Prepared{}, err
	}
	files := map[string]string{"diff.patch": diff}
	var earlier []flow.Finding
	var changed []string
	if last := c.data.Verdict; last != nil && len(last.Findings) != 0 && last.Candidate != c.data.Candidate {
		earlier = last.Findings
		from := c.data.Base
		if last.Base == c.data.Base {
			from = last.Candidate
			if files[sinceLastReview], err = c.git.Diff(ctx, from, c.data.Candidate); err != nil {
				return turns.Prepared{}, err
			}
		}
		if changed, err = c.git.ChangedPaths(ctx, from, c.data.Candidate); err != nil {
			return turns.Prepared{}, err
		}
	}
	view, release, err := k.f.ExportView(ctx, c.git, turn, c.data.Candidate, files)
	if err != nil {
		return turns.Prepared{}, err
	}
	var b strings.Builder
	if err := k.task(ctx, c, &b); err != nil {
		release()
		return turns.Prepared{}, err
	}
	fmt.Fprintf(&b, "## The builder's summary\n\n%s\n\n", c.data.Report)
	if c.data.Checks != nil {
		ran := "The service ran the project's checks on this exact candidate"
		if c.data.Checks.Reported {
			ran = "An agent session ran the project's tests on this exact candidate and reported the result; the service ran nothing itself"
		}
		fmt.Fprintf(&b, "## Check result\n\n%s: %s.", ran, c.data.Checks.State)
		if c.data.Checks.Selection != "" {
			fmt.Fprintf(&b, " %s A selection is not a finding.", c.data.Checks.Selection)
		}
		if len(c.data.Checks.Flaky) != 0 {
			fmt.Fprintf(&b, " These failed once and passed their rerun: %s.", strings.Join(c.data.Checks.Flaky, ", "))
		}
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Unit review %d.\n\n", c.data.Reviewed+1)
	purpose := "This is the first review of the unit, and its only full one. Review the candidate."
	if len(earlier) != 0 {
		b.WriteString("## Your earlier findings\n\n")
		for i, finding := range earlier {
			fmt.Fprintf(&b, "%d. %s Asked: %s\n", i+1, finding.What, finding.Action)
		}
		b.WriteString("\n")
		purpose = "This is a follow-up review. Judge whether each earlier finding is resolved, and whether what the builder changed since broke anything."
		if _, ok := files[sinceLastReview]; ok {
			purpose += " `" + sinceLastReview + "` in your view holds what changed since your last review."
		} else {
			purpose += " The feature branch moved under the unit since your last review, so no separate diff of the builder's changes exists; judge from `diff.patch`."
		}
	}
	left := max(k.f.Config.Budget.Reviews, 1) - c.data.Reviewed
	if left <= 1 {
		purpose += " This is the unit's last review: it lands after it whatever you decide, and findings you raise are recorded as open for the owner, not sent to the builder. Raise only what the owner should weigh before delivering."
	} else {
		purpose += fmt.Sprintf(" The unit has %d reviews left, this one included.", left)
	}
	direct := c.wsData.Direct
	if direct {
		purpose += " This workstream is built straight from the owner's brief, so yours is the only review the whole change gets, and you write the pull request's title and description in `title` and `body`."
	}
	fmt.Fprintf(&b, "## What this turn is for\n\n%s\n", strings.TrimSpace(purpose+"\n\n"+turn.Note))
	candidate, base := c.data.Candidate, c.data.Base
	verdict := turns.Tool{
		Name:        "verdict",
		Description: "Record your decision on the exact candidate of this turn. decision is satisfactory when the unit can land, findings otherwise. summary says how you verified each acceptance item. Each finding says what is wrong, where, and what must be true once it is fixed; on a follow-up it gives the number of the earlier finding it continues, or concerns a file changed since your last review. notes holds what is worth recording and does not send the unit back.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["satisfactory","findings"]},"summary":{"type":"string"},"findings":{"type":"array","items":{"type":"object","properties":{"what":{"type":"string"},"where":{"type":"string"},"action":{"type":"string"},"earlier":{"type":"integer"}},"required":["what","action"]}},"notes":{"type":"array","items":{"type":"string"}},"title":{"type":"string","description":"The pull request's title, on a workstream built straight from its brief."},"body":{"type":"string","description":"The pull request's description, on a workstream built straight from its brief."}},"required":["decision","summary"]}`),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in Verdict
			if err := json.Unmarshal(input, &in); err != nil {
				return "", &core.Refused{Reason: "verdict needs decision, summary and findings"}
			}
			switch {
			case in.Decision != "satisfactory" && in.Decision != "findings":
				return "", &core.Refused{Reason: "decision is satisfactory or findings"}
			case strings.TrimSpace(in.Summary) == "":
				return "", &core.Refused{Reason: "summary says how you verified each acceptance item"}
			case in.Decision == "satisfactory" && len(in.Findings) != 0:
				return "", &core.Refused{Reason: "a satisfactory verdict has no findings; put a remark that blocks nothing in notes"}
			case in.Decision == "findings" && len(in.Findings) == 0:
				return "", &core.Refused{Reason: "a findings verdict lists at least one finding"}
			case direct && (strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Body) == ""):
				return "", &core.Refused{Reason: "this workstream is built straight from its brief, so the verdict carries the pull request's title and body"}
			}
			for _, finding := range in.Findings {
				if strings.TrimSpace(finding.What) == "" || strings.TrimSpace(finding.Action) == "" {
					return "", &core.Refused{Reason: "each finding says what is wrong and what must be true once it is fixed"}
				}
				if len(earlier) == 0 || finding.Earlier >= 1 && finding.Earlier <= len(earlier) {
					continue
				}
				if finding.Earlier != 0 {
					return "", &core.Refused{Reason: fmt.Sprintf("there is no earlier finding %d; they are numbered 1 to %d", finding.Earlier, len(earlier))}
				}
				if !slices.ContainsFunc(changed, func(path string) bool { return strings.Contains(finding.Where, path) }) {
					return "", &core.Refused{Reason: fmt.Sprintf("this is a follow-up review, and the finding %q is new and names no file changed since your last review (%s). Give the number of the earlier finding it continues in earlier, put it in notes, or call ask when it cannot wait", clip(finding.What, 80), strings.Join(changed, ", "))}
				}
			}
			in.Candidate, in.Base = candidate, base
			if err := k.f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, turn.ID, "verdict", in) }); err != nil {
				return "", err
			}
			return "Recorded. End your turn now.", nil
		},
	}
	return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{verdict, k.f.AskTool(turn)}}, nil
}

func (k *Kind) reviewed(tx *store.Tx, turn store.Turn) error {
	if asked, err := k.f.Asked(tx, turn); asked || err != nil {
		return err
	}
	var verdict Verdict
	if err := json.Unmarshal(turn.Report, &verdict); err != nil {
		return err
	}
	s, err := tx.Reader().Subject(turn.Subject)
	if err != nil {
		return err
	}
	if s.State != string(Reviewing) {
		return nil
	}
	data, err := unit(s)
	if err != nil {
		return err
	}
	service := core.ServiceActor("feature")
	if verdict.Candidate != data.Candidate {
		_, err := k.f.Core.Transition(tx, s.ID, Reviewing, service, "The candidate changed while it was reviewed. Review the candidate in your view.")
		return err
	}
	data.Verdict = &verdict
	for _, note := range verdict.Notes {
		if note = strings.TrimSpace(note); note != "" && !slices.Contains(data.Notes, note) {
			data.Notes = append(data.Notes, note)
		}
	}
	if verdict.Decision == "satisfactory" {
		if _, err := tx.SetData(s, data); err != nil {
			return err
		}
		_, err = k.f.Core.Transition(tx, s.ID, Approved, service, "")
		return err
	}
	data.Reviewed++
	if data.Reviewed >= max(k.f.Config.Budget.Reviews, 1) {
		data.Open, data.Approval = verdict.Findings, "review cap"
		if _, err := tx.SetData(s, data); err != nil {
			return err
		}
		_, err = k.f.Core.Transition(tx, s.ID, Approved, service, fmt.Sprintf("The unit has had its %d reviews. It lands with the %d findings of the last one recorded as open.", data.Reviewed, len(verdict.Findings)))
		return err
	}
	var note strings.Builder
	note.WriteString("The reviewer found:\n")
	for _, finding := range verdict.Findings {
		fmt.Fprintf(&note, "- %s", finding.What)
		if finding.Where != "" {
			fmt.Fprintf(&note, " In %s.", finding.Where)
		}
		fmt.Fprintf(&note, " Asked: %s\n", finding.Action)
	}
	return k.sendBack(tx, s, data, "its reviewer had findings", note.String())
}

type landResult struct {
	Commit    string   `json:"commit,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
}

func (k *Kind) land(ctx context.Context, op store.Operation) (any, error) {
	c, err := k.context(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	head, err := c.featureHead(ctx)
	if err != nil {
		return nil, err
	}
	if c.data.Candidate == "" {
		return nil, errors.New("the unit has no candidate to land")
	}
	if c.data.Candidate != c.data.Base {
		if landed, err := c.git.Integrated(ctx, c.data.Candidate, head); err != nil {
			return nil, err
		} else if landed && head != c.data.Base {
			return landResult{Commit: head}, nil
		}
	}
	candidate := c.data.Candidate
	if c.data.Base != head {
		replayed, conflicts, err := c.git.Replay(ctx, candidate, head, k.f.Now())
		if err != nil {
			return nil, err
		}
		if len(conflicts) != 0 {
			return landResult{Conflicts: conflicts}, nil
		}
		candidate = replayed
	}
	var criteria []string
	for _, n := range c.data.Criteria {
		criteria = append(criteria, fmt.Sprint(n))
	}
	message := fmt.Sprintf("%s\n\nServes criteria %s of the spec.\n", c.data.Title, strings.Join(criteria, ", "))
	commit, err := c.git.Squash(ctx, head, candidate, message, k.f.Now())
	if err != nil {
		return nil, err
	}
	feature, found, err := c.git.Workspace(ctx, c.ws.ID)
	if err != nil || !found {
		return nil, fmt.Errorf("find the feature workspace: %w", err)
	}
	if err := c.git.Advance(ctx, feature, head, commit); err != nil {
		return nil, err
	}
	return landResult{Commit: commit}, nil
}

func (k *Kind) landed(tx *store.Tx, op store.Operation) error {
	var result landResult
	if err := json.Unmarshal(op.Result, &result); err != nil {
		return err
	}
	s, err := tx.Reader().Subject(op.Subject)
	if err != nil {
		return err
	}
	if s.State != string(Approved) {
		return nil
	}
	service := core.ServiceActor("feature")
	if len(result.Conflicts) != 0 {
		_, err := k.f.Core.Transition(tx, s.ID, Implementing, service, "Your approved work conflicts with work that landed on the feature branch since, in "+strings.Join(result.Conflicts, ", ")+".")
		return err
	}
	data, err := unit(s)
	if err != nil {
		return err
	}
	data.Merged = result.Commit
	if _, err := tx.SetData(s, data); err != nil {
		return err
	}
	ws, err := tx.Reader().Subject(s.Workstream)
	if err != nil {
		return err
	}
	wsData, err := flow.Workstream(ws)
	if err != nil {
		return err
	}
	wsData.Head = result.Commit
	if _, err := tx.SetData(ws, wsData); err != nil {
		return err
	}
	_, err = k.f.Core.Transition(tx, s.ID, Merged, service, "")
	return err
}

// GitState lists the workspaces and commits of the workstream's units.
func (k *Kind) GitState(r *store.Reader, workstream, branch string) (flow.GitState, error) {
	units, err := k.units(r, workstream)
	if err != nil {
		return flow.GitState{}, err
	}
	var state flow.GitState
	for _, s := range units {
		data, err := unit(s)
		if err != nil {
			return state, err
		}
		w := flow.GitWorkspace{
			Name: s.ID, Branch: branch + "--" + s.Name, Required: data.Candidate != "" || data.Merged != "",
			Commits: []string{data.Base, data.Candidate, data.CheckedCandidate, data.Merged},
		}
		if v := data.Verdict; v != nil {
			w.Commits = append(w.Commits, v.Candidate, v.Base)
		}
		if !w.Required {
			turns, err := r.TurnsOn(s.ID)
			if err != nil {
				return state, err
			}
			w.Started = slices.ContainsFunc(turns, func(turn store.Turn) bool {
				return turn.Type == "implement" && (turn.Attempt > 0 || !turn.Started.IsZero() || !turn.NotBefore.IsZero())
			})
		}
		state.Workspaces = append(state.Workspaces, w)
	}
	return state, nil
}
