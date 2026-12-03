package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func deliveryEvidenceDocument(t *testing.T, repository *trace.Repository, stream config.WorkstreamID, id, path, content string) {
	t.Helper()
	docs, err := trace.Read[trace.Document](repository, stream)
	fixturekit.Must(t, err)
	revision := 1
	for _, d := range docs {
		if d.ID == id && d.Revision >= revision {
			revision = d.Revision + 1
		}
	}
	fixturekit.Must(t, repository.RecordDocuments(context.Background(), []trace.Document{{
		Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision,
			Project: repository.Project(), Workstream: stream, At: fixturekit.DemoStart, Actor: ownerActor, Cause: "fixture-evidence"},
		Path: path, Content: content,
	}}))
}

func deliveryEvidenceJSON(t *testing.T, repository *trace.Repository, stream config.WorkstreamID, id, path string, value any) {
	t.Helper()
	body, err := json.Marshal(value)
	fixturekit.Must(t, err)
	deliveryEvidenceDocument(t, repository, stream, id, path, string(body))
}

func deliveryAssumption(t *testing.T, repository *trace.Repository, stream config.WorkstreamID, text string) {
	t.Helper()
	deliveryEvidenceJSON(t, repository, stream, trace.AssumptionsDocument, trace.AssumptionsPath, map[string]any{
		"version": 1, "assumptions": []trace.Assumption{{ID: "publication", Text: text}},
	})
}

func TestDeliveryApprovalRetainsTheWholeProposalAndItsSources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	provider := &gateJev{confidence: 0.98}
	f, stream, repository := jevDeliveryFixture(t, provider, "")
	defer f.stop(t)
	late := "The owner must arrange the data migration before release."
	deliveryAssumption(t, repository, stream, strings.Repeat("publication detail ", 600)+late)
	p, api := f.s.delivery().PresentDelivery(ctx, repository.Project(), stream, repository)
	if api != nil {
		t.Fatal(api)
	}
	_, g := deliveryGateOf(t, f.s, repository, stream)
	state, sources, err := g.State(ctx)
	fixturekit.Must(t, err)
	description, err := json.Marshal(p.Draft)
	fixturekit.Must(t, err)
	if len(p.Draft) <= 8<<10 || !strings.Contains(state, string(description)) || !strings.Contains(state, late) {
		t.Fatal("the exact long publication proposal was not supplied")
	}
	for _, source := range []jev.Source{
		{Kind: "handed", ID: intake.HandedDocument, Revision: 1},
		{Kind: "final-review", ID: delivery.FinalReportDocument, Revision: p.ReviewRevision},
		{Kind: "final-checks", ID: delivery.FinalChecksDocument(p.Report.Review), Revision: 1},
		{Kind: "spec", ID: "spec", Revision: p.Report.Spec},
	} {
		found := false
		for _, actual := range sources {
			if actual == source {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing supplied source %+v: %+v", source, sources)
		}
	}
	w := newGateWorker(f.s, &activeProject{id: repository.Project(), repository: repository})
	w.handle(ctx, *g)
	_, _, approval, err := delivery.DeliveryDocuments(repository, stream)
	fixturekit.Must(t, err)
	if approval == nil || approval.Description != p.Draft || approval.Title != p.Title || approval.DraftHash != p.DraftHash {
		t.Fatalf("applied proposal differs from judgment: %+v", approval)
	}
	_, record, ok := decisionJudgment(t, repository, stream, g.Kind, g.Key)
	if !ok || record.Version != 3 || len(record.Request) != record.RequestBytes || record.RequestBytes > 64<<10 {
		t.Fatalf("request was not fully retained: %+v", record)
	}
	w.handle(ctx, *g)
	if len(provider.Requests()) != 1 {
		t.Fatal("the occurrence was judged again")
	}
}

