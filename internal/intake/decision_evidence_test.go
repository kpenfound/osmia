package intake

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/charter"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/jev/jevfixture"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

type ratificationEvidenceFixture struct {
	c    *Controller
	repo *trace.Repository
	put  func(string, string, string, string, int)
}

func newRatificationEvidenceFixture(t *testing.T) ratificationEvidenceFixture {
	t.Helper()
	cfg, repo, clock := fixturekit.HardPauseRepository(t, 0)
	c := New(Dependencies{
		Current:   func() *config.Config { return cfg },
		Now:       clock.Now,
		Effective: func() (runtime.State, []runtime.Diagnostic) { return runtime.State{}, nil },
		LoadCharter: func(context.Context, config.ProjectID) (trace.Document, charter.Charter, error) {
			return trace.Document{Header: trace.Header{ID: "charter", Revision: 4}, Content: "1. Keep owner constraints."}, charter.Charter{}, nil
		},
	})
	put := func(id, path, content, source string, rev int) {
		t.Helper()
		fixturekit.Must(t, repo.RecordDocuments(context.Background(), []trace.Document{{
			Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: rev,
				Project: repo.Project(), Workstream: fixturekit.Stream, Actor: OwnerActor, At: clock.Now(), Cause: "fixture"},
			Path: path, Content: content, Source: source,
		}}))
	}
	packet := shed.Present(1, shed.Pin{Spec: 1, Plan: 1}, true, "Owner skipped debate.", nil)
	body, err := shed.EncodePacket(packet)
	fixturekit.Must(t, err)
	put(shed.PacketDocumentID(1), shed.PacketPath(1), string(body), "", 1)
	return ratificationEvidenceFixture{c: c, repo: repo, put: put}
}

func (f ratificationEvidenceFixture) state(t *testing.T) (string, []jev.Source, error) {
	t.Helper()
	g, err := f.c.ratificationGate(f.repo, fixturekit.Stream, InboxEntry{Options: []string{"ratify"}})
	fixturekit.Must(t, err)
	if g == nil || g.Key != "ratification:round-1:spec-1:plan-1" {
		t.Fatalf("ratification gate %+v", g)
	}
	return g.State(context.Background())
}

func TestRatificationComparesTheHandedBriefWithExactPinnedProposals(t *testing.T) {
	t.Parallel()
	f := newRatificationEvidenceFixture(t)
	f.put(HandedDocument, DesignBriefPath, "Keep storage local.\n"+DesignTranscriptHeading+"Rejected discussion: publish everything.", "design:session", 1)
	f.put(DesignDraftDocument, DesignDraftPath, "An evolving brief proposes publishing.", "", 1)
	f.put("spec", "spec.md", "Pinned spec keeps storage local.", "", 1)
	f.put("plan", "plan.json", "Pinned plan uses local files.", "", 1)
	f.put("spec", "spec.md", "Latest spec publishes everything.", "", 2)
	f.put("plan", "plan.json", "Latest plan publishes everything.", "", 2)
	state, sources, err := f.state(t)
	fixturekit.Must(t, err)
	for _, want := range []string{"Owner intent baseline", "Keep storage local.", "Attached design transcript", "brief takes precedence", "Pinned spec keeps storage local.", "Pinned plan uses local files.", "Applicable project charter", "Explicit owner holds"} {
		if !strings.Contains(state, want) {
			t.Fatalf("missing %q in state:\n%s", want, state)
		}
	}
	for _, forbidden := range []string{"Latest spec publishes", "Latest plan publishes", "An evolving brief"} {
		if strings.Contains(state, forbidden) {
			t.Fatalf("proposal substituted for recorded intent or pinned revisions: %s", state)
		}
	}
	for _, want := range []jev.Source{{Kind: "handed", ID: HandedDocument, Revision: 1}, {Kind: "spec", ID: "spec", Revision: 1}, {Kind: "plan", ID: "plan", Revision: 1}, {Kind: "charter", ID: "charter", Revision: 4}} {
		found := false
		for _, got := range sources {
			found = found || got == want
		}
		if !found {
			t.Fatalf("missing source %+v in %+v", want, sources)
		}
	}
	if jev.KindRatification.Version() != 2 {
		t.Fatalf("ratification task version %d", jev.KindRatification.Version())
	}
}

