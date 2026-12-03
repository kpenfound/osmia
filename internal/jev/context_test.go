package jev_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
)

func decisionEvidence(content string) decisioncontext.Input {
	return decisioncontext.Input{
		Purpose:   "Determine whether the proposal fits recorded intent.",
		Authority: decisioncontext.DecisionAuthority(true),
		Criteria:  []string{"Preserve explicit owner constraints."},
		Sections: []decisioncontext.Section{{
			Label: "Owner intent", Source: decisioncontext.Source{Kind: "document", ID: "handed", Revision: 2},
			Required: true, Availability: decisioncontext.Available, Content: content,
		}},
	}
}

func TestComposedDecisionsMeasureTheSentEnvelopeAndRetainFullBodies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	settings := testSettings()
	p := &jevtest.Provider{Results: []jevtest.Result{pick("a", 0.99, "b")}}
	j := judge(&settings, p, "key")
	for _, kind := range jev.Kinds() {
		options := []string{"a", "b"}
		if kind == jev.KindRatification {
			options = []string{"a"}
		}
		req := decisionRequest(kind, "subject:composed", "", options...)
		content := strings.Repeat("x", 58<<10) + strings.Repeat("\n\"<>&漢", 100) + "OWNER HOLD: publication requires owner review."
		composed, out, err := jev.ComposeDecision(settings.Model, req, decisionEvidence(content))
		if err != nil || !out.Complete {
			t.Fatalf("%s composition: %+v, %v", kind, out.Diagnostics, err)
		}
		if out.RequestBytes < 60<<10 || out.RequestBytes > 64<<10 || !strings.Contains(composed.State, "OWNER HOLD: publication requires owner review.") {
			t.Fatalf("%s bytes = %d or late evidence missing", kind, out.RequestBytes)
		}
		if !reflect.DeepEqual(composed.Sources, []jev.Source{{Kind: "document", ID: "handed", Revision: 2}}) {
			t.Fatalf("%s sources = %+v", kind, composed.Sources)
		}
		res := j.Decide(context.Background(), f.repo, composed)
		if res.Status != jev.Binding || res.Judgment == "" {
			t.Fatalf("%s decision = %+v", kind, res)
		}
		records := f.records(t, res.Judgment)
		last := records[len(records)-1]
		if len(last.Request) != out.RequestBytes || last.RequestBytes != out.RequestBytes || !json.Valid(last.Request) {
			t.Fatalf("%s retained body = %d bytes, recorded = %d, composed = %d", kind, len(last.Request), last.RequestBytes, out.RequestBytes)
		}
		asked := p.Requests()
		body, err := asked[len(asked)-1].Body(settings.Model)
		if err != nil || string(body) != string(last.Request) || len(body) != out.RequestBytes {
			t.Fatalf("%s sent body differs from composed or retained body: %v", kind, err)
		}
		if !reflect.DeepEqual(last.Sources, composed.Sources) {
			t.Fatalf("%s retained sources = %+v", kind, last.Sources)
		}
		var envelope struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(last.Request, &envelope); err != nil || envelope.State != composed.State {
			t.Fatalf("%s retained state: %v", kind, err)
		}
		if kind == jev.KindRatification || kind == jev.KindDeliveryRoute {
			if !strings.Contains(composed.State, "\"defer\"") {
				t.Fatalf("%s implicit deferral missing from legal options", kind)
			}
		}
	}
}

func TestComposedDecisionRejectsEscapingLossAndOversizeEnvelope(t *testing.T) {
	t.Parallel()
	settings := testSettings()
	req := decisionRequest(jev.KindRatification, "subject:incomplete", "", "a")
	in := decisionEvidence(strings.Repeat("\n\"", 17<<10) + "Do not publish.")
	composed, out, err := jev.ComposeDecision(settings.Model, req, in)
	if !errors.Is(err, decisioncontext.ErrIncomplete) || out.Complete || composed.Kind != "" || composed.State != "" || len(out.Sources) != 0 {
		t.Fatalf("serialized escaping loss = %+v, %+v, %v", composed, out.Diagnostics, err)
	}
	if len(out.State) == 0 || out.RequestBytes > 64<<10 || !out.Diagnostics[0].Omitted || out.Diagnostics[0].Action == "" {
		t.Fatalf("required loss diagnostics = %+v", out)
	}
	req.Options[0].Description = strings.Repeat("\n\"", 17<<10)
	_, out, err = jev.ComposeDecision(settings.Model, req, decisionEvidence("Owner constraint."))
	if !errors.Is(err, decisioncontext.ErrBudget) || errors.Is(err, decisioncontext.ErrIncomplete) || out.State != "" || out.Complete {
		t.Fatalf("oversize question/options = %+v, %v", out, err)
	}
}

func TestComposedDecisionIncompleteEvidenceUsesAnActionableCollectorError(t *testing.T) {
	t.Parallel()
	settings := testSettings()
	in := decisionEvidence("")
	in.Sections[0].Availability = decisioncontext.Missing
	req := decisionRequest(jev.KindRatification, "subject:missing", "", "a")
	req.Sources = []jev.Source{{Kind: "document", ID: "not-supplied", Revision: 9}}
	composed, out, err := jev.ComposeDecision(settings.Model, req, in)
	var incomplete *decisioncontext.IncompleteError
	if !errors.As(err, &incomplete) || !errors.Is(err, decisioncontext.ErrIncomplete) || errors.Is(err, decisioncontext.ErrBudget) {
		t.Fatalf("collector error = %v", err)
	}
	if composed.State != "" || composed.Kind != "" || len(composed.Sources) != 0 || len(out.Sources) != 0 || len(incomplete.Diagnostics) != 1 {
		t.Fatalf("incomplete collection yielded a request: %+v, %+v", composed, out)
	}
	if !strings.Contains(err.Error(), "Owner intent") || incomplete.Diagnostics[0].Action == "" || !strings.Contains(out.State, "Availability: missing") {
		t.Fatalf("collector diagnostic is not actionable: %v, %+v", err, out)
	}
}
