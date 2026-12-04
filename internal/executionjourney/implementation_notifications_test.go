package executionjourney

import (
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func assertSettledUnitNotice(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, transition, kind, body string) {
	t.Helper()
	entries, err := repo.Outbox(stream)
	fixturekit.Must(t, err)
	var notices []trace.OutboxEntry
	for _, entry := range entries {
		if entry.TransitionID == transition && entry.Event.Kind == kind {
			notices = append(notices, entry)
		}
	}
	if len(notices) != 1 || notices[0].Event.Body != body || !notices[0].Acknowledged || len(notices[0].History) == 0 || notices[0].History[len(notices[0].History)-1].Kind != "acknowledge" {
		t.Fatalf("routine notice was not durably recorded and settled: %+v", notices)
	}
	deliveries, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	for _, delivery := range deliveries {
		if strings.HasPrefix(delivery.Task.Cause, transition+"/") {
			t.Fatalf("routine progress reserved a manager delivery: %+v", delivery)
		}
	}
}

func assertQuestionManagerActivity(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, log *fixturekit.PromptLog, before []trace.QueuedTurn, decisions ...string) []trace.QueuedTurn {
	t.Helper()
	intakefixture.Soon(t, "question decision turns to complete", func() bool {
		manager, err := repo.ManagerThread(stream)
		fixturekit.Must(t, err)
		if len(manager.Turns) < len(before)+len(decisions) {
			return false
		}
		for _, turn := range manager.Turns[len(before):] {
			if turn.CompletedAt.IsZero() {
				return false
			}
		}
		return true
	})
	manager, err := repo.ManagerThread(stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != len(before)+len(decisions) {
		t.Fatalf("manager queued %d new requests, want only %d question decisions: %+v", len(manager.Turns)-len(before), len(decisions), manager.Turns)
	}
	turns := manager.Turns[len(before):]
	for i, turn := range turns {
		delivery, err := repo.TaskDelivery(turn.Request.Task)
		fixturekit.Must(t, err)
		task := delivery.Task
		if task.Key != trace.QuestionSubject("1") || task.Target.Project != string(repo.Project()) || task.Target.Workstream != string(stream) || task.Decision != decisions[i] || len(task.Evidence) < 2 || turn.CompletedAt.IsZero() || turn.Response == nil || turn.Status() != "idle" {
			t.Fatalf("manager request lacks a completed, evidence-bearing question decision: %+v delivery=%+v", turn, delivery)
		}
		calls := 0
		for _, call := range log.Turns() {
			if call.Profile == trace.Manager && call.Name == turn.Request.TurnID {
				calls++
			}
		}
		if calls != 1 {
			t.Fatalf("question decision %q invoked %d models, want one", task.Decision, calls)
		}
	}
	prior := map[string]bool{}
	for _, turn := range before {
		prior[turn.Request.TurnID] = true
	}
	calls := 0
	for _, call := range log.Turns() {
		if call.Profile == trace.Manager && !prior[call.Name] {
			calls++
		}
	}
	if calls != len(decisions) {
		t.Fatalf("manager made %d new model calls, want only %d question decisions", calls, len(decisions))
	}
	t.Logf("manager activity: %d question requests and model calls; zero additional requests or model calls for routine progress", len(decisions))
	return turns
}
