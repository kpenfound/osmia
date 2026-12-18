package feature

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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
	// DirectUnit holds when the unit supplies the workstream's final review.
	DirectUnit machine.Requirement = "unit-direct"
	// NotLanding holds while the unit's landing is not running.
	NotLanding machine.Requirement = "unit-not-landing"
)

const (
	enterImplement machine.Entry = "unit-implement"
	enterReview    machine.Entry = "unit-review"
	enterApprove   machine.Entry = "unit-land"
	enterMerged    machine.Entry = "unit-landed"
)

// UnitStuck is the decision of a unit whose send-back budget is spent.
const UnitStuck machine.DecisionKind = "unit-stuck"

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
	Base      string `json:"base,omitempty"`
	Candidate string `json:"candidate,omitempty"`
	Report    string `json:"report,omitempty"`
	// ReportCandidate identifies the candidate covered by builder verification.
	ReportCandidate string            `json:"report_candidate,omitempty"`
	Checks          *flow.CheckResult `json:"checks,omitempty"`
	// CheckedCandidate is the candidate Checks is about.
	CheckedCandidate string   `json:"checked_candidate,omitempty"`
	Verdict          *Verdict `json:"verdict,omitempty"`
	SendBacks        int      `json:"send_backs,omitempty"`
	// Stuck counts the times the unit ran out of send-backs.
	Stuck int `json:"stuck,omitempty"`
	// Reviewed counts the reviews of the unit that had findings.
	Reviewed int `json:"reviewed,omitempty"`
	// Open holds findings left open on ApprovalCandidate.
	Open []flow.Finding `json:"open,omitempty"`
	// Notes are the remarks of every review of the unit that did not send
	// it back.
	Notes []string `json:"notes,omitempty"`
	// Approval records an owner decision or review limit for ApprovalCandidate.
	Approval          string `json:"approval,omitempty"`
	ApprovalCandidate string `json:"approval_candidate,omitempty"`
	Merged            string `json:"merged,omitempty"`
}

func (data UnitData) hasBuilderReport() bool {
	return data.ReportCandidate != "" && data.ReportCandidate == data.Candidate && data.Report != ""
}

