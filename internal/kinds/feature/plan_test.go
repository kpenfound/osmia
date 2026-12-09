package feature

import (
	"strings"
	"testing"
)

func TestAnAcceptanceItemWrittenAsATestIsRefusedAndOneWrittenAsBehaviourIsNot(t *testing.T) {
	const spec = "# Uploads\n\n1. An interrupted upload resumes.\n"
	plan := func(item string) string {
		return `{"units":[{"id":"resume","title":"The resume endpoint","task":"Build it.","acceptance":[` + quote(item) + `],"criteria":[1]}]}`
	}
	for item, refused := range map[string]bool{
		"A Go test run by dagger check shows that a resumed upload keeps its chunks": true,
		"Table-driven tests of the helper show the flag value is used":               true,
		"An integration test with seeded events shows exact counts":                  true,
		"Tests show a 4xx, a 5xx and a redirect are refused":                         true,
		"A committed test fails unless the dashboard keeps its uid":                  true,
		"TestUploadsResume passes with telemetry enabled":                            true,
		"An interrupted upload resumes from the last acknowledged chunk":             false,
		"dagger check fails when docs/openapi.json differs from the generated one":   false,
		"A request that tests the limit is refused":                                  false,
		"The latest test results appear on the dashboard":                            false,
		"internal/uploads/resume_test.go covers the dropped connection":              false,
	} {
		err := Validate(spec, plan(item))
		if got := err != nil && strings.Contains(err.Error(), "prescribes a test"); got != refused {
			t.Errorf("acceptance %q: refused as a prescribed test = %v, want %v (%v)", item, got, refused, err)
		}
	}
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}
