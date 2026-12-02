package amendment

import (
	"slices"
	"testing"

	"github.com/kpenfound/osmia/internal/plan"
)

func TestReworkChangesNamesAssignmentFields(t *testing.T) {
	before := plan.Unit{ID: "unit", Task: "original", Criteria: []string{"spec#1"}}
	for _, test := range []struct {
		name     string
		change   func(*plan.Unit)
		criteria []string
	}{
		{"criteria", func(*plan.Unit) {}, []string{"spec#1"}},
		{"task", func(u *plan.Unit) { u.Task = "changed" }, nil},
		{"acceptance", func(u *plan.Unit) { u.Acceptance = []string{"changed"} }, nil},
		{"constraints", func(u *plan.Unit) { u.Constraints = []string{"changed"} }, nil},
		{"boundaries", func(u *plan.Unit) { u.Boundaries = []string{"changed"} }, nil},
		{"dependencies", func(u *plan.Unit) { u.DependsOn = []string{"other"} }, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			after := before
			test.change(&after)
			if got := ReworkChanges(test.criteria, before, after); !slices.Equal(got, []string{test.name}) {
				t.Fatalf("changes %v", got)
			}
			rework, _, _, _ := Classify(test.criteria, []string{"unit"}, plan.Plan{Units: []plan.Unit{before}}, plan.Plan{Units: []plan.Unit{after}})
			if !slices.Equal(rework, []string{"unit"}) {
				t.Fatalf("rework %v", rework)
			}
		})
	}
	after := before
	after.Task = "changed"
	after.Acceptance = []string{"done"}
	after.DependsOn = []string{"other"}
	if got := ReworkChanges([]string{"spec#1"}, before, after); !slices.Equal(got, []string{"criteria", "task", "acceptance", "dependencies"}) {
		t.Fatalf("combined %v", got)
	}
}
