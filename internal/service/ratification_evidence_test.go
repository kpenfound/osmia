package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/charter"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestRatificationBuildsWithAdvisoryOrDismissedDissent(t *testing.T) {
	t.Parallel()
	for _, resolved := range []bool{false, true} {
		name := "advisory engineering disagreement"
		if resolved {
			name = "dismissed charter concern"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &gateJev{confidence: 0.97}
			f := newJevGateFixture(t, p, gateKey(t, true), nil)
			defer f.stop(t)
			f.upstream(t)
			faults := &intakefixture.Faults{}
			kind, citation := shed.Fit, "spec#1"
			if resolved {
				kind, citation = shed.Charter, "charter#1"
			}
			f.member(1, 1, 1, intakefixture.Objects(faults, kind, "spec", citation))
			stream := f.handIn(t, "dissent", fixturekit.HandedDesign)
			f.awaitShed(t, stream, "concluded-1")
			if resolved {
				if len(f.ratifications(t, stream)) != 0 {
					t.Fatal("binding concern was ratified without disposition")
				}
				_, err := f.c.ShedRule(context.Background(), stream, "agent_committee_1-r1-1", "dismiss", "The spec already satisfies the charter rule.")
				fixturekit.Must(t, err)
			} else {
				decisions := shed.ManagerDecisions{Version: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1}, Decisions: []shed.ManagerDecision{
					{Objection: "agent_committee_1-r1-1", Decision: shed.Escalate, Note: "The engineering disagreement remains advisory for ratification."},
				}}
				body, err := shed.EncodeManagerDecisions(decisions)
				fixturekit.Must(t, err)
				fixturekit.Must(t, f.repository().RecordDocuments(context.Background(), []trace.Document{{
					Header: trace.Header{Schema: "osmia.trace.document", Version: 1, ID: shed.ManagerDocumentID(1), Revision: 1,
						Project: f.project, Workstream: stream, At: f.clock.Now(), Actor: managerActor, Cause: "fixture-manager-disposition"},
					Path: shed.ManagerPath(1), Content: string(body),
				}}))
			}
			f.scenario().AwaitFeature(t, stream, BuildingState)
			f.requireJevRatification(t, stream)
			faults.Check(t)
			if len(p.Requests()) != 1 {
				t.Fatalf("requests %d", len(p.Requests()))
			}
			state, _ := p.Requests()[0].State.(string)
			for _, want := range []string{"Legacy intake baseline", fixturekit.HandedDesign, "Current dissent dispositions", "It does not hold.", "Advisory engineering disagreement does not require unanimity."} {
				if !strings.Contains(state, want) {
					t.Fatalf("request lacks %q: %s", want, state)
				}
			}
			if resolved && (!strings.Contains(state, "dismissed") || !strings.Contains(state, "The spec already satisfies the charter rule.")) {
				t.Fatalf("resolution absent: %s", state)
			}
		})
	}
}

