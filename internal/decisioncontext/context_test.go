package decisioncontext_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	dc "github.com/kpenfound/osmia/internal/decisioncontext"
)

func collected() dc.Input {
	return dc.Input{
		Purpose:   "Does this proposal fit the recorded intent?",
		Authority: dc.DecisionAuthority(true),
		Criteria:  []string{"Preserve the recorded publication constraint."},
		Options:   []dc.Option{{Name: "accept", Description: "Accept the proposal."}},
	}
}

func section(label, content string, availability dc.Availability) dc.Section {
	return dc.Section{
		Label: label, Source: dc.Source{Kind: "document", ID: label, Revision: 3},
		Required: true, Availability: availability, Content: content,
	}
}

func budget(maxBytes int) dc.Budget {
	return dc.Budget{MaxBytes: maxBytes, RequestBytes: func(state string) (int, error) {
		body, err := json.Marshal(struct {
			State    string
			Question string
		}{state, "Which legal option fits?"})
		return len(body), err
	}}
}

func TestCollectedEvidenceIsDeterministicAndLabeled(t *testing.T) {
	t.Parallel()
	in := collected()
	in.Sections = []dc.Section{
		section("Proposal", "The proposed work.", dc.Available),
		section("Owner intent", "Keep publication manual.", dc.Available),
		section("Holds", "", dc.Empty),
	}
	in.Sections[1].Priority = 10
	in.Sections[2].Detail = "The recorded hold list is empty."
	original := slices.Clone(in.Sections)
	first, err := dc.Build(in, budget(64<<10))
	if err != nil || !first.Complete {
		t.Fatalf("composition = %+v, %v", first, err)
	}
	slices.Reverse(in.Sections)
	second, err := dc.Build(in, budget(64<<10))
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("equivalent collections differ: %+v, %v", second, err)
	}
	slices.Reverse(in.Sections)
	if !reflect.DeepEqual(in.Sections, original) {
		t.Fatal("composition mutated the collected sections")
	}
	for _, want := range []string{
		"## Decision purpose", in.Purpose, "## Applicable authority", in.Authority,
		"## Decision criteria", in.Criteria[0], "## Legal options", "Accept the proposal.",
		"Required evidence: complete", "Keep publication manual.", "known-empty",
		"Record: \"document\" \"Owner intent\" revision 3",
	} {
		if !strings.Contains(first.State, want) {
			t.Fatalf("state lacks %q: %s", want, first.State)
		}
	}
	wantSources := []dc.Source{original[1].Source, original[2].Source, original[0].Source}
	if !reflect.DeepEqual(first.Sources, wantSources) || len(first.Diagnostics) != 3 {
		t.Fatalf("provenance or diagnostics = %+v, %+v", first.Sources, first.Diagnostics)
	}
}

func TestEvidenceAvailabilityPreservesAbsenceAndFailures(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		availability       dc.Availability
		content            string
		complete, supplied bool
	}{
		{"available", dc.Available, "Owner constraint", true, true},
		{"empty", dc.Empty, "", true, true},
		{"inapplicable", dc.Inapplicable, "", true, false},
		{"missing", dc.Missing, "", false, false},
		{"unreadable", dc.Unreadable, "not recovered", false, false},
		{"stale", dc.Stale, "Earlier owner constraint", false, true},
		{"truncated", dc.Truncated, "A prefix", false, true},
		{"unsupplied", dc.Available, "", false, false},
		{"invalid UTF-8", dc.Available, string([]byte{0xff}), false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := collected()
			s := section("Owner evidence", c.content, c.availability)
			s.Detail = "Collector's record or limitation."
			in.Sections = []dc.Section{s}
			out, err := dc.Build(in, budget(64<<10))
			if out.Complete != c.complete || len(out.Diagnostics) != 1 {
				t.Fatalf("output = %+v, %v", out, err)
			}
			d := out.Diagnostics[0]
			if d.Supplied != c.supplied || len(out.Sources) != boolCount(c.supplied) || !utf8.ValidString(out.State) {
				t.Fatalf("supply or encoding = %+v", out)
			}
			if c.complete {
				if err != nil || d.Availability != c.availability {
					t.Fatalf("known evidence = %+v, %v", d, err)
				}
			} else {
				var incomplete *dc.IncompleteError
				if !errors.Is(err, dc.ErrIncomplete) || !errors.As(err, &incomplete) || len(incomplete.Diagnostics) != 1 || d.Action == "" {
					t.Fatalf("required limitation = %+v, %v", d, err)
				}
				if !strings.Contains(out.State, "Required evidence: incomplete") || !strings.Contains(err.Error(), "Owner evidence") {
					t.Fatalf("incompleteness is not explicit: %s, %v", out.State, err)
				}
			}
		})
	}
}

