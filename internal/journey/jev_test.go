package journey

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/server"
)

func TestJevsConfidentPickIsTheDecisionAndTheOwnerSeesNoCard(t *testing.T) {
	scripted := &jev{picks: map[string]pick{"ratify": {"ratify", 0.97}, "final-outcome": {"deliver", 0.95}, "deliver": {"ready", 0.93}}}
	f := newFactoryWith(t, scripted, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, workstream := f.handIn("uploads-jev")

	f.eventually("the pull request marked ready without the owner", func(server.Board) bool {
		if cards := f.inbox(); len(cards) != 0 {
			t.Fatalf("a %s card reached the owner although Jev was confident", cards[0].Kind)
		}
		pr := f.host.pull(1)
		return pr.Number == 1 && !pr.Draft
	})
	history := string(f.request(http.MethodGet, "/history/"+workstream, nil, http.StatusOK))
	if !strings.Contains(history, `"actor":"jev"`) || !strings.Contains(history, "jev answered deliver: Mark ready for review") {
		t.Fatalf("the workstream's history does not record Jev as the one who decided:\n%.2000s", history)
	}
}

func TestAPickBelowTheThresholdReachesTheOwnerWithJevsView(t *testing.T) {
	scripted := &jev{picks: map[string]pick{"ratify": {"ratify", 0.62}}}
	f := newFactoryWith(t, scripted, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.handIn("uploads-unsure")

	ratify := f.card("ratify")
	if len(ratify.Passed) != 1 || ratify.Passed[0].By != "jev" || !strings.Contains(ratify.Passed[0].Why, `Jev recommends "Ratify" with confidence 0.62, below the 0.90`) {
		t.Fatalf("ratify card after an unsure Jev: %+v", ratify.Passed)
	}
	if ratify.Recommended != "ratify" {
		t.Fatalf("the card marks %q as recommended, want Jev's pick", ratify.Recommended)
	}
	if _, built := subject(f.board(), "unit", ""); built {
		t.Fatal("work started on a pick below the threshold")
	}
}

func TestWithJevDownTheDecisionMovesOn(t *testing.T) {
	scripted := &jev{fail: true}
	f := newFactoryWith(t, scripted, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.handIn("uploads-jev-down")

	ratify := f.card("ratify")
	if len(ratify.Passed) != 1 || !strings.Contains(ratify.Passed[0].Why, "Jev could not be asked") {
		t.Fatalf("ratify card with Jev down: %+v", ratify.Passed)
	}
	f.answer(ratify, "ratify", "")
	f.card("deliver")
}