func TestRatificationWorkerDefersIntentDeparturesAndHoldsAndRejectsIncompleteEvidence(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"intent departure", "explicit owner hold", "late constraint", "missing pinned plan", "oversize pinned plan"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := &gateJev{confidence: 0.99, pick: func(string, []string) string { return jev.Defer }}
			f := newGateFixture(t, p)
			put := func(id, path, content string) {
				t.Helper()
				fixturekit.Must(t, f.repo.RecordDocuments(ctx, []trace.Document{{
					Header: trace.Header{Schema: "osmia.trace.document", Version: 1, ID: id, Revision: 1, Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.now(), Actor: ownerActor, Cause: "fixture"},
					Path:   path, Content: content,
				}}))
			}
			put(intake.HandedDocument, "handed/stdin", "Owner requires local storage only.")
			put("spec", "spec.md", "Proposal sends data to remote storage.")
			if scenario != "missing pinned plan" {
				text := "Plan sends data to remote storage."
				if scenario == "oversize pinned plan" {
					text = strings.Repeat("x", 70000) + "Owner prohibits remote storage."
				}
				if scenario == "late constraint" {
					text = strings.Repeat("Local export details.\n", 900) + "\n```text\nOwner prohibits remote storage.\n```"
				}
				put("plan", "plan.json", text)
			}
			packet := shed.Present(1, shed.Pin{Spec: 1, Plan: 1}, true, "Debate skipped.", nil)
			body, err := shed.EncodePacket(packet)
			fixturekit.Must(t, err)
			put(shed.PacketDocumentID(1), shed.PacketPath(1), string(body))
			c := intake.New(intake.Dependencies{
				Current: func() *config.Config { return f.s.cfg }, Now: f.now, Jev: f.s.jev,
				LoadCharter: func(context.Context, config.ProjectID) (trace.Document, charter.Charter, error) {
					return trace.Document{Header: trace.Header{ID: "charter", Revision: 1}, Content: "1. Keep storage local."}, charter.Charter{}, nil
				},
				Effective: func() (runtime.State, []runtime.Diagnostic) {
					var state runtime.State
					if scenario == "explicit owner hold" {
						state.Pauses = []runtime.Pause{{Target: runtime.Target{Scope: "factory"}, Mode: "hard", Source: runtime.PauseOwner, Reason: "Wait for my storage review."}}
					}
					return state, nil
				},
			})
			f.current = func(ctx context.Context) ([]intake.Gate, error) {
				return c.WorkstreamGates(ctx, f.repo, trace.WorkstreamStatus{Workstream: fixturekit.Stream, State: SketchedState})
			}
			gates, err := f.current(ctx)
			fixturekit.Must(t, err)
			if len(gates) != 1 || gates[0].Kind != jev.KindRatification {
				t.Fatalf("gates %+v", gates)
			}
			g := gates[0]
			incomplete := strings.Contains(scenario, "pinned plan")
			if incomplete {
				_, _, err := g.State(ctx)
				if !errors.Is(err, decisioncontext.ErrIncomplete) {
					t.Fatalf("evidence error %v", err)
				}
			}
			f.w.handle(ctx, g)
			res, err := f.s.jev.Lookup(f.repo, fixturekit.Stream, g.Kind, g.Key)
			fixturekit.Must(t, err)
			if incomplete {
				if len(p.Requests()) != 0 || res.Recorded {
					t.Fatalf("incomplete request judged: %+v", res)
				}
			} else {
				if len(p.Requests()) != 1 || res.Status != jev.Nonbinding || !res.Deferred {
					t.Fatalf("judgment %+v, requests %d", res, len(p.Requests()))
				}
				state, _ := p.Requests()[0].State.(string)
				for _, want := range []string{"Owner requires local storage only.", "Proposal sends data to remote storage.", "1. Keep storage local."} {
					if !strings.Contains(state, want) {
						t.Fatalf("request lacks %q: %s", want, state)
					}
				}
				if scenario == "explicit owner hold" && !strings.Contains(state, "Wait for my storage review.") {
					t.Fatalf("hold absent: %s", state)
				}
				_, record, found := decisionJudgment(t, f.repo, fixturekit.Stream, g.Kind, g.Key)
				body, err := p.Requests()[0].Body(f.s.jev.Config().Model)
				fixturekit.Must(t, err)
				if !found || record.State != jev.StateAccepted || len(body) > 64*1024 || record.RequestBytes != len(body) || !bytes.Equal(body, record.Request) {
					t.Fatalf("sent request not fully retained: found %v, bytes %d/%d", found, len(body), record.RequestBytes)
				}
				for _, want := range []jev.Source{{Kind: "handed", ID: intake.HandedDocument, Revision: 1}, {Kind: "spec", ID: "spec", Revision: 1}, {Kind: "plan", ID: "plan", Revision: 1}} {
					found := false
					for _, source := range record.Sources {
						found = found || source == want
					}
					if !found {
						t.Fatalf("retained request lacks source %+v: %+v", want, record.Sources)
					}
				}
				if scenario == "late constraint" && !strings.Contains(state, "```text\nOwner prohibits remote storage.\n```") {
					t.Fatal("late fenced constraint missing from judged and retained request")
				}
				f.restart(p)
				f.w.handle(ctx, g)
				if len(p.Requests()) != 1 {
					t.Fatal("recorded deferral rejudged after restart")
				}
			}
			if decision, err := g.Decision(); err != nil || decision.Recorded {
				t.Fatalf("unsafe ratification: %+v %v", decision, err)
			}
		})
	}
}
