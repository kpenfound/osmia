package intake

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestAmendmentEvidenceUsesTheGoverningAndApplicationRevisions(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"complete", "missing governing plan", "missing proposed plan", "missing filing seal", "stale filing seal", "packet mismatch", "missing intent", "oversize", "late constraint", "plan only", "missing governing spec", "seal moved during collection", "proposal moved during collection"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := newRatificationEvidenceFixture(t)
			if scenario != "missing intent" {
				f.put(HandedDocument, "handed/stdin", "Owner originally requires local storage.", "stdin", 1)
			}
			if scenario != "missing governing spec" {
				f.put("spec", "spec.md", "Sealed local storage.", "", 1)
			}
			if scenario != "missing governing plan" {
				f.put("plan", "plan.json", "Sealed local plan.", "", 1)
			}
			if scenario != "missing governing spec" {
				f.put("spec", "spec.md", "Unsealed unrelated spec draft.", "", 2)
			}
			if scenario != "missing governing plan" {
				f.put("plan", "plan.json", "Unsealed unrelated plan draft.", "", 2)
			}
			current := seal.Seal{Version: 1, Seal: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1},
				SpecHash: seal.SpecHash("Sealed local storage."), Base: seal.Base{Remote: "origin", Branch: "main", Commit: "base"},
				Branch: "feature", Workspace: "/workspace"}
			baseline := current
			if scenario == "stale filing seal" {
				baseline.Seal++
			}
			if scenario != "missing filing seal" {
				body, err := seal.Encode(baseline)
				fixturekit.Must(t, err)
				f.put(seal.DocumentID, seal.Path, string(body), "", 1)
			}
			request := trace.Amendment{Header: trace.Header{Schema: "osmia.trace.amendment", Version: 1, ID: "1", Revision: 1,
				Project: f.repo.Project(), Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: OwnerActor, Cause: "fixture"},
				Requester: trace.Actor{Kind: "agent", ID: "mason"}, Role: "mason", Thread: "mason", Turn: "filing", Citations: []string{"spec#1"},
				Change: "Permit a remote backup.", Reason: "The owner may authorize this intent change.", Seal: 1, SealRevision: 1, SpecHash: current.SpecHash}
			fixturekit.Must(t, f.repo.Append(context.Background(), request))
			proposed := "Proposed remote backup."
			if scenario == "plan only" {
				proposed = "Sealed local storage."
			}
			f.put("amendment_1_spec", "amendments/1/spec.md", proposed, "", 1)
			proposedPlan := "Proposed backup plan."
			if scenario == "oversize" {
				proposedPlan = strings.Repeat("x", 70000) + "Never publish private data."
			} else if scenario == "late constraint" {
				proposedPlan = strings.Repeat("x", 17000) + "Never publish private data."
			}
			if scenario != "missing proposed plan" {
				f.put("amendment_1_plan", "amendments/1/plan.json", proposedPlan, "", 1)
			}
			packetPlan := proposedPlan
			if scenario == "packet mismatch" {
				packetPlan = "A different proposed plan."
			}
			body, err := json.Marshal(amendmentPacket{Round: 1, Spec: proposed, Plan: packetPlan})
			fixturekit.Must(t, err)
			f.put("amendment_1_packet", AmendmentPacketPath("1"), string(body), "", 1)
			c, found, err := ReadAmendment(f.repo, fixturekit.Stream, "1")
			fixturekit.Must(t, err)
			if !found {
				t.Fatal("missing amendment")
			}
			g, err := f.c.amendmentGate(f.repo, fixturekit.Stream, c, current, nil, InboxEntry{})
			fixturekit.Must(t, err)
			if scenario == "plan only" || scenario == "missing governing spec" {
				if g != nil {
					t.Fatalf("ineligible amendment reached judgment: %+v", g)
				}
				return
			}
			if g == nil {
				t.Fatal("missing intent amendment gate")
			}
			if scenario == "seal moved during collection" {
				next := current
				next.Seal++
				body, err := seal.Encode(next)
				fixturekit.Must(t, err)
				f.put(seal.DocumentID, seal.Path, string(body), "", 2)
			}
			if scenario == "proposal moved during collection" {
				f.put("amendment_1_plan", "amendments/1/plan.json", proposedPlan, "", 2)
			}
			state, sources, err := g.State(context.Background())
			if scenario != "complete" && scenario != "late constraint" {
				if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 {
					t.Fatalf("incomplete evidence became request: %q %+v %v", state, sources, err)
				}
				return
			}
			fixturekit.Must(t, err)
			for _, want := range []string{"Owner originally requires local storage.", "Sealed local storage.", "Sealed local plan.", proposed, proposedPlan, "authorizes a change to approved intent", "Applicable project charter", "Explicit owner holds"} {
				if !strings.Contains(state, want) {
					t.Fatalf("missing %q in amendment evidence", want)
				}
			}
			if strings.Contains(state, "Unsealed unrelated") {
				t.Fatal("latest drafts substituted for governing baseline")
			}
			for _, want := range []jev.Source{{Kind: "spec", ID: "spec", Revision: 1}, {Kind: "plan", ID: "plan", Revision: 1},
				{Kind: "seal", ID: seal.DocumentID, Revision: 1}, {Kind: "amendment-proposal", ID: "amendment_1_spec", Revision: 1},
				{Kind: "amendment-proposal", ID: "amendment_1_plan", Revision: 1}, {Kind: "amendment", ID: "1", Revision: 1}} {
				present := false
				for _, source := range sources {
					present = present || source == want
				}
				if !present {
					t.Fatalf("missing source %+v in %+v", want, sources)
				}
			}
		})
	}
}