func (data UnitData) candidateVerdict() *Verdict {
	if data.Candidate == "" || data.Verdict == nil || data.Verdict.Candidate != data.Candidate {
		return nil
	}
	return data.Verdict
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
		machine.Row{From: []machine.State{Implementing, Checking, Reviewing}, To: Approved, Who: machine.Service, Entry: enterApprove},
		machine.Row{From: []machine.State{Implementing, Checking, Reviewing}, To: Reviewing, Who: machine.Service, Requires: []machine.Requirement{DirectUnit}, Entry: enterReview},
		machine.Row{From: []machine.State{Reviewing, Approved}, To: Implementing, Who: machine.Service, Entry: enterImplement},
		machine.Row{From: []machine.State{Approved}, To: Merged, Who: machine.Service, Entry: enterMerged},
		machine.Row{From: started, To: Implementing, Who: machine.Manager, Requires: []machine.Requirement{NotLanding}, Entry: enterImplement},
		machine.Row{From: started, To: Reviewing, Who: machine.Manager, Requires: []machine.Requirement{NotLanding, Candidate, DirectUnit}, Entry: enterReview},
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
	for _, kind := range []machine.DecisionKind{UnitStuck, machine.WorkStuck, machine.Stalled} {
		c.Shaping(kind, shapeUnitMoves)
	}
	c.Require(DependenciesMerged, k.dependenciesMerged)
	c.Require(Candidate, func(_ *store.Reader, s store.Subject) (bool, string, error) {
		data, err := unit(s)
		return data.Candidate != "", "it has no candidate yet: its builder has not finished a turn", err
	})
	c.Require(DirectUnit, func(r *store.Reader, s store.Subject) (bool, string, error) {
		direct, err := isDirect(r, s)
		return direct, "only a unit built straight from the brief has its own review", err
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
	c.On(enterReview, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "review-unit", "reviewer", in.Subject.Workstream+"/reviewer/"+in.Subject.Name, in.Note, "")
		return err
	})
	c.On(enterApprove, func(tx *store.Tx, in core.Entered) error {
		if in.Actor.Authority == machine.Owner && in.From != Approved {
			data, err := unit(in.Subject)
			if err != nil {
				return err
			}
			direct, err := isDirect(tx.Reader(), in.Subject)
			if err != nil {
				return err
			}
			data.Approval = "owner"
			if direct {
				data.ApprovalCandidate, data.Open = data.Candidate, nil
				if v := data.candidateVerdict(); v != nil {
					data.Open = v.Findings
				}
			}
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
		turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true, Git: true, Outcome: true, Recap: recapImplementation, Prepare: k.prepareImplement},
		turns.Type{Name: "review-unit", Role: "reviewer", Commands: true, Outcome: true, Recap: recapVerdict, Prepare: k.prepareReview},
	)
	f.WhenTurnEnds("implement", k.implemented)
	f.WhenTurnEnds("review-unit", k.reviewed)
	f.Act("land", k.land, k.landed)
	f.AddKind(k)
	return k
}

func isDirect(r *store.Reader, s store.Subject) (bool, error) {
	ws, err := r.Subject(s.Workstream)
	if err != nil {
		return false, err
	}
	data, err := flow.Workstream(ws)
	return data.Direct, err
}

func shapeUnitMoves(r *store.Reader, s store.Subject, ask *core.Ask) error {
	if s.Kind != string(Unit) {
		return nil
	}
	data, err := unit(s)
	if err != nil {
		return err
	}
	if data.Candidate == "" {
		ask.Omit = append(ask.Omit, "move:reviewing", "move:approved")
		return nil
	}
	direct, err := isDirect(r, s)
	if err != nil {
		return err
	}
	if !direct {
		ask.Omit = append(ask.Omit, "move:reviewing")
	}
	return nil
}

func refreshUnitMoves(tx *store.Tx, u store.Subject) error {
	open, err := tx.Reader().OpenDecisionsOn(u.ID)
	if err != nil || len(open) == 0 {
		return err
	}
	ask := core.Ask{Omit: []string{"move:checking"}}
	if err := shapeUnitMoves(tx.Reader(), u, &ask); err != nil {
		return err
	}
	for _, d := range open {
		before := len(d.Options)
		d.Options = slices.DeleteFunc(d.Options, func(o store.Option) bool { return slices.Contains(ask.Omit, o.Name) })
		if len(d.Options) == before {
			continue
		}
		if slices.Contains(ask.Omit, d.Recommended) {
			d.Recommended, d.Recommendation, d.RecommendationBy = "", "", ""
		}
		if err := tx.SaveDecision(d); err != nil {
			return err
		}
	}
	return nil
}

// Resume routes pending candidates and updates open unit decisions before
// the scheduler recovers interrupted work.
func (k *Kind) Resume(tx *store.Tx) error {
	units, err := tx.Reader().ByKind(string(Unit))
	if err != nil {
		return err
	}
	for _, u := range units {
		if err := k.resumeUnit(tx, u); err != nil {
			return err
		}
	}
	return nil
}

func (k *Kind) resumeUnit(tx *store.Tx, u store.Subject) error {
	if !inFlight(u.State) {
		return nil
	}
	if u.State == string(Checking) || u.State == string(Reviewing) {
		if err := k.advanceCandidate(tx, u); err != nil {
			return err
		}
	}
	return refreshUnitMoves(tx, u)
}

func (k *Kind) advanceCandidate(tx *store.Tx, u store.Subject) error {
	direct, err := isDirect(tx.Reader(), u)
	if err != nil {
		return err
	}
	next := Approved
	if direct {
		next = Reviewing
	}
	if u.State == string(next) {
		return nil
	}
	_, err = k.f.Core.Transition(tx, u.ID, next, core.ServiceActor("feature"), "")
	return err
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
		} else if err := k.resumeUnit(tx, u); err != nil {
			return err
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

// Summary maps merged units to criteria internally and identifies the source of verification.
func (k *Kind) Summary(r *store.Reader, ws store.Subject) (flow.BuildSummary, error) {
	units, err := k.units(r, ws.ID)
	if err != nil {
		return flow.BuildSummary{}, err
	}
	var b strings.Builder
	var summary flow.BuildSummary
	var builders, agents, service bool
	for _, u := range units {
		if u.State != string(Merged) {
			continue
		}
		data, err := unit(u)
		if err != nil {
			return flow.BuildSummary{}, err
		}
		var criteria []string
		for _, n := range data.Criteria {
			criteria = append(criteria, fmt.Sprint(n))
		}
		fmt.Fprintf(&b, "- %s (criteria %s)\n", data.Title, strings.Join(criteria, ", "))
		builders = builders || data.hasBuilderReport()
		if data.Checks == nil || data.CheckedCandidate != data.Candidate {
			continue
		}
		if data.Checks.Reported {
			agents = true
		} else {
			service = true
		}
	}
	var notices []string
	if builders && service {
		notices = append(notices, "Builders reported their own verification. The service ran no new checks on those units.")
	} else if builders {
		notices = append(notices, "Builders reported their own verification. The service ran no checks on those units.")
	}
	if agents {
		notices = append(notices, "An agent reported separate test results for earlier work.")
	}
	if service {
		notices = append(notices, "The service ran checks on earlier work.")
	}
	summary.Notice = strings.Join(notices, " ")
	if summary.Notice != "" {
		b.WriteString("\n" + summary.Notice + "\n")
	}
	summary.Internal = b.String()
	return summary, nil
}

const directUnitID = "work"

// Direct returns the spec and plan of a workstream built straight from its
// brief: the brief as the spec, and one unit that does what it asks.
func (k *Kind) Direct(title, brief string) map[string]string {
	spec := "# " + strings.TrimSpace(title) + "\n\n" + strings.TrimSpace(brief) + "\n"
	if len(Criteria(spec)) == 0 {
		spec += "\n## Acceptance\n\n1. The finished work does what this brief asks.\n"
	}
	plan, err := json.MarshalIndent(Plan{Units: []PlanUnit{{
		ID:         directUnitID,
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

// Reviewed returns the direct unit's evidence even after a revision adds units.
func (k *Kind) Reviewed(r *store.Reader, ws store.Subject) (flow.DirectReview, error) {
	stream, err := flow.Workstream(ws)
	if err != nil {
		return flow.DirectReview{}, err
	}
	units, err := k.units(r, ws.ID)
	if err != nil {
		return flow.DirectReview{}, err
	}
	for _, u := range units {
		if u.State == string(Merged) && (stream.Direct || u.Name == directUnitID) {
			data, err := unit(u)
			if err != nil {
				return flow.DirectReview{}, err
			}
			return data.directReview(), nil
		}
	}
	return flow.DirectReview{FinalReview: flow.FinalReview{Approval: flow.ApprovalUnspecified}}, nil
}

func (data UnitData) directReview() flow.DirectReview {
	var out flow.DirectReview
	out.Candidate, out.Approval = data.Candidate, flow.ApprovalUnspecified
	var approval string
	if data.Candidate != "" && data.ApprovalCandidate == data.Candidate {
		approval = data.Approval
	}
	v := data.candidateVerdict()
	if v == nil {
		if approval == "owner" {
			out.Approval = flow.OwnerWithoutReview
		}
		return out
	}
	out.Number = 1
	out.Summary, out.Findings = strings.TrimSpace(v.Summary), v.Findings
	out.Title, out.Body = v.Title, v.Body
	switch v.Decision {
	case "satisfactory":
		out.Approval = flow.Satisfactory
	case "findings":
		switch approval {
		case "owner":
			out.Approval = flow.OwnerOverFindings
		case "review cap":
			out.Approval = flow.ReviewLimit
		default:
			out.Approval = flow.FindingsRecorded
		}
	}
	return out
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
func (k *Kind) Notes(r *store.Reader, ws store.Subject) (string, string, error) {
	units, err := k.units(r, ws.ID)
	if err != nil {
		return "", "", err
	}
	var b strings.Builder
	for _, u := range units {
		data, err := unit(u)
		if err != nil {
			return "", "", err
		}
		if u.State != string(Merged) {
			continue
		}
		for _, note := range data.Notes {
			fmt.Fprintf(&b, "- %s: %s\n", data.Title, note)
		}
		for _, finding := range data.Open {
			fmt.Fprintf(&b, "- %s: left open on %s: %s Asked: %s\n", data.Title, cmp.Or(data.ApprovalCandidate, "an unspecified candidate"), finding.What, finding.Action)
		}
	}
	return "Notes from the unit reviews", b.String(), nil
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
	view, capture, release, err := k.f.WritableGitView(ctx, c.git, turn, w, base)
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
	if checks := c.data.Checks; checks != nil && c.data.CheckedCandidate == c.data.Candidate && checks.State == "failed" && checks.Output != "" {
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
	fmt.Fprintf(&b, "## What this turn is for\n\n%s\n", cmp.Or(turn.Note, "Build the unit."))
	fmt.Fprintf(&b, "\nThe replay base in your working tree is %s (%s). ", workspace.ViewBase, base)
	if c.wsData.Direct {
		b.WriteString("This unit is the whole brief. Its reviewer gives the final review before landing.\n")
	} else {
		b.WriteString("The service lands your candidate directly. A reviewer reads the assembled branch against the spec.\n")
	}
	done := turns.Tool{
		Name:        "done",
		Description: "End the turn with a summary of changes and verification for each acceptance item. Include the targeted checks you chose, results, gaps and why any check failed or could not run. You can finish with gaps or failures. To review your edits against the task and acceptance, use git diff osmia-base -- and git status for new files. Self-review is optional. Leave the files in place and committing, rebasing and delivery to the service.",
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
	data.ReportCandidate = data.Candidate
	if _, err := tx.SetData(s, data); err != nil {
		return err
	}
	return k.advanceCandidate(tx, s)
}

func (k *Kind) sendBack(tx *store.Tx, s store.Subject, data UnitData, note string) error {
	data.SendBacks++
	stuck := data.SendBacks > k.f.Config.Budget.SendBacks
	if stuck {
		data.Stuck++
	}
	if _, err := tx.SetData(s, data); err != nil {
		return err
	}
	if stuck {
		question := fmt.Sprintf("Unit %s was sent back %d times, most recently because its reviewer had findings. What should happen to it?", s.Name, data.SendBacks)
		if data.Stuck > 1 {
			question = fmt.Sprintf("Unit %s is stuck again after %d send-backs, most recently because its reviewer had findings. It is the owner's to say whether it lands as it is, is built again or changes.", s.Name, data.SendBacks)
		}
		_, err := k.f.Core.Open(tx, core.Ask{Kind: UnitStuck, Subject: s.ID, Question: question, Detail: note, Owner: data.Stuck > 1})
		return err
	}
	_, err := k.f.Core.Transition(tx, s.ID, Implementing, core.ServiceActor("feature"), note)
	return err
}

func (k *Kind) prepareReview(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
	c, err := k.context(ctx, turn.Subject)
	if err != nil {
		return turns.Prepared{}, err
	}
	if c.data.Candidate == "" {
		return turns.Prepared{}, errors.New("the unit has no candidate to review")
	}
	var previous string
	var earlier []flow.Finding
	var changed []string
	if last := c.data.Verdict; last != nil && len(last.Findings) != 0 && last.Candidate != c.data.Candidate {
		earlier = last.Findings
		from := c.data.Base
		if last.Base == c.data.Base {
			from = last.Candidate
			previous = last.Candidate
		}
		if changed, err = c.git.ChangedPaths(ctx, from, c.data.Candidate); err != nil {
			return turns.Prepared{}, err
		}
	}
	view, release, err := k.f.ReviewGitView(ctx, c.git, turn, c.data.Base, c.data.Candidate, previous)
	if err != nil {
		return turns.Prepared{}, err
	}
	var b strings.Builder
	if err := k.task(ctx, c, &b); err != nil {
		release()
		return turns.Prepared{}, err
	}
	b.WriteString("## Builder verification for this candidate\n\n")
	if c.data.hasBuilderReport() {
		fmt.Fprintf(&b, "%s\n\n", c.data.Report)
	} else {
		b.WriteString("No builder verification report for this candidate. Earlier summaries do not establish what was checked on it.\n\n")
	}
	fmt.Fprintf(&b, "In the read-only repository compare the recorded base %s (%s) to the checked-out candidate %s (%s) with `git diff %s %s --`.\n\n", workspace.ViewBase, c.data.Base, workspace.ViewReviewed, c.data.Candidate, workspace.ViewBase, workspace.ViewReviewed)
	fmt.Fprintf(&b, "Unit review %d.\n\n", c.data.Reviewed+1)
	purpose := "This is the first review of the unit, and its only full one. Review the candidate."
	if len(earlier) != 0 {
		b.WriteString("## Your earlier findings\n\n")
		for i, finding := range earlier {
			fmt.Fprintf(&b, "%d. %s Asked: %s\n", i+1, finding.What, finding.Action)
		}
		b.WriteString("\n")
		purpose = "This is a follow-up review. Judge whether each earlier finding is resolved, and whether what the builder changed since broke anything."
		if previous != "" {
			purpose += fmt.Sprintf(" The previous candidate is %s (%s). Inspect the changes since then with `git diff %s %s --`.", workspace.ViewPrevious, previous, workspace.ViewPrevious, workspace.ViewReviewed)
		} else {
			purpose += " The base moved since the last review. Use the full base-to-candidate comparison above."
		}
	}
	left := max(k.f.Config.Budget.Reviews, 1) - c.data.Reviewed
	if left <= 1 {
		purpose += " This is the unit's last review. The unit lands after your verdict. Raise only findings the owner should weigh before delivery. Those findings stay open for the owner."
	} else {
		purpose += fmt.Sprintf(" The unit has %d reviews left, this one included.", left)
	}
	prepared := turns.Prepared{View: view, Release: release, SkillsFrom: "review-final"}
	purpose += " This workstream is built straight from the owner's brief, so yours is the only review the whole change gets. Write the pull request's title and description in title and body."
	fmt.Fprintf(&b, "## What this turn is for\n\n%s\n", strings.TrimSpace(purpose+"\n\n"+turn.Note))
	candidate, base := c.data.Candidate, c.data.Base
	verdict := turns.Tool{
		Name:        "verdict",
		Description: "Record your decision on the exact candidate of this turn. decision is satisfactory when the unit can land, findings otherwise. summary says how you verified each acceptance item. Each finding says what is wrong, where, and what must be true once it is fixed; on a follow-up it gives the number of the earlier finding it continues, or concerns a file changed since your last review. notes holds what is worth recording and does not send the unit back.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","enum":["satisfactory","findings"]},"summary":{"type":"string"},"findings":{"type":"array","items":{"type":"object","properties":{"what":{"type":"string"},"where":{"type":"string"},"action":{"type":"string"},"earlier":{"type":"integer"}},"required":["what","action"]}},"notes":{"type":"array","items":{"type":"string"}},"title":{"type":"string","description":"The pull request's title."},"body":{"type":"string","description":"The pull request's description."}},"required":["decision","summary","title","body"]}`),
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
			case strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Body) == "":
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
	prepared.Prompt = b.String()
	prepared.Tools = []turns.Tool{verdict, k.f.AskTool(turn)}
	return prepared, nil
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
	data.Approval, data.ApprovalCandidate, data.Open = "", "", nil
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
		data.Approval, data.ApprovalCandidate, data.Open = "review cap", data.Candidate, verdict.Findings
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
	return k.sendBack(tx, s, data, note.String())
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
	commit, err := c.git.Squash(ctx, head, candidate, c.data.Title, k.f.Now())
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
		_, err := k.f.Core.Transition(tx, s.ID, Implementing, service, "Your work conflicts with work that landed on the feature branch since, in "+strings.Join(result.Conflicts, ", ")+".")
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