func TestRatificationIdentifiesLegacyIntakeAndRequiredEvidenceFailures(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"legacy", "missing plan", "missing intent", "invalid design boundary", "oversize", "late constraint"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := newRatificationEvidenceFixture(t)
			if scenario != "missing intent" {
				path, source := "handed/stdin", "stdin"
				if scenario == "invalid design boundary" {
					path, source = DesignBriefPath, "design:session"
				}
				f.put(HandedDocument, path, "Only local storage.", source, 1)
			}
			f.put("spec", "spec.md", "Only local storage.", "", 1)
			if scenario != "missing plan" {
				body := "Use local files."
				if scenario == "oversize" {
					body = strings.Repeat("x", 70000) + "Owner forbids publication."
				}
				if scenario == "late constraint" {
					body = strings.Repeat("x", 18000) + "Owner forbids publication."
				}
				f.put("plan", "plan.json", body, "", 1)
			}
			state, sources, err := f.state(t)
			if scenario == "legacy" || scenario == "late constraint" {
				fixturekit.Must(t, err)
				if !strings.Contains(state, "Legacy intake baseline") || !strings.Contains(state, "No structured owner-started design brief") {
					t.Fatalf("legacy baseline limitations absent: %s", state)
				}
				if scenario == "late constraint" && !strings.Contains(state, "Owner forbids publication.") {
					t.Fatal("late constraint lost")
				}
				return
			}
			if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 {
				t.Fatalf("incomplete evidence became a request: state %q sources %+v error %v", state, sources, err)
			}
			g, err := f.c.ratificationGate(f.repo, fixturekit.Stream, InboxEntry{Options: []string{"ratify"}})
			fixturekit.Must(t, err)
			f.c.Now = func() time.Time { return g.Reached.Add(GateHold - time.Second) }
			provider := &jevfixture.Transitions{}
			f.c.Jev = jevfixture.TransitionJudge(func() time.Time { return f.c.Now() }, provider)
			if _, open, err := f.c.ratificationEntry(f.repo, fixturekit.Stream); err != nil || open {
				t.Fatalf("pending gate did not retain the bounded hold: open %v error %v", open, err)
			}
			f.c.Now = func() time.Time { return g.Reached.Add(GateHold + time.Second) }
			card, open, err := f.c.ratificationEntry(f.repo, fixturekit.Stream)
			fixturekit.Must(t, err)
			if !open || card.Kind != InboxRatification || card.Jev != nil || len(provider.Requests()) != 0 {
				t.Fatalf("incomplete evidence did not release the ordinary owner card after the bounded hold: %+v, open %v", card, open)
			}
		})
	}
}

