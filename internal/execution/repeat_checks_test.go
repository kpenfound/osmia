package execution

import (
	"github.com/kpenfound/osmia/internal/api"
	"testing"
)

func TestPassingChecksAllowOneFlakeConfirmationPerSelection(t *testing.T) {
	clean := UnitCheckRun{Unit: "u", Run: 1, Status: ChecksPassed, Candidate: "candidate", Base: "base", DiffSHA256: "diff", Selection: &api.CheckSelection{Mode: "selected", Links: []string{"check-a"}}}
	if mayRepeatPassingChecks(clean, nil) {
		t.Fatal("clean pass repeated")
	}
	flaky := clean
	flaky.Flaky = []string{"check-a"}
	if !mayRepeatPassingChecks(flaky, nil) {
		t.Fatal("flake confirmation refused")
	}
	confirmed := flaky
	confirmed.Run = 2
	if mayRepeatPassingChecks(confirmed, []UnitCheckRun{flaky}) {
		t.Fatal("second flake confirmation permitted")
	}
	changedBase := confirmed
	changedBase.Base = "other-base"
	if !mayRepeatPassingChecks(changedBase, []UnitCheckRun{flaky}) {
		t.Fatal("changed base reused old confirmation")
	}
	changedLinks := confirmed
	changedLinks.Selection = &api.CheckSelection{Mode: "selected", Links: []string{"check-b"}}
	if !mayRepeatPassingChecks(changedLinks, []UnitCheckRun{flaky}) {
		t.Fatal("changed selection reused old confirmation")
	}
	if !mayRepeatPassingChecks(UnitCheckRun{}, nil) {
		t.Fatal("first run refused")
	}
}