func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestOptionalLossAndSuppliedSourceReferencesAreExplicit(t *testing.T) {
	t.Parallel()
	in := collected()
	a := section("Intent", "Keep the owner constraint.", dc.Available)
	b := section("Intent criteria", "The same record also requires review.", dc.Available)
	b.Source = a.Source
	unavailable := section("Earlier review", "", dc.Unreadable)
	unavailable.Required = false
	in.Sections = []dc.Section{a, b, unavailable}
	out, err := dc.Build(in, budget(64<<10))
	if err != nil || !out.Complete || !reflect.DeepEqual(out.Sources, []dc.Source{a.Source}) {
		t.Fatalf("composition = %+v, %v", out, err)
	}
	d := out.Diagnostics[2]
	if d.Availability != dc.Unreadable || d.Required || d.Supplied || d.Action == "" || !strings.Contains(out.State, "unreadable") {
		t.Fatalf("optional limitation = %+v", d)
	}
}

func TestWholeSectionBudgetRetainsLateEvidenceOrReportsItsLoss(t *testing.T) {
	t.Parallel()
	late := strings.Repeat("Ordinary supporting evidence.\n", 2000) + "OWNER HOLD: do not publish."
	for _, c := range []struct {
		name     string
		maxBytes int
	}{{"full", 128 << 10}, {"bounded", 4 << 10}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			maxBytes := c.maxBytes
			in := collected()
			long := section("Long owner record", late, dc.Available)
			decisive := section("Pinned ruling", "Preserve the explicit publication hold.", dc.Available)
			decisive.Priority = 10
			optional := section("Background", strings.Repeat("background ", 2000), dc.Available)
			optional.Required = false
			in.Sections = []dc.Section{long, decisive, optional}
			out, err := dc.Build(in, budget(maxBytes))
			if out.RequestBytes > maxBytes || !strings.Contains(out.State, decisive.Content) {
				t.Fatalf("budget or priority = %+v, %v", out, err)
			}
			if maxBytes == 128<<10 {
				if err != nil || !out.Complete || !strings.Contains(out.State, "OWNER HOLD: do not publish.") {
					t.Fatalf("late evidence not retained: %+v, %v", out, err)
				}
			} else {
				if !errors.Is(err, dc.ErrIncomplete) || out.Complete || strings.Contains(out.State, "Ordinary supporting evidence.") {
					t.Fatalf("loss looks complete: %+v, %v", out, err)
				}
				if !reflect.DeepEqual(out.Sources, []dc.Source{decisive.Source}) {
					t.Fatalf("unsupplied source is claimed: %+v", out.Sources)
				}
				d := out.Diagnostics[1]
				if !d.Omitted || d.Supplied || d.Action == "" || !strings.Contains(out.State, "Omitted for budget: true") {
					t.Fatalf("omission diagnostic = %+v", d)
				}
			}
		})
	}
}

func TestRequestEnvelopeAndSerializationFailuresAreDistinct(t *testing.T) {
	t.Parallel()
	in := collected()
	in.Sections = []dc.Section{section("Intent", "Keep the owner constraint.", dc.Available)}
	out, err := dc.Build(in, budget(10))
	if !errors.Is(err, dc.ErrBudget) || errors.Is(err, dc.ErrIncomplete) || out.State != "" || len(out.Sources) != 0 || out.Complete {
		t.Fatalf("oversize metadata = %+v, %v", out, err)
	}
	serializationErr := errors.New("cannot serialize envelope")
	_, err = dc.Build(in, dc.Budget{MaxBytes: 64 << 10, RequestBytes: func(string) (int, error) { return 0, serializationErr }})
	if !errors.Is(err, serializationErr) || errors.Is(err, dc.ErrIncomplete) || errors.Is(err, dc.ErrBudget) {
		t.Fatalf("serialization failure = %v", err)
	}
}

func TestEvidenceRequiresExplicitAvailabilityAndValidAbsence(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		evidence dc.Section
	}{
		{"unspecified", section("Intent", "Evidence", "")},
		{"false empty", section("Intent", "Hidden constraint", dc.Empty)},
		{"unexplained absence", section("Intent", "", dc.Inapplicable)},
		{"unidentified content", dc.Section{Label: "Intent", Required: true, Availability: dc.Available, Content: "Constraint"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := collected()
			in.Sections = []dc.Section{c.evidence}
			out, err := dc.Build(in, budget(64<<10))
			if err == nil || out.Complete || out.State != "" {
				t.Fatalf("invalid collection accepted: %+v, %v", out, err)
			}
		})
	}
}
