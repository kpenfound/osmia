// Package feature is the workstream kind that builds a ratified spec as
// units: each unit is built by a builder, checked, reviewed and landed as one
// commit on the feature branch.
package feature

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The documents of a feature workstream.
const (
	SpecPath = "spec.md"
	PlanPath = "plan.json"
)

// Plan is the plan document: the units that realise the spec.
type Plan struct {
	Units []PlanUnit `json:"units"`
	// After names the projects whose workstream of the same workgroup must
	// merge before this one is delivered. Nothing waits to be built for it.
	After []string `json:"after,omitempty"`
}

// Waits lists every project the plan or one of its units names in after.
func (p Plan) Waits() []string {
	out := slices.Clone(p.After)
	for _, u := range p.Units {
		for _, name := range u.After {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// PlanUnit is one unit of a plan.
type PlanUnit struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Task       string   `json:"task"`
	Acceptance []string `json:"acceptance"`
	Criteria   []int    `json:"criteria"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Footprint  []string `json:"footprint,omitempty"`
	// After names the projects whose workstream of the same workgroup must
	// merge before this unit is built.
	After []string `json:"after,omitempty"`
}

var (
	prescribesTest = regexp.MustCompile(`(?i)^\W*(?:(?:a|an|the|one|two|each|every|new)\s+)?(?:[a-z0-9-]+\s+){0,2}tests?\b(?:\s+\S+){0,8}?\s+(?:shows?|proves?|fails?|passes|asserts?|verif(?:y|ies)|demonstrates?|covers?|checks?|validates?)\b|^\W*Test[A-Z]\w*\s+(?:passes|fails|shows)`)
	criterion      = regexp.MustCompile(`(?m)^\s*(\d+)[.)]\s+\S`)
	unitID         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
)

// Criteria returns the numbers of the numbered criteria of a spec.
func Criteria(spec string) []int {
	var out []int
	for _, m := range criterion.FindAllStringSubmatch(spec, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// ParsePlan reads a plan document.
func ParsePlan(text string) (Plan, error) {
	var p Plan
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return p, fmt.Errorf("plan.json is not a plan: %v. It is an object with a units list; each unit has id, title, task, acceptance, criteria, depends_on, footprint and after", err)
	}
	return p, nil
}

// Validate checks a spec and a plan together and reports every problem.
func Validate(spec, planText string) error {
	var problems []string
	criteria := Criteria(spec)
	if len(criteria) == 0 {
		problems = append(problems, "spec.md has no numbered acceptance criteria")
	}
	plan, err := ParsePlan(planText)
	if err != nil {
		return err
	}
	if len(plan.Units) == 0 {
		problems = append(problems, "plan.json has no units")
	}
	ids := map[string]bool{}
	served := map[int]bool{}
	for _, u := range plan.Units {
		switch {
		case !unitID.MatchString(u.ID):
			problems = append(problems, fmt.Sprintf("unit id %q must be lower-case letters, digits and hyphens", u.ID))
		case ids[u.ID]:
			problems = append(problems, fmt.Sprintf("unit id %q is used twice", u.ID))
		}
		ids[u.ID] = true
		if strings.TrimSpace(u.Title) == "" || strings.TrimSpace(u.Task) == "" {
			problems = append(problems, fmt.Sprintf("unit %s needs a title and a task", u.ID))
		}
		if len(u.Acceptance) == 0 {
			problems = append(problems, fmt.Sprintf("unit %s has no acceptance", u.ID))
		}
		for _, item := range u.Acceptance {
			if prescribesTest.MatchString(item) {
				problems = append(problems, fmt.Sprintf("unit %s has an acceptance item that prescribes a test (%q). Say what must be true of the finished work; the builder chooses how to prove it", u.ID, clip(item, 80)))
			}
		}
		if slices.ContainsFunc(u.After, func(name string) bool { return strings.TrimSpace(name) == "" }) {
			problems = append(problems, fmt.Sprintf("unit %s names an empty project in after", u.ID))
		}
		if len(u.Criteria) == 0 {
			problems = append(problems, fmt.Sprintf("unit %s serves no criterion", u.ID))
		}
		for _, n := range u.Criteria {
			if !slices.Contains(criteria, n) {
				problems = append(problems, fmt.Sprintf("unit %s serves criterion %d, which spec.md does not have", u.ID, n))
			}
			served[n] = true
		}
	}
	for _, n := range criteria {
		if !served[n] {
			problems = append(problems, fmt.Sprintf("no unit serves criterion %d", n))
		}
	}
	for _, u := range plan.Units {
		for _, dep := range u.DependsOn {
			if !ids[dep] {
				problems = append(problems, fmt.Sprintf("unit %s depends on %q, which is not a unit", u.ID, dep))
			}
		}
	}
	if len(problems) == 0 {
		if cycle := cyclic(plan); cycle != "" {
			problems = append(problems, "units depend on each other in a cycle through "+cycle)
		}
	}
	if len(problems) != 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func clip(text string, n int) string {
	if runes := []rune(text); len(runes) > n {
		return string(runes[:n]) + "…"
	}
	return text
}

func cyclic(plan Plan) string {
	deps := map[string][]string{}
	for _, u := range plan.Units {
		deps[u.ID] = u.DependsOn
	}
	state := map[string]int{}
	var visit func(string) string
	visit = func(id string) string {
		switch state[id] {
		case 1:
			return id
		case 2:
			return ""
		}
		state[id] = 1
		for _, dep := range deps[id] {
			if found := visit(dep); found != "" {
				return found
			}
		}
		state[id] = 2
		return ""
	}
	for _, u := range plan.Units {
		if found := visit(u.ID); found != "" {
			return found
		}
	}
	return ""
}

func literal(pattern string) string {
	if i := strings.IndexAny(pattern, "*?["); i >= 0 {
		pattern = pattern[:i]
	}
	return strings.TrimSuffix(pattern, "/")
}

// Overlap reports whether two footprints may touch the same code. A unit
// with no footprint may touch anything.
func Overlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, x := range a {
		for _, y := range b {
			px, py := literal(x), literal(y)
			if px == py || strings.HasPrefix(px, py+"/") || strings.HasPrefix(py, px+"/") || px == "" || py == "" {
				return true
			}
		}
	}
	return false
}
