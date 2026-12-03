package intake

import (
	"context"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestAnUnresolvedCharterConflictKeepsRatificationIneligible(t *testing.T) {
	t.Parallel()
	f := newRatificationEvidenceFixture(t)
	f.put(HandedDocument, "handed/stdin", "Keep storage local.", "stdin", 1)
	f.put("spec", "spec.md", "Publish to a server.", "", 1)
	f.put("plan", "plan.json", "Upload files.", "", 1)
	record := shed.Record{Version: 1, Round: 1, Member: "committee", Revision: shed.Pin{Spec: 1, Plan: 1},
		Objections: []shed.Objection{{ID: "committee-r1-1", Kind: shed.CharterConflict, Part: "spec", Citations: []string{"p1:charter#1", "p2:charter#2"}, Argument: "One charter requires local files and the other requires uploads."}}}
	body, err := shed.Encode(record)
	fixturekit.Must(t, err)
	f.put(shed.DocumentID(1, "committee"), shed.Path(1, "committee"), string(body), "", 1)
	state, _, err := f.state(t)
	fixturekit.Must(t, err)
	for _, want := range []string{"charter_conflict", "One charter requires local files", "\"blocking\":true", "Conflicting member charters require the owner."} {
		if !strings.Contains(state, want) {
			t.Fatalf("binding concern lost %q: %s", want, state)
		}
	}
	gates, err := f.c.WorkstreamGates(context.Background(), f.repo, trace.WorkstreamStatus{Workstream: fixturekit.Stream, State: SketchedState})
	fixturekit.Must(t, err)
	for _, g := range gates {
		if g.Kind == jev.KindRatification {
			t.Fatal("unresolved charter conflict became an eligible ratification")
		}
	}
}
