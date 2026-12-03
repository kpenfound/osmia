package jev_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
)

func TestComposedTransitionAccountsForEveryQuestionAndRetainsTheSentBody(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	settings := testSettings()
	p := &jevtest.Provider{Results: []jevtest.Result{transitionAnswer("checking", "checking", 0.2)}}
	req := transitionRequest("composed-transition")
	req.Questions[0].Instructions = strings.Repeat("environment ", 500)
	content := strings.Repeat("x", 40<<10) + "\n```\nBinding constraint at the tail.\n```"
	composed, out, err := jev.ComposeTransition(settings.Model, req, decisionEvidence(content))
	if err != nil || !out.Complete {
		t.Fatalf("composition: %+v, %v", out, err)
	}
	res := judge(&settings, p, "key").DecideTransition(context.Background(), f.repo, composed)
	if !res.Answered {
		t.Fatalf("result: %+v", res)
	}
	body, err := p.Requests()[0].Body(settings.Model)
	if err != nil || len(body) != out.RequestBytes || len(body) > 64<<10 || !strings.Contains(string(body), "Binding constraint at the tail.") {
		t.Fatalf("sent bytes: %d, composed: %d, %v", len(body), out.RequestBytes, err)
	}
	records := f.records(t, res.Judgment)
	rec := records[len(records)-1]
	if string(rec.Request) != string(body) || len(rec.Sources) != 1 || rec.Sources[0].ID != "handed" {
		t.Fatalf("retained request or sources mismatch: %+v", rec)
	}
}

func TestComposedTransitionDistinguishesEnvelopeBudgetFromIncompleteEvidence(t *testing.T) {
	t.Parallel()
	req := transitionRequest("bounded-transition")
	req.Questions[0].Instructions = strings.Repeat("own question ", 6000)
	composed, _, err := jev.ComposeTransition(testSettings().Model, req, decisionEvidence("Owner intent."))
	if !errors.Is(err, decisioncontext.ErrBudget) || composed.State != nil {
		t.Fatalf("oversize questions: %+v, %v", composed, err)
	}
	req = transitionRequest("bounded-transition")
	composed, out, err := jev.ComposeTransition(testSettings().Model, req, decisionEvidence(strings.Repeat("\"<&漢\n", 15000)+"TAIL HOLD"))
	if !errors.Is(err, decisioncontext.ErrIncomplete) || composed.State != nil || len(composed.Sources) != 0 || out.Complete {
		t.Fatalf("required evidence: %+v, %v", out, err)
	}
}

func TestComposedTransitionReportsOptionalOmissionsAndOnlySuppliedSources(t *testing.T) {
	t.Parallel()
	in := decisionEvidence("The owner prohibits removing validation.")
	in.Sections = append(in.Sections, decisioncontext.Section{Label: "Supporting transcript", Source: decisioncontext.Source{Kind: "transcript", ID: "history", Revision: 3}, Availability: decisioncontext.Available, Content: strings.Repeat("optional history ", 10000)})
	req, out, err := jev.ComposeTransition(testSettings().Model, transitionRequest("optional-history"), in)
	if err != nil || !out.Complete || len(req.Sources) != 1 || req.Sources[0].ID != "handed" {
		t.Fatalf("composition: %+v, %+v, %v", req.Sources, out, err)
	}
	body, err := json.Marshal(req.State)
	if err != nil || !strings.Contains(string(body), "Omitted for budget: true") || !strings.Contains(string(body), "Supporting transcript") || strings.Contains(string(body), "optional history optional history") {
		t.Fatalf("omission diagnostics: %s, %v", body, err)
	}
}
