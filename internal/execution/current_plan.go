package execution

import (
	"log/slog"
	"slices"

	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

// PlanMembership says whether a unit is in its workstream's current plan.
type PlanMembership int

const (
	// PlanUnknown means the workstream has no current plan that was read. It
	// is never a reason to treat a unit as absent.
	PlanUnknown PlanMembership = iota
	// PlanPresent means the current plan was read and names the unit.
	PlanPresent
	// PlanAbsent means the current plan was read and does not name the unit.
	PlanAbsent
)

// CurrentPlan is the result of reading a workstream's current plan. The zero
// value is a plan that was not read.
type CurrentPlan struct {
	plan plan.Plan
	read bool
}

// Membership reports whether the plan names the unit.
func (p CurrentPlan) Membership(unit string) PlanMembership {
	switch {
	case !p.read:
		return PlanUnknown
	case slices.ContainsFunc(p.plan.Units, func(u plan.Unit) bool { return u.ID == unit }):
		return PlanPresent
	}
	return PlanAbsent
}

// ReadCurrentPlan returns the workstream's current plan: the sealed plan, or
// the evaluator plan of a Hill Climb workstream, with the recorded follow-up
// units. The plan of a workstream without a seal, and one returned with an
// error, is a plan that was not read.
func ReadCurrentPlan(repo *trace.Repository, stream config.WorkstreamID) (CurrentPlan, error) {
	latest, _, found, err := seal.Latest(repo, stream)
	if err != nil || !found {
		return CurrentPlan{}, err
	}
	var p plan.Plan
	if planned, err := repo.Planned(stream); err != nil {
		return CurrentPlan{}, err
	} else if planned {
		graph, err := sealedPlan(repo, stream, latest.Revision.Plan)
		if err != nil {
			return CurrentPlan{}, err
		}
		if p, err = plan.Parse([]byte(graph.Content)); err != nil {
			return CurrentPlan{}, err
		}
	} else if p, _, err = climb.SealedEvaluatorPlan(repo, stream, latest.Revision.Spec); err != nil {
		return CurrentPlan{}, err
	}
	added, err := followup.Read(repo, stream)
	if err != nil {
		return CurrentPlan{}, err
	}
	for _, u := range added {
		p.Units = append(p.Units, u.Unit)
	}
	return CurrentPlan{plan: p, read: true}, nil
}

// AbsentUnit is why a unit that the current plan does not name is refused.
func AbsentUnit(unit string) string {
	return "unit " + unit + " is no longer in the plan"
}

func (s *Controller) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log()
}
