package intake

import (
	"context"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
)

func TestDebateRoutingCollectsTheCurrentProposalIndependentlyOfTheLastDebatedRevision(t *testing.T) {
	t.Parallel()
	f := newRatificationEvidenceFixture(t)
	f.put(HandedDocument, "handed/stdin", "Keep validation enabled.", "stdin", 1)
	f.put("spec", "spec.md", "The initial draft.", "", 1)
	f.put("plan", "plan.json", "The initial plan.", "", 1)
	record, err := shed.Encode(shed.Record{Version: shed.Version, Round: 1, Member: CommitteeAgent(1), Revision: shed.Pin{Spec: 1, Plan: 1}})
	fixturekit.Must(t, err)
	f.put(shed.DocumentID(1, CommitteeAgent(1)), shed.Path(1, CommitteeAgent(1)), string(record), "", 1)
	constraint := "Binding constraint: retain validation."
	f.put("spec", "spec.md", strings.Repeat("proposal evidence ", 400)+"\n```\n"+constraint+"\n```", "", 2)
	f.put("plan", "plan.json", "The current plan preserves validation.", "", 2)
	sections, err := f.c.TransitionEvidence(context.Background(), f.repo, fixturekit.Stream, true)
	fixturekit.Must(t, err)
	spec, plan, history := false, false, false
	for _, s := range sections {
		switch s.Label {
		case "Proposed routing spec":
			spec = s.Source.ID == "spec" && s.Source.Revision == 2 && strings.Contains(s.Content, constraint) && strings.Contains(s.Content, "```")
		case "Proposed routing plan":
			plan = s.Source.ID == "plan" && s.Source.Revision == 2 && strings.Contains(s.Content, "current plan")
		default:
			if strings.HasPrefix(s.Label, "Dissent history ") {
				history = true
			}
		}
	}
	if !spec || !plan || !history {
		t.Fatalf("current proposal or earlier debate evidence absent: spec=%t plan=%t history=%t", spec, plan, history)
	}
}