func TestDeliveryApprovalIncompleteEvidenceLeavesTheOwnerCard(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing intent and checks", "stale checks", "unreadable checks", "oversize proposal", "oversize final finding"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			provider := &gateJev{confidence: 0.99}
			var f *shedFixture
			var stream config.WorkstreamID
			var repository *trace.Repository
			if scenario == "missing intent and checks" {
				f, stream, repository, _ = deliveryFixture(t)
			} else {
				f, stream, repository = jevDeliveryFixture(t, provider, "")
			}
			defer f.stop(t)
			if scenario == "oversize proposal" {
				deliveryAssumption(t, repository, stream, strings.Repeat("detail ", 12000)+"Do not publish without owner review.")
			}
			p, api := f.s.delivery().PresentDelivery(ctx, repository.Project(), stream, repository)
			if api != nil {
				t.Fatal(api)
			}
			if scenario == "oversize final finding" {
				p.Report.Summary = strings.Repeat("review detail ", 6000)
				p.Report.Findings = []delivery.FinalFinding{{Severity: "advisory", Finding: "Owner must review the migration before publishing."}}
				deliveryEvidenceJSON(t, repository, stream, delivery.FinalReportDocument, delivery.FinalReportPath, p.Report)
			}
			_, g := deliveryGateOf(t, f.s, repository, stream)
			if scenario == "stale checks" {
				deliveryEvidenceJSON(t, repository, stream, delivery.FinalChecksDocument(p.Report.Review), delivery.FinalChecksPath(p.Report.Review),
					delivery.FinalCheckRun{Review: p.Report.Review, Commit: "another-commit", Status: "passed"})
			}
			if scenario == "unreadable checks" {
				deliveryEvidenceDocument(t, repository, stream, delivery.FinalChecksDocument(p.Report.Review), delivery.FinalChecksPath(p.Report.Review), "unreadable check record")
			}
			state, sources, err := g.State(ctx)
			if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 {
				t.Fatalf("incomplete evidence became a request: %q %+v %v", state, sources, err)
			}
			w := newGateWorker(f.s, &activeProject{id: repository.Project(), repository: repository})
			w.handle(ctx, *g)
			if len(provider.Requests()) != 0 {
				t.Fatal("incomplete evidence reached the provider")
			}
			if _, _, approval, err := delivery.DeliveryDocuments(repository, stream); err != nil || approval != nil {
				t.Fatalf("incomplete evidence approved: %+v %v", approval, err)
			}
			if scenario == "unreadable checks" {
				if _, api := f.s.delivery().PresentDelivery(ctx, repository.Project(), stream, repository); api == nil || api.Code != Internal || api.Message != "cannot read check result" {
					t.Fatalf("unreadable evidence did not report its blocker: %+v", api)
				}
				return
			}
			if _, open, err := f.s.deliveryEntry(ctx, repository, stream); err != nil || !open {
				t.Fatalf("owner card was lost: %v %v", open, err)
			}
		})
	}
}

func TestDeliveryApprovalRefusesAProposalChangedWhileJudging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	provider := &gateJev{confidence: 0.99}
	f, stream, repository := jevDeliveryFixture(t, provider, "")
	defer f.stop(t)
	_, g := deliveryGateOf(t, f.s, repository, stream)
	provider.wait = func(context.Context, string) error {
		deliveryAssumption(t, repository, stream, "The owner requires a deployment review.")
		return nil
	}
	w := newGateWorker(f.s, &activeProject{id: repository.Project(), repository: repository})
	w.handle(ctx, *g)
	result, err := jev.Recorded(repository, stream, g.Kind, g.Key)
	fixturekit.Must(t, err)
	if result.Status != jev.Binding || !strings.Contains(result.Refused, "description changed") {
		t.Fatalf("changed publication proposal was not refused: %+v", result)
	}
	if _, _, approval, err := delivery.DeliveryDocuments(repository, stream); err != nil || approval != nil {
		t.Fatalf("changed proposal approved: %+v %v", approval, err)
	}
	w.handle(ctx, *g)
	if len(provider.Requests()) != 1 {
		t.Fatal("a refused occurrence was judged again")
	}
}

func TestDeliveryEvidenceRetainsOwnerRulingsAndHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repository := jevDeliveryFixture(t, &gateJev{confidence: 0.99}, "")
	defer f.stop(t)
	_, g := deliveryGateOf(t, f.s, repository, stream)
	h := intake.OwnerHeader("publication-question", repository.Project(), stream, "fixture", f.clock.Now())
	h.Schema = "osmia.trace.question"
	fixturekit.Must(t, repository.Append(ctx, trace.Question{Header: h, AskedBy: ownerActor, Question: "May this be published?"}))
	h.ID, h.Schema = "publication-ruling", "osmia.trace.ruling"
	constraint := "Publication requires my migration signoff."
	fixturekit.Must(t, repository.Append(ctx, trace.Ruling{Header: h, QuestionID: "publication-question", QuestionRevision: 1,
		Decision: trace.DecisionRuling, OwnerResponse: strings.Repeat("ruling context ", 700) + constraint}))
	openRuntime(t, f, stream)
	fixturekit.Must(t, f.s.store.SetPause(runtime.Pause{Target: runtime.Target{Scope: "workstream", Project: repository.Project(), Workstream: stream},
		Mode: "hard", Source: runtime.PauseOwner, Reason: "Wait for my publication review.", SetAt: f.clock.Now()}))
	state, sources, err := g.State(ctx)
	fixturekit.Must(t, err)
	for _, want := range []string{constraint, "Wait for my publication review.", "This decision does not lift a pause.", "Applicable project charter", "Explicit owner holds"} {
		if !strings.Contains(state, want) {
			t.Fatalf("required authority lost %q", want)
		}
	}
	for _, source := range sources {
		if source.Kind == "ruling" && source.ID == h.ID && source.Revision == h.Revision {
			return
		}
	}
	t.Fatalf("ruling provenance missing: %+v", sources)
}
