// Package decisioncontext composes collected decision evidence without reading
// workflow state or making decisions.
package decisioncontext

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Availability describes what a collector established about a section.
type Availability string

// Evidence availability distinguishes verified absence from collection failures.
const (
	Available    Availability = "available"
	Empty        Availability = "known-empty"
	Inapplicable Availability = "inapplicable"
	Missing      Availability = "missing"
	Unreadable   Availability = "unreadable"
	Stale        Availability = "stale"
	Truncated    Availability = "truncated"
)

// Source identifies the collected record and revision, without discovering it.
type Source struct {
	Kind     string
	ID       string
	Revision int
}

// Option is a legal choice and the effect of choosing it.
type Option struct {
	Name        string
	Description string
}

// Section is evidence selected by a collector. Required marks material needed
// for this decision. Higher Priority retains whole sections first within each
// requiredness class. Truncated content remains incomplete even if it fits.
// Detail records collection limitations or why evidence is empty or inapplicable.
type Section struct {
	Label        string
	Source       Source
	Required     bool
	Priority     int
	Availability Availability
	Content      string
	Detail       string
}

// Input is collected decision material. Criteria and Options retain caller order;
// sections are ordered by requiredness, descending priority, then label.
// Authority and Criteria describe the applicable rules, not approval advice.
type Input struct {
	Purpose   string
	Authority string
	Criteria  []string
	Options   []Option
	Sections  []Section
}

// Budget measures the actual serialized request, including its model, questions,
// options and escaping. RequestBytes must be a deterministic, side-effect-free
// serializer of the envelope that will carry state.
type Budget struct {
	MaxBytes     int
	RequestBytes func(state string) (int, error)
}

// Diagnostic describes the availability and actual supply of one section.
// Omitted means readable content was excluded by the request budget.
type Diagnostic struct {
	Label        string
	Source       Source
	Required     bool
	Availability Availability
	Supplied     bool
	Omitted      bool
	Detail       string
	Action       string
}

// Output contains bounded state, references only to supplied evidence, and the
// completeness of required evidence. Diagnostics also describe optional losses.
// State is empty when even the metadata cannot fit the serialized budget.
type Output struct {
	State        string
	Sources      []Source
	Diagnostics  []Diagnostic
	Complete     bool
	RequestBytes int
}

// ErrIncomplete identifies missing or incomplete required evidence. Adapters
// must use their existing collector-error or fallback path rather than send it.
var ErrIncomplete = errors.New("decision evidence incomplete")

// ErrBudget identifies an envelope or evidence metadata too large to compose.
var ErrBudget = errors.New("decision request exceeds composition budget")

// IncompleteError names the required evidence to recover or route for handling.
type IncompleteError struct {
	Diagnostics []Diagnostic
}

// Error reports actionable limitations independently of provider failures.
func (e *IncompleteError) Error() string {
	var problems []string
	for _, d := range e.Diagnostics {
		problems = append(problems, fmt.Sprintf("%s (%s; %s %q revision %d): %s %s", d.Label, d.Availability, d.Source.Kind, d.Source.ID, d.Source.Revision, d.Detail, d.Action))
	}
	return ErrIncomplete.Error() + ": " + strings.Join(problems, "; ")
}

// Unwrap allows callers to distinguish evidence incompleteness with errors.Is.
func (e *IncompleteError) Unwrap() error { return ErrIncomplete }

type part struct {
	section Section
	include bool
}

// Build renders collected inputs and measures the actual request. It never
// shortens content: a section fits whole or its omission is explicit. When
// required evidence is incomplete, Output is diagnostic material, not a request
// to send. No trace lookup, persistence, eligibility or approval occurs here.
func Build(in Input, budget Budget) (Output, error) {
	parts, err := prepare(in, budget)
	if err != nil {
		return Output{}, err
	}
	measure := func() (Output, error) {
		out := render(in, parts)
		n, err := budget.RequestBytes(out.State)
		if err != nil {
			return Output{}, fmt.Errorf("serialize decision request: %w", err)
		}
		if n < 0 {
			return Output{}, errors.New("serialized request size must not be negative")
		}
		out.RequestBytes = n
		return out, nil
	}
	out, err := measure()
	if err != nil {
		return Output{}, err
	}
	if out.RequestBytes <= budget.MaxBytes {
		return finish(out)
	}
	for i := range parts {
		parts[i].include = false
	}
	out, err = measure()
	if err != nil {
		return Output{}, err
	}
	if out.RequestBytes > budget.MaxBytes {
		out.State, out.Sources, out.Complete = "", nil, false
		for i := range out.Diagnostics {
			out.Diagnostics[i].Supplied = false
		}
		return out, fmt.Errorf("%w: metadata needs %d bytes, limit %d; reduce the collected metadata or question/options envelope", ErrBudget, out.RequestBytes, budget.MaxBytes)
	}
	for i := range parts {
		if parts[i].section.Content == "" {
			continue
		}
		parts[i].include = true
		candidate, err := measure()
		if err != nil {
			return Output{}, err
		}
		if candidate.RequestBytes <= budget.MaxBytes {
			out = candidate
		} else {
			parts[i].include = false
		}
	}
	return finish(out)
}

