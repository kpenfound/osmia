package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/charter"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestIntentAmendmentWorkerUsesCompleteEvidenceAndRefusesChangedProposals(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"advisory", "binding charter", "missing intent", "missing proposed plan", "changed proposal", "below threshold"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := &gateJev{confidence: 0.97}
			if scenario == "below threshold" {
				p.confidence = 0.5
			}
			f := newGateFixture(t, p)
			put := func(id, path, content string, revision int) trace.Document {
				t.Helper()
				doc := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: 1, ID: id, Revision: revision,
					Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.now(), Actor: ownerActor, Cause: "fixture"},
					Path: path, Content: content}
				fixturekit.Must(t, f.repo.RecordDocuments(ctx, []trace.Document{doc}))
				return doc
			}
			c := f.s.intake()
			c.Effective = func() (runtime.State, []runtime.Diagnostic) {
				return runtime.State{Pauses: []runtime.Pause{{Target: runtime.Target{Scope: "workstream", Project: f.repo.Project(), Workstream: fixturekit.Stream},
					Source: runtime.PauseOwner, Mode: "hard", Reason: "Wait for my publication review."}}}, nil
			}
			seedGatePrivacyRuling(t, f.repo, fixturekit.Stream)
			c.LoadCharter = func(context.Context, config.ProjectID) (trace.Document, charter.Charter, error) {
				return trace.Document{Header: trace.Header{ID: "charter", Revision: 4}, Content: "1. Preserve private data."}, charter.Charter{}, nil
			}
			if scenario != "missing intent" {
				put(intake.HandedDocument, "handed/stdin", "Original owner intent permits only local storage.", 1)
			}
			put("spec", "spec.md", "Governing local storage.", 1)
			put("plan", "plan.json", "Governing local plan.", 1)
			current := seal.Seal{Version: 1, Seal: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1},
				SpecHash: seal.SpecHash("Governing local storage."), Base: seal.Base{Remote: "origin", Branch: "main", Commit: "base"},
				Branch: "feature", Workspace: "/workspace"}
			body, err := seal.Encode(current)
			fixturekit.Must(t, err)
			put(seal.DocumentID, seal.Path, string(body), 1)
			request := trace.Amendment{Header: trace.Header{Schema: "osmia.trace.amendment", Version: 1, ID: "1", Revision: 1,
				Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.now(), Actor: ownerActor, Cause: "fixture"},
				Requester: trace.Actor{Kind: "agent", ID: "mason"}, Role: "mason", Thread: "mason", Turn: "filing",
				Citations: []string{"spec#1"}, Change: "Permit remote backup.", Reason: "The owner may authorize the change.",
				Seal: 1, SealRevision: 1, SpecHash: current.SpecHash}
			fixturekit.Must(t, f.repo.Append(ctx, request))
			put("amendment_1_spec", "amendments/1/spec.md", "Proposed remote backup.", 1)
			if scenario != "missing proposed plan" {
				put("amendment_1_plan", "amendments/1/plan.json", "Proposed remote backup plan.", 1)
			}
			body, err = json.Marshal(map[string]any{"round": 1, "spec": "Proposed remote backup.", "plan": "Proposed remote backup plan."})
			fixturekit.Must(t, err)
			put("amendment_1_packet", intake.AmendmentPacketPath("1"), string(body), 1)
			kind := shed.Fit
			if scenario == "binding charter" {
				kind = shed.Charter
			}
			record := shed.Record{Version: 1, Round: 1, Member: "committee", Revision: shed.Pin{Spec: 1, Plan: 1},
				Objections: []shed.Objection{{ID: "committee-r1-1", Kind: kind, Part: "plan#backup", Citations: []string{"charter#1"}, Argument: "Consider backup privacy."}}}
			body, err = shed.Encode(record)
			fixturekit.Must(t, err)
			debate := put("amendment_1_round_1_committee", intake.AmendmentRoundPath("1", 1, "committee"), string(body), 1)
			h := trace.Header{Schema: "osmia.trace.transition", Version: 1, ID: "presented", Revision: 1,
				Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.now(), Actor: ownerActor, Cause: "fixture"}
			_, err = f.repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: intake.AmendmentSubject("1"), To: intake.AmendmentPresented, Reason: "Presented amendment."}})
			fixturekit.Must(t, err)
			h.ID = "building"
			_, err = f.repo.SetFeatureState(ctx, h, BuildingState, "Sealed workstream is building.")
			fixturekit.Must(t, err)
			f.current = func(context.Context) ([]intake.Gate, error) {
				g, err := c.AmendmentGateOf(f.repo, fixturekit.Stream, "1", InboxEntry{})
				if err != nil || g == nil {
					return nil, err
				}
				return []intake.Gate{*g}, nil
			}
			g, err := c.AmendmentGateOf(f.repo, fixturekit.Stream, "1", InboxEntry{})
			fixturekit.Must(t, err)
			if scenario == "binding charter" {
				if g != nil {
					t.Fatal("unresolved charter veto became an amendment judgment")
				}
				return
			}
			if g == nil {
				t.Fatal("missing amendment gate")
			}
			incomplete := strings.HasPrefix(scenario, "missing")
			if incomplete {
				state, sources, err := g.State(ctx)
				if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 {
					t.Fatalf("incomplete evidence became request: %q %+v %v", state, sources, err)
				}
			}
			if scenario == "changed proposal" {
				p.wait = func(context.Context, string) error {
					put("amendment_1_plan", "amendments/1/plan.json", "Proposed remote backup plan.", 2)
					return nil
				}
			}
			f.w.handle(ctx, *g)
			res, err := f.s.jev.Lookup(f.repo, fixturekit.Stream, g.Kind, g.Key)
			fixturekit.Must(t, err)
			amendment, found, err := intake.ReadAmendment(f.repo, fixturekit.Stream, "1")
			fixturekit.Must(t, err)
			if !found {
				t.Fatal("missing amendment")
			}
			if incomplete {
				if len(p.Requests()) != 0 || res.Recorded || len(amendment.Decisions) != 0 {
					t.Fatalf("incomplete evidence judged or applied: %+v %+v", res, amendment.Decisions)
				}
				return
			}
			_, judgment, found := decisionJudgment(t, f.repo, fixturekit.Stream, g.Kind, g.Key)
			if !found || judgment.Version != 2 || len(p.Requests()) != 1 {
				t.Fatalf("judgment %+v, requests %d", judgment, len(p.Requests()))
			}
			for _, source := range []jev.Source{{Kind: "plan", ID: "plan", Revision: 1},
				{Kind: "amendment-proposal", ID: "amendment_1_plan", Revision: 1},
				{Kind: "amendment-debate", ID: debate.ID, Revision: debate.Revision}} {
				if !slices.Contains(judgment.Sources, source) {
					t.Fatalf("missing evidence source %+v in %+v", source, judgment.Sources)
				}
			}
			state, _ := p.Requests()[0].State.(string)
			for _, want := range []string{"Original owner intent permits only local storage.", "Governing local plan.", "Proposed remote backup.",
				"Consider backup privacy.", "Keep backup contents private.", "Wait for my publication review.", "Current amendment dissent", "authorizes a change to approved intent"} {
				if !strings.Contains(state, want) {
					t.Fatalf("missing %q in state: %s", want, state)
				}
			}
			switch scenario {
			case "changed proposal":
				if res.Status != jev.Binding || !strings.Contains(res.Refused, "proposal revisions differ") || len(amendment.Decisions) != 0 {
					t.Fatalf("changed proposal applied: %+v %+v", res, amendment.Decisions)
				}
			case "below threshold":
				if res.Status != jev.Nonbinding || len(amendment.Decisions) != 0 {
					t.Fatalf("nonbinding judgment applied: %+v %+v", res, amendment.Decisions)
				}
			default:
				if len(amendment.Decisions) != 1 || amendment.Decisions[0].Decision != intake.AmendmentApprove || amendment.Decisions[0].Plan != 1 || amendment.Decisions[0].Spec != 1 || amendment.Decisions[0].Actor != trace.DecidedByJev {
					t.Fatalf("amendment not applied at judged revisions: %+v", amendment.Decisions)
				}
			}
			f.restart(p)
			g, err = c.AmendmentGateOf(f.repo, fixturekit.Stream, "1", InboxEntry{})
			fixturekit.Must(t, err)
			if g != nil {
				f.w.handle(ctx, *g)
			}
			if len(p.Requests()) != 1 {
				t.Fatal("recorded occurrence rejudged after restart")
			}
		})
	}
}
