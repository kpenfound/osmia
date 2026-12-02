package amendment

import (
	"reflect"
	"slices"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/trace"
)

// ReworkChanges names the criteria and assignment fields that require rework.
func ReworkChanges(criteria []string, before, after plan.Unit) []string {
	var changes []string
	if slices.ContainsFunc(append(slices.Clone(before.Criteria), after.Criteria...), func(c string) bool { return slices.Contains(criteria, c) }) {
		changes = append(changes, "criteria")
	}
	if before.Task != after.Task {
		changes = append(changes, "task")
	}
	for _, field := range []struct {
		name          string
		before, after []string
	}{
		{"acceptance", before.Acceptance, after.Acceptance},
		{"constraints", before.Constraints, after.Constraints},
		{"boundaries", before.Boundaries, after.Boundaries},
		{"dependencies", before.DependsOn, after.DependsOn},
	} {
		if !reflect.DeepEqual(field.before, field.after) {
			changes = append(changes, field.name)
		}
	}
	return changes
}

// UnitChanges reads the pinned plans to explain one application's rework.
func UnitChanges(r *trace.Repository, stream config.WorkstreamID, app Application, unit string) ([]string, error) {
	var units []plan.Unit
	for _, revision := range []int{app.From.Plan, app.To.Plan} {
		document, err := trace.Get[trace.Document](r, stream, plan.PlanDocument, revision)
		if err != nil {
			return nil, err
		}
		parsed, err := plan.Parse([]byte(document.Content))
		if err != nil {
			return nil, err
		}
		u, _ := parsed.Unit(unit)
		units = append(units, u)
	}
	return ReworkChanges(app.Criteria, units[0], units[1]), nil
}