func prepare(in Input, budget Budget) ([]part, error) {
	if budget.MaxBytes <= 0 || budget.RequestBytes == nil {
		return nil, errors.New("a positive byte budget and actual request serializer are required")
	}
	if strings.TrimSpace(in.Purpose) == "" || strings.TrimSpace(in.Authority) == "" || len(in.Criteria) == 0 {
		return nil, errors.New("decision purpose, applicable authority and criteria are required")
	}
	metadata := []string{in.Purpose, in.Authority}
	metadata = append(metadata, in.Criteria...)
	for _, o := range in.Options {
		metadata = append(metadata, o.Name, o.Description)
	}
	for _, text := range metadata {
		if !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
			return nil, errors.New("decision metadata must be nonempty UTF-8 text")
		}
	}
	seen := map[string]bool{}
	parts := make([]part, 0, len(in.Sections))
	for _, s := range in.Sections {
		if strings.TrimSpace(s.Label) == "" || seen[s.Label] || s.Source.Revision < 0 {
			return nil, errors.New("evidence needs unique nonempty UTF-8 labels, UTF-8 metadata and nonnegative revisions")
		}
		for _, text := range []string{s.Label, s.Detail, s.Source.Kind, s.Source.ID} {
			if !utf8.ValidString(text) {
				return nil, fmt.Errorf("evidence %q has invalid UTF-8 metadata", s.Label)
			}
		}
		seen[s.Label] = true
		switch s.Availability {
		case Available, Empty, Inapplicable, Missing, Unreadable, Stale, Truncated:
		default:
			return nil, fmt.Errorf("evidence %q needs an explicit availability", s.Label)
		}
		if (s.Availability == Empty || s.Availability == Inapplicable) && (s.Content != "" || strings.TrimSpace(s.Detail) == "") {
			return nil, fmt.Errorf("evidence %q needs a reason and no content when empty or inapplicable", s.Label)
		}
		if s.Availability == Available && strings.TrimSpace(s.Content) == "" {
			s.Availability, s.Detail = Missing, "No content supplied; the collector did not establish known empty evidence."
		}
		if !utf8.ValidString(s.Content) {
			s.Availability, s.Detail = Unreadable, "Collected content is not valid UTF-8."
		}
		if s.Availability == Missing || s.Availability == Unreadable || s.Availability == Inapplicable {
			s.Content = ""
		}
		if (s.Content != "" || s.Availability == Empty) && (s.Source.Kind == "" || s.Source.ID == "") {
			return nil, fmt.Errorf("evidence %q needs the identity of its supplied source", s.Label)
		}
		parts = append(parts, part{section: s, include: true})
	}
	slices.SortFunc(parts, func(a, b part) int {
		if a.section.Required != b.section.Required {
			if a.section.Required {
				return -1
			}
			return 1
		}
		if a.section.Priority != b.section.Priority {
			if a.section.Priority > b.section.Priority {
				return -1
			}
			return 1
		}
		return strings.Compare(a.section.Label, b.section.Label)
	})
	return parts, nil
}

func render(in Input, parts []part) Output {
	out := Output{Complete: true}
	seen := map[Source]bool{}
	for _, p := range parts {
		s := p.section
		d := Diagnostic{
			Label: s.Label, Source: s.Source, Required: s.Required,
			Availability: s.Availability, Detail: s.Detail,
			Supplied: s.Availability == Empty || p.include && s.Content != "",
			Omitted:  !p.include && s.Content != "",
		}
		switch {
		case d.Omitted:
			d.Action = "Supply the whole section within the request budget or route the decision for existing owner/manager handling; no prefix establishes completeness."
		case s.Availability == Missing:
			d.Action = "Collect the record at the applicable revision, or establish why it is empty or inapplicable."
		case s.Availability == Unreadable:
			d.Action = "Recover readable evidence from the authoritative record, or route the decision for existing owner/manager handling."
		case s.Availability == Stale:
			d.Action = "Collect the revision applicable to this decision."
		case s.Availability == Truncated:
			d.Action = "Collect complete decision-critical evidence; omitted material remains unresolved."
		}
		if d.Required && limited(d) {
			out.Complete = false
		}
		out.Diagnostics = append(out.Diagnostics, d)
		if d.Supplied && !seen[s.Source] {
			out.Sources = append(out.Sources, s.Source)
			seen[s.Source] = true
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Decision purpose\n%s\n\n## Applicable authority\n%s\n\n## Decision criteria\n", in.Purpose, in.Authority)
	for _, criterion := range in.Criteria {
		fmt.Fprintf(&b, "- %s\n", criterion)
	}
	if len(in.Options) > 0 {
		b.WriteString("\n## Legal options\n")
		for _, o := range in.Options {
			fmt.Fprintf(&b, "- %q: %s\n", o.Name, o.Description)
		}
	}
	completeness := "complete"
	if !out.Complete {
		completeness = "incomplete; use existing fallback or owner/manager handling"
	}
	fmt.Fprintf(&b, "\n## Evidence\nRequired evidence: %s\n", completeness)
	for i, p := range parts {
		d := out.Diagnostics[i]
		fmt.Fprintf(&b, "\n### %q\nRecord: %q %q revision %d\nRequired: %t\nAvailability: %s\nSupplied: %t\nOmitted for budget: %t\n", d.Label, d.Source.Kind, d.Source.ID, d.Source.Revision, d.Required, d.Availability, d.Supplied, d.Omitted)
		if d.Detail != "" {
			fmt.Fprintf(&b, "Detail: %s\n", d.Detail)
		}
		if d.Action != "" {
			fmt.Fprintf(&b, "Action: %s\n", d.Action)
		}
		if p.include && p.section.Content != "" {
			fmt.Fprintf(&b, "Content:\n%s\n", p.section.Content)
		}
	}
	out.State = b.String()
	return out
}

func limited(d Diagnostic) bool {
	return d.Omitted || d.Availability != Available && d.Availability != Empty && d.Availability != Inapplicable
}

func finish(out Output) (Output, error) {
	if out.Complete {
		return out, nil
	}
	var diagnostics []Diagnostic
	for _, d := range out.Diagnostics {
		if d.Required && limited(d) {
			diagnostics = append(diagnostics, d)
		}
	}
	return out, &IncompleteError{Diagnostics: diagnostics}
}
