package journey

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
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
	if looked := string(f.request(http.MethodGet, "/history/"+workstream+"?kind=jev", nil, http.StatusOK)); !strings.Contains(looked, `"outcome":"decided"`) || !strings.Contains(looked, `"pick":"deliver"`) {
		t.Fatalf("the history does not record what Jev decided:\n%.1500s", looked)
	}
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
	looked := string(f.request(http.MethodGet, "/history/"+ratify.Subject+"?kind=jev", nil, http.StatusOK))
	for _, want := range []string{`"outcome":"recommended"`, `"pick":"ratify"`, `"confidence":0.62`, `"threshold":0.9`, `"decision_kind":"ratify"`} {
		if !strings.Contains(looked, want) {
			t.Fatalf("the history of Jev's look at the ratify decision lacks %s:\n%s", want, looked)
		}
	}
	f.answer(ratify, "ratify", "")
	answered := string(f.request(http.MethodGet, "/history/"+ratify.Subject+"?kind=decision-answered", nil, http.StatusOK))
	if !strings.Contains(answered, `"option":"ratify"`) || !strings.Contains(answered, `"recommended":"ratify"`) || !strings.Contains(answered, `"recommended_by":"jev"`) {
		t.Fatalf("the owner's answer is not recorded beside what Jev recommended:\n%s", answered)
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

func TestJevCannotSendAReviewedBranchRoundAgain(t *testing.T) {
	scripted := &jev{picks: map[string]pick{"ratify": {"ratify", 0.97}, "final-outcome": {"review", 0.99}}}
	f := newFactoryWith(t, scripted, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, workstream := f.handIn("uploads-rework")

	f.card("deliver")
	passed := false
	for _, turn := range f.agents.turnsOf("manage") {
		passed = passed || strings.Contains(turn.Prompt, "Passed to you by jev:") && strings.Contains(turn.Prompt, "an option the decision does not offer")
	}
	if !passed {
		t.Error("the manager was not told who passed it the decision and why")
	}
	if reviews := len(f.agents.turnsOf("review-final")); reviews != 1 {
		t.Fatalf("%d final reviews ran, want the one: nothing changed after it", reviews)
	}
	if history := string(f.request(http.MethodGet, "/history/"+workstream+"?kind=decision-answered", nil, http.StatusOK)); strings.Contains(history, `"by":"jev","confidence":0.99`) {
		t.Fatalf("Jev's pick of another review took effect:\n%.1500s", history)
	}
}

func TestAfterTwoFinalReviewsWhatHappensNextIsTheOwners(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	const brief = "Uploads resume without duplicating chunks. Deliver it."
	var refused string
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				if out := call(t, req, "answer", map[string]string{"decision": m[1], "option": "review", "text": "Look again."}); strings.HasPrefix(out, "Refused: ") {
					refused = out
					call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "It has been reviewed enough.", "recommendation": brief, "option": "deliver"}})
				}
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-review-again")
	f.answer(f.card("ratify"), "ratify", "")

	outcome := f.card("final-outcome")
	if reviews := len(f.agents.turnsOf("review-final")); reviews != 3 || !strings.Contains(outcome.Question, "has had 3 final reviews") {
		t.Fatalf("after %d final reviews the owner's card asks %q", reviews, outcome.Question)
	}
	if !strings.Contains(refused, "is the owner's to pick") || outcome.Recommended != "deliver" {
		t.Fatalf("the manager asking for a third review again was answered %q, and the owner's card recommends %q", refused, outcome.Recommended)
	}
	for _, o := range outcome.Options {
		if o.Needs != "owner" {
			t.Fatalf("option %s of the third final-outcome decision is open to %q", o.Name, o.Needs)
		}
	}
	f.answer(outcome, "deliver", "")
	deliver := f.card("deliver")
	if deliver.Recommendation != brief || deliver.RecommendationBy != "manager" {
		t.Fatalf("the deliver card carries %q by %q, want the manager's brief %q", deliver.Recommendation, deliver.RecommendationBy, brief)
	}
}

func TestHillClimbFinalReviewComparesTheKeptAttemptToTheRecordedBase(t *testing.T) {
	f := newFactory(t, nil)
	f.publishWithoutStatuses()
	f.startClimb(guardrailSpec, func(t *testing.T, req turns.Request) (string, error) {
		f.agents.on("manage", passReviewDecision)
		return climbScore("90")(t, req)
	})
	f.reviewAfterMissingCI(f.card("checks-missing"), "score.txt", map[string]string{"score.txt": "90"})
	if body := f.host.pull(1).Body; !strings.Contains(body, "Baseline 100, best 90") || !strings.Contains(body, "Attempt 1 kept") {
		t.Fatalf("the reviewed climb lost its scores: %s", body)
	}
}
