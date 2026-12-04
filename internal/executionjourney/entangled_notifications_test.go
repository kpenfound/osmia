package executionjourney

import (
	"reflect"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func assertEntangledProgressReceipt(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, reason, body string) (trace.Transition, trace.OutboxEntry) {
	t.Helper()
	id := execution.MasonTransitionID("resume")
	source := intakefixture.TransitionByID(t, repo, stream, id)
	if source.Schema != "osmia.trace.transition" || source.Version != trace.Version || source.Revision != 1 ||
		source.Project != repo.Project() || source.Workstream != stream || source.Unit != "resume" || source.At.IsZero() ||
		source.Actor != intake.MasonActor || source.Cause != trace.UnitSubject("resume")+"-"+intake.UnitReady ||
		source.Subject != trace.UnitSubject("resume") || source.From != intake.UnitReady || source.To != intake.UnitImplementing ||
		source.Reason != reason || source.DecidedBy != trace.DecidedByCode || source.DefaultTo != intake.UnitImplementing || source.Judgment != "" {
		t.Fatalf("implementing source lacks its exact workflow authority: %+v", source)
	}
	transitions, err := trace.Read[trace.Transition](repo, stream)
	fixturekit.Must(t, err)
	count := 0
	for _, tr := range transitions {
		if tr.ID == id {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("implementing transition recorded %d times, want one", count)
	}
	assertSettledUnitNotice(t, repo, stream, id, trace.ProgressKind, body)
	entries, err := repo.Outbox(stream)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if entry.TransitionID != id {
			continue
		}
		if !reflect.DeepEqual(entry.Event, trace.Progress(id, "unit", body)) || !entry.At.Equal(source.At) {
			t.Fatalf("implementing notice lost its exact source or event: %+v", entry)
		}
		acknowledgements := 0
		for _, action := range entry.History {
			if action.Kind == "acknowledge" {
				acknowledgements++
			}
		}
		if acknowledgements != 1 {
			t.Fatalf("implementing notice acknowledged %d times, want one: %+v", acknowledgements, entry)
		}
		return source, entry
	}
	t.Fatal("implementing progress notice is absent")
	return trace.Transition{}, trace.OutboxEntry{}
}

func assertEntangledMasonActivity(t *testing.T, f *journey.ShedFixture, log *fixturekit.PromptLog, stream config.WorkstreamID) trace.Thread {
	t.Helper()
	var mason trace.Thread
	intakefixture.Soon(t, "the existing mason workflow to have a live continuation", func() bool {
		mason = f.Thread(t, stream, intake.MasonAgent("resume"))
		if len(mason.Turns) == 0 {
			return false
		}
		last := mason.Turns[len(mason.Turns)-1]
		_, invoked := log.Turn(last.Request.TurnID)
		return last.Claim != nil && last.CompletedAt.IsZero() && invoked
	})
	for i, turn := range mason.Turns {
		req := turn.Request
		if req.Project != f.Project || req.Workstream != stream || req.Unit != "resume" ||
			req.AgentID != mason.Identity.ID || req.ThreadID != mason.Identity.ThreadID {
			t.Fatalf("model request lacks the original mason target: %+v", req)
		}
		if i == 0 {
			if req.Cause != execution.MasonTransitionID("resume") || req.Actor != intake.MasonActor {
				t.Fatalf("first mason request lacks its original transition: %+v", req)
			}
		} else if prior := mason.Turns[i-1]; prior.Response == nil || req.Cause != prior.Response.ID {
			t.Fatalf("mason continuation lacks its persisted response ancestry: %+v", turn)
		}
	}
	counts := map[string]int{}
	for _, call := range log.Turns() {
		found := false
		for _, turn := range mason.Turns {
			if call.Name == turn.Request.TurnID {
				found = true
				counts[turn.Request.ID]++
			}
		}
		if !found {
			t.Fatalf("model invocation has no supported mason request: %+v", call)
		}
	}
	for _, turn := range mason.Turns {
		if counts[turn.Request.ID] != 1 {
			t.Fatalf("mason request %s invoked %d models, want one", turn.Request.ID, counts[turn.Request.ID])
		}
	}
	t.Logf("authorized mason workflow: %d persisted requests and actual model invocations; zero progress-driven manager activity", len(mason.Turns))
	return mason
}
