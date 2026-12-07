package lifecycle_test

import (
	"context"
	"encoding/json"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestAssemblyWaitResolutionUsesOrdinaryAssembly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo, finals := journey.NewFinalFixtureWith(t, "assembly-wait", "")
	f.S.SetSole(journey.RuntimeFor(repo))
	journey.MergeDirectly(t, f, repo, stream, "resume", map[string]string{"internal/trace/resume.go": "package trace\n"})
	journey.MergeDirectly(t, f, repo, stream, "dedupe", map[string]string{"internal/trace/dedupe.go": "package trace\n"})
	discovery := "discovery-" + strings.Repeat("a", 64)
	record := func(disposition string, revision int) {
		t.Helper()
		data, err := json.Marshal(intake.WorkDiscovery{ID: discovery, Description: "Required supplier artifact", Criterion: "spec#1", Disposition: disposition, Reason: "Owner authorized this disposition", DecidedBy: trace.DecidedByOwner})
		fixturekit.Must(t, err)
		h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: discovery, Revision: revision, Project: repo.Project(), Workstream: stream, At: fixturekit.DemoStart, Actor: trace.Actor{Kind: "owner", ID: "local"}, Cause: "fixture-owner-decision"}
		fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "discoveries/" + discovery + ".json", Content: string(data)}}))
	}
	record("open", 1)
	scope := intakefixture.ClaimManagerTurn(t, repo, repo.Project(), stream, f.S.Now, intakefixture.ManagerTurnInput{Turn: "status", Prompt: "Summarize progress", Cause: "fixture", Token: "status", Directory: "status", Actor: trace.Actor{Kind: "owner", ID: "local"}})
	_, err := repo.SetStatus(ctx, trace.Manager, scope, trace.StatusContent{Goal: "Ship the feature", Note: "Units are running", Agents: []string{"The masons are building"}}, f.S.Now(), func(trace.StatusContent, []string, []trace.OwnerGate) error { return nil })
	fixturekit.Must(t, err)
	manager, err := repo.ManagerThread(stream)
	fixturekit.Must(t, err)
	f.SharedTurns().CompleteClaimedTurn(t, repo, stream, trace.Manager, manager.Turns[len(manager.Turns)-1], nil)

	fixturekit.Must(t, finals.Pass(ctx))
	access := service.InspectForTest(f.S.Core())
	stages, err := access.Stages(f.S.Current(), repo)
	fixturekit.Must(t, err)
	reconcile := func() {
		t.Helper()
		found := false
		for _, hook := range stages.Hooks {
			if hook.Name == "assembly-wait" {
				found = true
				fixturekit.Must(t, hook.Pass(ctx))
			}
		}
		if !found {
			t.Fatal("assembly wait is absent from production schedule")
		}
	}
	reconcile()
	view, api := access.WorkstreamStatus(string(stream))
	if api != nil {
		t.Fatal(api)
	}
	if view.DisplayState != "blocked" || !strings.Contains(view.Wait, discovery) || view.Status == nil || view.Status.Attention == "" || view.Status.Note == "Units are running" || len(view.Status.Agents) != 0 {
		t.Fatalf("blocked API status: %+v", view)
	}
	if refusal := f.S.Lifecycle().Assemblable(repo, stream); refusal == nil {
		t.Fatal("assembly accepted unresolved work")
	}
	record("suggestion", 2)
	reconcile()
	if refusal := f.S.Lifecycle().Assemblable(repo, stream); refusal != nil {
		t.Fatalf("resolved discovery: %+v", refusal)
	}
	fixturekit.Must(t, finals.Pass(ctx))
	state, err := repo.Workflow(stream, trace.FeatureSubject)
	fixturekit.Must(t, err)
	if state.Value != intake.AssembledState {
		t.Fatalf("ordinary assembly: %+v", state)
	}
	view, api = access.WorkstreamStatus(string(stream))
	if api != nil || view.Wait != "" || view.DisplayState != "final review" {
		t.Fatalf("next phase: %+v error=%+v", view, api)
	}
}
