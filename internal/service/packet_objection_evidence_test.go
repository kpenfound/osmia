package service

import (
	"context"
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
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestPacketObjectionsReachJudgmentAndDispositionWithAuthoritativeEvidence(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"escalated charter", "owner objection", "charter conflict", "advisory", "missing plan", "missing packet", "missing conflict charter", "oversize", "below owner threshold", "owner race"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := &gateJev{confidence: 0.97}
			if scenario == "below owner threshold" {
				p.confidence = 0.85
			}
			f := newGateFixture(t, p)
			settings := f.s.jev.Config()
			settings.DecisionThreshold, settings.OwnerThreshold = 0.8, 0.95
			f.s.jev.Config = func() config.Jev { return settings }
			repo, stream := f.repo, fixturekit.Stream
			put := func(id, path, content string) trace.Document {
				t.Helper()
				doc := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: 1, ID: id, Revision: 1,
					Project: repo.Project(), Workstream: stream, At: f.now(), Actor: ownerActor, Cause: "fixture"},
					Path: path, Content: content}
				fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{doc}))
				return doc
			}
			fixturekit.RecordCharter(t, repo, "1. Keep storage durable.")
			c := f.s.intake()
			c.Effective = func() (runtime.State, []runtime.Diagnostic) {
				return runtime.State{Pauses: []runtime.Pause{{Target: runtime.Target{Scope: "workstream", Project: repo.Project(), Workstream: stream},
					Source: runtime.PauseOwner, Mode: "hard", Reason: "Wait for my publication review."}}}, nil
			}
			c.LoadCharter = func(ctx context.Context, _ config.ProjectID) (trace.Document, charter.Charter, error) {
				d, err := repo.Charter(ctx)
				return d, charter.Parse(d.Content), err
			}
			c.ConversationTrace = func(string) (config.ProjectID, config.WorkstreamID, *trace.Repository, *intake.APIError) {
				return repo.Project(), stream, repo, nil
			}
			seedGatePrivacyRuling(t, repo, stream)
			put(intake.HandedDocument, "handed/stdin", "Owner requires durable local storage.")
			put("spec", "spec.md", "The proposal retains durable local storage.")
			if scenario != "missing plan" {
				text := "Pinned plan: use a durable journal, not a remote publication service."
				if scenario == "oversize" {
					text = strings.Repeat("x", 70000) + "Private data must stay local."
				}
				put("plan", "plan.json", text)
			}
			kind, member, wantKind := shed.Charter, "committee", jev.KindEscalatedObjection
			if scenario == "owner objection" || scenario == "below owner threshold" || scenario == "owner race" {
				kind, member, wantKind = shed.Owner, shed.OwnerMember, jev.KindOwnerObjection
			} else if strings.Contains(scenario, "conflict") {
				kind, wantKind = shed.CharterConflict, jev.KindCharterConflict
			} else if scenario == "advisory" {
				kind = shed.Fit
			}
			citations := []string{"charter#1"}
			if kind == shed.CharterConflict {
				projectB := config.ProjectID("p_00000000000000000000000000000022")
				streamB := config.WorkstreamID("w_00000000000000000000000000000022")
				citations = append(citations, string(projectB)+"/charter#1")
				if scenario != "missing conflict charter" {
					cfgB := f.s.cfg.Project
					cfgB.ID = projectB
					b, err := trace.Create(ctx, f.s.cfg.Root, cfgB, f.now(), ownerActor)
					fixturekit.Must(t, err)
					t.Cleanup(func() { b.Close() })
					fixturekit.RecordCharter(t, b, "1. Keep the journal ephemeral.")
					fixturekit.Must(t, b.CreateWorkstream(ctx, streamB, f.now(), ownerActor))
					group, g, err := trace.CreateWorkgroupTrace(ctx, f.s.cfg.Root,
						[]trace.CrossRepoMember{{Workstream: stream, Project: repo}, {Workstream: streamB, Project: b}}, f.now(), ownerActor, "fixture")
					fixturekit.Must(t, err)
					t.Cleanup(func() { group.Close() })
					fixturekit.Must(t, repo.RecordCrossRepoWorkgroup(ctx, stream, g.ID, f.now(), ownerActor, "fixture"))
					fixturekit.Must(t, b.RecordCrossRepoWorkgroup(ctx, streamB, g.ID, f.now(), ownerActor, "fixture"))
				}
			}
			objection := shed.Objection{ID: shed.ObjectionID(1, member, 1), Kind: kind, Part: "plan#upload",
				Citations: citations, Argument: "The journal design needs a disposition."}
			record := shed.Record{Version: 1, Round: 1, Member: member, Revision: shed.Pin{Spec: 1, Plan: 1}, Objections: []shed.Objection{objection}}
			body, err := shed.Encode(record)
			fixturekit.Must(t, err)
			contribution := put(shed.DocumentID(1, member), shed.Path(1, member), string(body))
			advisory := shed.Record{Version: 1, Round: 1, Member: "advisor", Revision: shed.Pin{Spec: 1, Plan: 1},
				Objections: []shed.Objection{{ID: "advisor-r1-1", Kind: shed.Fit, Part: "plan#upload", Citations: []string{"spec#1"}, Argument: "Prefer a different library."}}}
			body, err = shed.Encode(advisory)
			fixturekit.Must(t, err)
			put(shed.DocumentID(1, "advisor"), shed.Path(1, "advisor"), string(body))
			decisions := shed.ManagerDecisions{Version: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1},
				Decisions: []shed.ManagerDecision{{Objection: objection.ID, Decision: shed.Escalate, Note: "Owner should consider the journal constraint."},
					{Objection: "advisor-r1-1", Decision: shed.Dismiss, Note: "Library choice is engineering discretion."}}}
			body, err = shed.EncodeManagerDecisions(decisions)
			fixturekit.Must(t, err)
			manager := put(shed.ManagerDocumentID(1), shed.ManagerPath(1), string(body))
			if scenario != "missing packet" {
				packet := shed.Present(1, shed.Pin{Spec: 1, Plan: 1}, false, "Debate complete.", nil)
				body, err = shed.EncodePacket(packet)
				fixturekit.Must(t, err)
				put(shed.PacketDocumentID(1), shed.PacketPath(1), string(body))
			}
			h := trace.Header{Schema: "osmia.trace.transition", Version: 1, ID: "in-shed", Revision: 1,
				Project: repo.Project(), Workstream: stream, At: f.now(), Actor: ownerActor, Cause: "fixture"}
			_, err = repo.SetFeatureState(ctx, h, InShedState, "Ready for disposition.")
			fixturekit.Must(t, err)
			h.ID = "concluded"
			_, err = repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: intake.ShedSubject, To: "concluded-1", Reason: "Debate complete."}})
			fixturekit.Must(t, err)
			f.current = func(ctx context.Context) ([]intake.Gate, error) {
				return c.WorkstreamGates(ctx, repo, trace.WorkstreamStatus{Workstream: stream, State: InShedState})
			}
			gates, err := f.current(ctx)
			fixturekit.Must(t, err)
			if scenario == "missing packet" {
				if len(gates) != 0 || len(p.Requests()) != 0 {
					t.Fatal("missing packet reached judgment")
				}
				return
			}
			if scenario == "advisory" {
				for _, g := range gates {
					if g.Kind != jev.KindRatification {
						t.Fatalf("advisory engineering disagreement became binding: %+v", gates)
					}
				}
				if len(p.Requests()) != 0 {
					t.Fatal("advisory objection was judged as binding")
				}
				return
			}
			if len(gates) != 1 || gates[0].Kind != wantKind {
				t.Fatalf("objection gates %+v", gates)
			}
			g := gates[0]
			incomplete := strings.HasPrefix(scenario, "missing") || scenario == "oversize"
			if incomplete {
				state, sources, err := g.State(ctx)
				if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 {
					t.Fatalf("incomplete objection evidence became request: %q %+v %v", state, sources, err)
				}
			}
			if scenario == "owner race" {
				p.wait = func(context.Context, string) error {
					_, api := c.ShedRule(ctx, string(stream), intake.ShedRuleRequest{Objection: objection.ID, Disposition: "sustain", Note: "Keep my objection binding."})
					if api != nil {
						t.Fatal(api)
					}
					return nil
				}
			}
			f.w.handle(ctx, g)
			res, err := f.s.jev.Lookup(repo, stream, g.Kind, g.Key)
			fixturekit.Must(t, err)
			if incomplete {
				if len(p.Requests()) != 0 || res.Recorded {
					t.Fatalf("incomplete evidence was judged: %+v", res)
				}
				return
			}
			id, judgment, found := decisionJudgment(t, repo, stream, g.Kind, g.Key)
			if !found || len(p.Requests()) != 1 || judgment.Version != 2 {
				t.Fatalf("judgment %s %+v, requests %d", id, judgment, len(p.Requests()))
			}
			wantThreshold := 0.8
			if wantKind.Owner() {
				wantThreshold = 0.95
			}
			if res.Threshold != wantThreshold {
				t.Fatalf("threshold %v, want %v", res.Threshold, wantThreshold)
			}
			for _, source := range []jev.Source{{Kind: "dissent-record", ID: contribution.ID, Revision: contribution.Revision},
				{Kind: "dissent-record", ID: manager.ID, Revision: manager.Revision}, {Kind: "plan", ID: "plan", Revision: 1}} {
				if !slices.Contains(judgment.Sources, source) {
					t.Fatalf("missing source %+v in %+v", source, judgment.Sources)
				}
			}
			state, _ := p.Requests()[0].State.(string)
			for _, want := range []string{"Owner requires durable local storage.", "Pinned plan:", "Wait for my publication review.", "Keep backup contents private.",
				"Library choice is engineering discretion.", "dismissed", "Current selected objection", "Advisory engineering disagreement does not require unanimity."} {
				if !strings.Contains(state, want) {
					t.Fatalf("missing %q in request: %s", want, state)
				}
			}
			if kind == shed.CharterConflict && (!strings.Contains(state, "Keep the journal ephemeral.") || !strings.Contains(state, "Keep storage durable.")) {
				t.Fatalf("conflicting charter text missing: %s", state)
			}
			entries, err := intake.Dissent(repo, stream)
			fixturekit.Must(t, err)
			i := slices.IndexFunc(entries, func(e shed.Entry) bool { return e.ID == objection.ID })
			if i < 0 {
				t.Fatal("disposition missing")
			}
			if scenario == "below owner threshold" {
				if res.Status != jev.Nonbinding || entries[i].Disposition != "" || !entries[i].Blocking {
					t.Fatalf("nonbinding result applied: %+v %+v", res, entries[i])
				}
			} else if scenario == "owner race" {
				if entries[i].Disposition != shed.Sustained || entries[i].Note != "Keep my objection binding." {
					t.Fatalf("owner ruling overwritten: %+v", entries[i])
				}
			} else if entries[i].Disposition != shed.Dismissed || entries[i].Blocking || !strings.Contains(entries[i].Note, id) {
				t.Fatalf("binding result not applied: %+v %+v", res, entries[i])
			}
			f.restart(p)
			f.w.handle(ctx, g)
			if len(p.Requests()) != 1 {
				t.Fatal("occurrence rejudged after restart")
			}
		})
	}
}

func seedGatePrivacyRuling(t *testing.T, repository *trace.Repository, stream config.WorkstreamID) {
	t.Helper()
	h := intake.OwnerHeader("privacy", repository.Project(), stream, "fixture", fixturekit.DemoStart)
	h.Schema = "osmia.trace.question"
	fixturekit.Must(t, repository.Append(context.Background(), trace.Question{Header: h, AskedBy: ownerActor, Question: "May the backup publish private data?"}))
	h.ID, h.Schema = "privacy-ruling", "osmia.trace.ruling"
	fixturekit.Must(t, repository.Append(context.Background(), trace.Ruling{Header: h, QuestionID: "privacy", QuestionRevision: 1,
		Decision: trace.DecisionRuling, OwnerResponse: "Keep backup contents private."}))
}
