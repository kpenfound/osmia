package executionjourney

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func routeAssumption(t *testing.T, d *draftFixture, text string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"version": 1, "assumptions": []trace.Assumption{{ID: "publication", Text: text}}})
	fixturekit.Must(t, err)
	fixturekit.Must(t, d.repository.RecordDocuments(context.Background(), []trace.Document{{
		Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: trace.AssumptionsDocument, Revision: 1,
			Project: d.repository.Project(), Workstream: d.stream, At: fixturekit.DemoStart, Actor: trace.Actor{Kind: "agent", ID: "manager"}, Cause: "fixture"},
		Path: trace.AssumptionsPath, Content: string(body),
	}}))
}

func TestDeliveryRouteRefusesAChangedPublicationProposalAfterRestart(t *testing.T) {
	t.Parallel()
	for _, pick := range []string{"land", "pull-request"} {
		t.Run(pick, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d := newLandJourney(t)
			provider := picks(pick, 0.99)
			j := d.withRouteJev(provider)
			g := d.routeGate(t)
			state, sources, err := g.State(ctx)
			fixturekit.Must(t, err)
			p := d.present(t)
			description, err := json.Marshal(p.Draft)
			fixturekit.Must(t, err)
			push := d.pushes(t)[0]
			if !strings.Contains(state, string(description)) || !strings.Contains(state, push.Commit) || !strings.Contains(state, push.Reviewed) {
				t.Fatal("judgment lacks the exact proposal and reviewed/pushed commits")
			}
			res := j.Decide(ctx, d.repository, jev.DecisionRequest{Scope: coreadapter.Scope{Project: string(g.Project), Workstream: string(g.Stream)},
				Kind: g.Kind, Occurrence: g.Key, State: state, Sources: sources, Options: g.Options})
			if res.Status != jev.Binding {
				t.Fatalf("judgment %+v", res)
			}
			base := d.upstreamRev(t, "refs/heads/main")
			routeAssumption(t, d, "Before publication, the owner must approve the deployment window.")
			d.runGate(t, routeJudge(provider))
			recorded := d.routeResult(t)
			if !strings.Contains(recorded.Refused, "publication proposal changed") || d.upstreamRev(t, "refs/heads/main") != base || d.approvals(t) != 0 || fixturekitLandings(t, d) != 0 {
				t.Fatalf("changed proposal applied: %+v", recorded)
			}
			d.runGate(t, routeJudge(provider))
			if d.routeRequests(provider) != 1 {
				t.Fatal("a changed proposal silently rejudged the existing occurrence")
			}
		})
	}
}

func TestDeliveryRouteKeepsLateReviewFindingsOrWithholdsTheRequest(t *testing.T) {
	t.Parallel()
	for _, oversized := range []bool{false, true} {
		name, size := "whole review", 14000
		if oversized {
			name, size = "oversize review", 70000
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d := newLandJourney(t)
			docs := intakefixture.StreamDocuments(t, d.repository, d.stream, delivery.FinalReportDocument)
			doc := docs[len(docs)-1]
			var report delivery.FinalReport
			fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &report))
			report.Summary = strings.Repeat("r", size)
			finding := "The deployment owner should inspect the migration before release."
			report.Findings = append(report.Findings, delivery.FinalFinding{Severity: "advisory", Finding: finding})
			body, err := json.Marshal(report)
			fixturekit.Must(t, err)
			doc.Revision++
			doc.Content = string(body)
			fixturekit.Must(t, d.repository.RecordDocuments(ctx, []trace.Document{doc}))
			provider := picks(jev.Defer, 0.99)
			d.withRouteJev(provider)
			g := d.routeGate(t)
			if g == nil {
				t.Fatal("advisory findings made a clean delivery ineligible")
			}
			state, sources, err := g.State(ctx)
			if oversized {
				if !errors.Is(err, decisioncontext.ErrIncomplete) || state != "" || len(sources) != 0 || len(provider.Decisions()) != 0 {
					t.Fatalf("incomplete review became a request: %v", err)
				}
				return
			}
			fixturekit.Must(t, err)
			if !strings.Contains(state, finding) {
				t.Fatal("late review finding was lost")
			}
			found := false
			for _, source := range sources {
				if source.Kind == "final-review" && source.ID == delivery.FinalReportDocument && source.Revision == doc.Revision {
					found = true
				}
			}
			if !found {
				t.Fatalf("wrong final review provenance: %+v", sources)
			}
			d.runGate(t, d.f.S.Jev)
			res := d.routeResult(t)
			if !res.Deferred || d.approvals(t) != 0 || d.routeRequests(provider) != 1 {
				t.Fatalf("deferral did not preserve owner handling: %+v", res)
			}
		})
	}
}
