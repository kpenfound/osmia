package service

import (
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

func TestComparisonShowsTurnEndCostCoverageAndCurrentHeadEvidence(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	amount := 2.25
	source := state.Provenance{Source: "external CLI", ObservedAt: at}
	observed := state.ExecutionObservation{Conversation: "conversation", Kind: state.TurnEnded, Model: "model-from-observation", Cost: &state.Cost{USD: &amount, Coverage: state.Approximate, Helpers: "helper spend unavailable", Source: source}, Skills: &state.Provenance{Source: "approved acquisition", Revision: "skills-revision", Artifact: "skills-artifact", ObservedAt: at}, StartingCommits: []state.StartingCommit{{Repository: "owner/app", Commit: "actual-start"}}, Source: source}
	view := state.OrderView{Order: state.Order{AcceptedAt: at.Add(-time.Minute)}, Conversation: []state.Entry{{Sequence: 2, Event: state.Event{ID: "turn-end", At: at, Observation: &observed}}}}
	created, merged := at.Add(-20*time.Second), at.Add(time.Hour)
	pr := state.PullRequestFact{Repository: "owner/app", Number: 12, Head: "current-head", Confirmed: true, Association: source, ObservedAt: at, Details: &pulls.PullObservation{CreatedAt: &created, MergedAt: &merged, Additions: new(7), Deletions: new(3), Checks: []pulls.Check{{ID: "stale-ci", Head: "old-head", State: "success", At: at}, {ID: "fresh-ci", Head: "current-head", State: "failure", At: at}}, Comments: []pulls.Comment{{ID: "review", Author: "owner", Kind: "review", Head: "current-head", Text: "Handle empty filters", At: at}}}}
	view.Activity = []state.Entry{{Sequence: 1, Event: state.Event{ID: "start", At: at.Add(-30 * time.Second), Observation: &state.ExecutionObservation{Kind: state.TurnStarted}}}, {Sequence: 3, Event: state.Event{ID: "pr-observation", At: at, Observation: &state.ExecutionObservation{Kind: "pull-request", PullRequest: &pr, Source: source}}}}
	out := kitchenComparisonEvidence(view)
	if out.State != "last observed quiet" {
		t.Fatalf("turn end was ignored: %+v", out)
	}
	fields := map[string]string{}
	for _, evidence := range out.Evidence {
		fields[evidence.Field] += evidence.Value + " " + evidence.Source
	}
	for field, want := range map[string]string{"Queue time": "30s", "Cost and coverage": "helper spend unavailable", "Model": "model-from-observation", "Skills provenance": "skills-revision", "Starting commits": "actual-start", "Diff size": "+7 / -3", "Review changes": "Handle empty filters", "First PR": "owner/app#12", "Merge": "1h1m0s", "First CI": "fresh-ci"} {
		if !strings.Contains(fields[field], want) {
			t.Errorf("%s does not contain %q: %s", field, want, fields[field])
		}
	}
	if strings.Contains(fields["First CI"], "stale-ci") || strings.TrimSpace(fields["Owner waiting"]) != "" {
		t.Fatal("unobserved timing or stale CI was presented as evidence")
	}
	for _, evidence := range out.Evidence {
		if evidence.Field == "Cost and coverage" && (evidence.At == nil || evidence.Source == "") {
			t.Fatal("cost lost source or time")
		}
	}
}

func TestComparisonKeepsMissingCostAndBaseUnavailable(t *testing.T) {
	t.Parallel()
	out := kitchenComparisonEvidence(state.OrderView{})
	for _, evidence := range out.Evidence {
		switch evidence.Field {
		case "Cost and coverage", "Starting commits", "Queue time", "Owner waiting", "First PR", "First CI", "Model", "Skills provenance":
			if evidence.Value != "" || evidence.At != nil {
				t.Fatalf("invented missing evidence: %+v", evidence)
			}
		}
	}
}

func TestComparisonReadsWorkgroupBaseChecksAndReviewWithTheirSources(t *testing.T) {
	t.Parallel()
	f, stream, repository := jevDeliveryFixture(t, &gateJev{confidence: .99}, "")
	defer f.stop(t)
	sealed, _, found, err := seal.Latest(repository, stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("fixture has no ratified base")
	}
	deliveryEvidenceJSON(t, repository, stream, delivery.PublicationDocument, delivery.PublicationPath, delivery.DeliveryPublication{Push: 1, Status: delivery.PublicationOpened, PullRequest: 12, URL: "https://github.com/owner/app/pull/12", PushedAt: fixturekit.DemoStart, Operation: "observed-publication"})
	attempt := f.s.comparedWorkgroupEvidence(state.Comparison{Design: state.DesignPin{Project: repository.Project()}, Workstream: stream, PinnedAt: fixturekit.DemoStart})
	if attempt.Error != "" {
		t.Fatal(attempt.Error)
	}
	fields := map[string]string{}
	for _, evidence := range attempt.Evidence {
		fields[evidence.Field] += evidence.Value
		if evidence.Value != "" && evidence.Source == "" {
			t.Fatalf("evidence has no source: %+v", evidence)
		}
	}
	if !strings.Contains(fields["Starting commits"], sealed.Base.Commit) || !strings.Contains(fields["First CI"], "checks") || fields["Review changes"] == "" || fields["First PR"] == "" {
		t.Fatalf("recorded workgroup evidence missing: %+v", fields)
	}
}

func TestComparisonDiffRequiresBothObservedCounts(t *testing.T) {
	for _, scenario := range []struct {
		name                 string
		additions, deletions *int
		value                string
	}{
		{name: "unavailable"},
		{name: "partial", additions: new(7)},
		{name: "empty", additions: new(0), deletions: new(0), value: "owner/app#7 head head: +0 / -0"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			at := time.Now().UTC()
			pr := state.PullRequestFact{Repository: "owner/app", Number: 7, Head: "head", Confirmed: true, ObservedAt: at,
				Details: &pulls.PullObservation{Additions: scenario.additions, Deletions: scenario.deletions}}
			view := state.OrderView{Activity: []state.Entry{{Event: state.Event{ID: "observed-pr", At: at,
				Observation: &state.ExecutionObservation{Kind: "pull-request", PullRequest: &pr}}}}}
			found := false
			for _, evidence := range kitchenComparisonEvidence(view).Evidence {
				if evidence.Field != "Diff size" {
					continue
				}
				found = true
				if evidence.Value != scenario.value {
					t.Fatalf("diff evidence: %+v", evidence)
				}
				if scenario.value != "" && (evidence.Source == "" || evidence.At == nil) {
					t.Fatal("observed empty diff lost provenance")
				}
			}
			if !found {
				t.Fatal("missing unavailable diff field")
			}
		})
	}
}