func TestRatificationRetainsDissentDispositionsAndResolutionReasons(t *testing.T) {
	t.Parallel()
	f := newRatificationEvidenceFixture(t)
	f.put(HandedDocument, "handed/stdin", "Keep storage local.", "stdin", 1)
	f.put("spec", "spec.md", "Keep storage local.", "", 1)
	f.put("plan", "plan.json", "Local files.", "", 1)
	records := []shed.Record{
		{Version: 1, Round: 1, Member: "committee", Revision: shed.Pin{Spec: 1, Plan: 1},
			Objections: []shed.Objection{{ID: "committee-r1-1", Kind: shed.Fit, Part: "plan", Citations: []string{"spec#1"}, Argument: "Prefer a different library."}, {ID: "committee-r1-2", Kind: shed.Charter, Argument: "Rule requires local storage.", Part: "spec", Citations: []string{"charter#1"}}}},
		{Version: 1, Round: 2, Member: "committee", Revision: shed.Pin{Spec: 2, Plan: 2},
			Concessions: []shed.Concession{{Objection: "committee-r1-1", Reason: "The chosen library supports local files."}},
			Objections:  []shed.Objection{{ID: "committee-r2-1", Kind: shed.Fit, Part: "plan", Citations: []string{"spec#1"}, Argument: "Prefer smaller functions."}}},
	}
	for _, r := range records {
		body, err := shed.Encode(r)
		fixturekit.Must(t, err)
		f.put(shed.DocumentID(r.Round, r.Member), shed.Path(r.Round, r.Member), string(body), "", 1)
	}
	rulings := shed.Rulings{Version: 1, Round: 2, Revision: shed.Pin{Spec: 2, Plan: 2},
		Rulings: []shed.Ruling{{Objection: "committee-r1-2", Disposition: shed.Dismissed, Note: "The spec already requires local storage."}}}
	body, err := shed.EncodeRulings(rulings)
	fixturekit.Must(t, err)
	f.put(shed.RulingsDocumentID(2), shed.RulingsPath(2), string(body), "", 1)
	decisions := shed.ManagerDecisions{Version: 1, Round: 2, Revision: shed.Pin{Spec: 2, Plan: 2}, Decisions: []shed.ManagerDecision{
		{Objection: "committee-r2-1", Decision: shed.Dismiss, Note: "Function size is an engineering choice."},
	}}
	managerBody, err := shed.EncodeManagerDecisions(decisions)
	fixturekit.Must(t, err)
	f.put(shed.ManagerDocumentID(2), shed.ManagerPath(2), string(managerBody), "", 1)
	state, _, err := f.state(t)
	fixturekit.Must(t, err)
	for _, want := range []string{"Function size is an engineering choice.", "The chosen library supports local files.", "dismissed", "The spec already requires local storage.", "Current dissent dispositions", "Prefer smaller functions."} {
		if !strings.Contains(state, want) {
			t.Fatalf("dissent lost %q: %s", want, state)
		}
	}
}

func TestRatificationIncludesEveryCurrentWorkstreamRulingAndApplicableOwnerHold(t *testing.T) {
	t.Parallel()
	f := newRatificationEvidenceFixture(t)
	f.put(HandedDocument, "handed/stdin", "Keep storage local.", "stdin", 1)
	f.put("spec", "spec.md", "Keep storage local.", "", 1)
	f.put("plan", "plan.json", "Local files.", "", 1)
	f.c.Effective = func() (runtime.State, []runtime.Diagnostic) {
		return runtime.State{Pauses: []runtime.Pause{
			{Target: runtime.Target{Scope: "workstream", Project: f.repo.Project(), Workstream: fixturekit.Stream}, Source: runtime.PauseOwner, Mode: "hard", Reason: "Wait for my storage review."},
			{Target: runtime.Target{Scope: "project", Project: "unrelated"}, Source: runtime.PauseOwner, Mode: "hard", Reason: "Unrelated hold."},
		}}, nil
	}
	for i := range 12 {
		id := string(rune('a' + i))
		h := OwnerHeader(id, f.repo.Project(), fixturekit.Stream, "fixture", fixturekit.DemoStart)
		h.Schema = "osmia.trace.question"
		q := trace.Question{Header: h, AskedBy: OwnerActor, Question: "May this publish?"}
		fixturekit.Must(t, f.repo.Append(context.Background(), q))
		h.ID, h.Schema = "ruling-"+id, "osmia.trace.ruling"
		r := trace.Ruling{Header: h, QuestionID: id, QuestionRevision: 1, Decision: trace.DecisionRuling, OwnerResponse: "Ruling " + id + ": keep local."}
		fixturekit.Must(t, f.repo.Append(context.Background(), r))
	}
	state, _, err := f.state(t)
	fixturekit.Must(t, err)
	for i := range 12 {
		want := "Ruling " + string(rune('a'+i)) + ": keep local."
		if !strings.Contains(state, want) {
			t.Fatalf("authority lost %q: %s", want, state)
		}
	}
	for _, want := range []string{"Wait for my storage review.", `"mode":"hard"`, `"source":"owner"`, "This decision does not lift a pause."} {
		if !strings.Contains(state, want) {
			t.Fatalf("authority lost %q: %s", want, state)
		}
	}
	if strings.Contains(state, "Unrelated hold.") {
		t.Fatal("unrelated project hold supplied")
	}
}
