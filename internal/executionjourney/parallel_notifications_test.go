package executionjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

type parallelAdvisoryReceipt struct {
	source trace.Transition
	notice trace.OutboxEntry
	other  config.WorkstreamID
}

func assertParallelAdvisory(t *testing.T, repo *trace.Repository, mine, other config.WorkstreamID, message string) parallelAdvisoryReceipt {
	t.Helper()
	subject := "overlap-" + string(other)
	id := subject + "-1-1"
	source := intakefixture.TransitionByID(t, repo, mine, id)
	mineSeal, document, found, err := seal.Latest(repo, mine)
	fixturekit.Must(t, err)
	if !found || mineSeal.Seal != 1 {
		t.Fatalf("advisory lost its own seal: %+v", mineSeal)
	}
	otherSeal, _, found, err := seal.Latest(repo, other)
	fixturekit.Must(t, err)
	if !found || otherSeal.Seal != 1 {
		t.Fatalf("advisory lost its peer seal: %+v", otherSeal)
	}
	want := trace.Transition{Header: trace.Header{
		Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1,
		Project: repo.Project(), Workstream: mine, At: source.At, Actor: execution.ForemanActor,
		Cause: fmt.Sprintf("%s-%d", seal.DocumentID, document.Revision),
	}, Subject: subject, To: "seals-1-1", Reason: message}
	if source.At.IsZero() || !reflect.DeepEqual(source, want) {
		t.Fatalf("advisory lacks exact foreman/seal authority: %+v, want %+v", source, want)
	}
	state, err := repo.Workflow(mine, subject)
	fixturekit.Must(t, err)
	transitions, err := trace.Read[trace.Transition](repo, mine)
	fixturekit.Must(t, err)
	sources := 0
	for _, tr := range transitions {
		if tr.Subject == subject {
			sources++
		}
	}
	if state.Value != "seals-1-1" || state.Version != 1 || sources != 1 {
		t.Fatalf("advisory repeated its seal-pair observation: state=%+v sources=%d", state, sources)
	}
	routes, err := router.Records(repo, mine)
	fixturekit.Must(t, err)
	for _, route := range routes {
		if route.Subject == subject || route.Cause == id || strings.HasPrefix(route.Cause, id+"/") ||
			route.Task != nil && (route.Task.Cause == id || strings.HasPrefix(route.Task.Cause, id+"/")) {
			t.Fatalf("informational overlap created routing work: %+v", route)
		}
	}
	assertSettledUnitNotice(t, repo, mine, id, service.OverlapKind, message)
	entries, err := repo.Outbox(mine)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if entry.TransitionID != id {
			continue
		}
		event := trace.Event{ID: trace.EventID(id, "advisory"), Kind: service.OverlapKind, Body: message}
		acks := 0
		for _, action := range entry.History {
			if action.Kind == "acknowledge" {
				acks++
			}
		}
		if entry.Event != event || !entry.At.Equal(source.At) || acks != 1 {
			t.Fatalf("advisory event or acknowledgement differs: %+v", entry)
		}
		return parallelAdvisoryReceipt{source, entry, other}
	}
	t.Fatal("advisory notice absent")
	return parallelAdvisoryReceipt{}
}

func assertParallelReceipts(t *testing.T, repo *trace.Repository, receipts map[config.WorkstreamID]parallelAdvisoryReceipt) {
	t.Helper()
	for stream, before := range receipts {
		after := assertParallelAdvisory(t, repo, stream, before.other, before.source.Reason)
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("reconciliation changed or redelivered advisory: before=%+v after=%+v", before, after)
		}
	}
}

type parallelManagerState struct {
	requests   []trace.TurnRequest
	deliveries []trace.TaskDelivery
	judgments  map[string]bool
}

func parallelManagerBaseline(t *testing.T, f *journey.ShedFixture, activity *classificationActivity, streams ...config.WorkstreamID) map[config.WorkstreamID]parallelManagerState {
	t.Helper()
	baseline := map[config.WorkstreamID]parallelManagerState{}
	for _, stream := range streams {
		awaitAcknowledgedNotices(f, t, stream)
		intakefixture.Soon(t, "planning decisions to settle before observing routine overlap", func() bool {
			manager, err := f.Repository().ManagerThread(stream)
			fixturekit.Must(t, err)
			for _, turn := range manager.Turns {
				if turn.CompletedAt.IsZero() {
					return false
				}
			}
			return true
		})
		state := parallelManagerState{judgments: map[string]bool{}}
		manager, err := f.Repository().ManagerThread(stream)
		fixturekit.Must(t, err)
		for _, turn := range manager.Turns {
			delivery, err := f.Repository().TaskDelivery(turn.Request.Task)
			fixturekit.Must(t, err)
			task := delivery.Task
			sourceID, _, _ := strings.Cut(task.Cause, "/")
			source := intakefixture.TransitionByID(t, f.Repository(), stream, sourceID)
			if task.Family != "manager-notification" || task.Decision != "present ratification packet" ||
				!parallelPacketSource(source) ||
				task.Key != source.Subject || len(task.Evidence) < 1 ||
				task.Evidence[0].Ref != source.Subject || task.Evidence[0].Version != source.ID {
				t.Fatalf("planning model lacks its persisted packet decision: task=%+v source=%+v", task, source)
			}
			state.requests = append(state.requests, turn.Request)
		}
		deliveries, err := f.Repository().TaskDeliveries(stream)
		fixturekit.Must(t, err)
		for _, delivery := range deliveries {
			if delivery.Task.Family == "manager-notification" {
				state.deliveries = append(state.deliveries, delivery)
			}
		}
		routes, err := router.Records(f.Repository(), stream)
		fixturekit.Must(t, err)
		for _, route := range routes {
			if route.Judgment != "" {
				state.judgments[route.Judgment] = true
			}
		}
		baseline[stream] = state
	}
	assertParallelQuiet(t, f, activity, baseline)
	return baseline
}

func parallelPacketSource(source trace.Transition) bool {
	switch source.Subject {
	case intake.ShedSubject:
		return strings.HasPrefix(source.To, "concluded-")
	case intake.OwnerSubject:
		return source.To == intake.SkippedValue
	case trace.FeatureSubject:
		return source.To == intake.InShedState && source.Cause == intake.SkipTransition
	}
	return false
}

func assertParallelQuiet(t *testing.T, f *journey.ShedFixture, activity *classificationActivity, baseline map[config.WorkstreamID]parallelManagerState) {
	t.Helper()
	intakefixture.AwaitPasses(t, activity.passed, 3)
	allowed := map[string]string{}
	for stream, before := range baseline {
		awaitAcknowledgedNotices(f, t, stream)
		manager, err := f.Repository().ManagerThread(stream)
		fixturekit.Must(t, err)
		var requests []trace.TurnRequest
		for _, turn := range manager.Turns {
			requests = append(requests, turn.Request)
			allowed[turn.Request.TurnID] = turn.Request.ID
		}
		if !reflect.DeepEqual(requests, before.requests) {
			t.Fatalf("routine overlap enqueued manager work: got=%+v before=%+v", requests, before.requests)
		}
		deliveries, err := f.Repository().TaskDeliveries(stream)
		fixturekit.Must(t, err)
		var notifications []trace.TaskDelivery
		for _, delivery := range deliveries {
			if delivery.Task.Family == "manager-notification" {
				notifications = append(notifications, delivery)
			}
		}
		if !reflect.DeepEqual(notifications, before.deliveries) {
			t.Fatalf("routine overlap reserved manager work: got=%+v before=%+v", notifications, before.deliveries)
		}
	}
	calls := map[string]int{}
	for _, call := range activity.log.Turns() {
		if call.Profile == trace.Manager {
			request, ok := allowed[call.Name]
			if !ok {
				t.Fatalf("manager invoked a model without packet authority: %+v", call)
			}
			calls[request]++
		}
	}
	activity.mu.Lock()
	defer activity.mu.Unlock()
	if len(activity.advice) != len(allowed) || len(calls) != len(allowed) {
		t.Fatalf("manager advice=%v models=%v; want only %d packet decisions", activity.advice, calls, len(allowed))
	}
	for _, request := range allowed {
		if activity.advice[request] != 1 || calls[request] != 1 {
			t.Fatalf("packet decision %s: advice=%d models=%d", request, activity.advice[request], calls[request])
		}
	}
	t.Logf("authorized packet decisions=%d; overlap reservations/enqueues/advice/model calls=0", len(allowed))
}

func assertParallelJudgments(t *testing.T, f *journey.ShedFixture, activity *classificationActivity, provider []systemone.Request, baseline map[config.WorkstreamID]parallelManagerState) {
	t.Helper()
	requests := append(append([]systemone.Request(nil), provider...), activity.routes.Requests()...)
	count := 0
	for stream, before := range baseline {
		docs, err := trace.Read[trace.Document](f.Repository(), stream)
		fixturekit.Must(t, err)
		latest := map[string]jev.Record{}
		for _, doc := range docs {
			if strings.HasPrefix(doc.Path, "judgments/") {
				var record jev.Record
				fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &record))
				latest[doc.ID] = record
			}
		}
		routes, err := router.Records(f.Repository(), stream)
		fixturekit.Must(t, err)
		threads, err := f.Repository().Threads(stream)
		fixturekit.Must(t, err)
		for id, record := range latest {
			authorized := before.judgments[id] || parallelRatificationJudgment(t, f.Repository(), stream, record)
			for _, th := range threads {
				if th.Identity.Role != intake.MasonRole {
					continue
				}
				for _, turn := range th.Turns {
					if record.Task == "mason-classification" && turn.Response != nil && turn.Response.Classification != nil &&
						record.Scope.Turn == turn.Request.TurnID && len(record.Sources) == 1 && record.Sources[0] == (jev.Source{Kind: "turn-request", ID: turn.Request.ID, Revision: turn.Request.Revision}) {
						authorized = true
					}
				}
				for _, route := range routes {
					if record.Task == jev.TransitionTask && route.Judgment == id && classificationWorkflowRoute(route, th, f.S.Cfg.Mason.MaxCleanTurns) {
						authorized = true
					}
				}
			}
			if !authorized {
				t.Fatalf("judgment lacks packet, classification or workflow provenance: id=%s task=%s sources=%+v", id, record.Task, record.Sources)
			}
			matches := 0
			for _, request := range requests {
				body, err := request.Body(record.Model)
				fixturekit.Must(t, err)
				var sent, stored any
				fixturekit.Must(t, json.Unmarshal(body, &sent))
				if len(record.Request) > 0 {
					fixturekit.Must(t, json.Unmarshal(record.Request, &stored))
				}
				if reflect.DeepEqual(sent, stored) {
					matches++
				}
			}
			if matches != record.Requests {
				t.Fatalf("judgment %s recorded %d calls, matched %d", id, record.Requests, matches)
			}
			count += record.Requests
		}
	}
	if count != len(requests) {
		t.Fatalf("provider calls=%d; attributed packet/workflow/classification calls=%d", len(requests), count)
	}
	t.Logf("authorized persisted judgment/provider calls=%d; overlap advice/routing judgments=0", count)
}

func parallelRatificationJudgment(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, record jev.Record) bool {
	t.Helper()
	if record.Task != jev.KindRatification.Task() {
		return false
	}
	packet, doc, found, err := shed.LatestPacket(repo, stream)
	fixturekit.Must(t, err)
	if !found || record.Occurrence == nil {
		return false
	}
	charter, err := repo.Charter(context.Background())
	fixturekit.Must(t, err)
	want := []jev.Source{
		{Kind: "charter", ID: charter.ID, Revision: charter.Revision},
		{Kind: "workstream", ID: string(stream)},
		{Kind: "runtime", ID: "runtime.json"},
		{Kind: "handed", ID: intake.HandedDocument, Revision: 1},
		{Kind: "plan", ID: plan.PlanDocument, Revision: packet.Revision.Plan},
		{Kind: "spec", ID: plan.SpecDocument, Revision: packet.Revision.Spec},
		{Kind: "packet", ID: shed.PacketDocumentID(packet.Round), Revision: doc.Revision},
	}
	return record.Occurrence.Kind == string(jev.KindRatification) &&
		record.Occurrence.Key == jev.RatificationKey(packet.Round, packet.Revision.Spec, packet.Revision.Plan) &&
		reflect.DeepEqual(record.Sources, want)
}

func parallelPendingWork(t *testing.T, f *journey.ShedFixture, streams ...config.WorkstreamID) map[config.WorkstreamID][]trace.Thread {
	t.Helper()
	pending := map[config.WorkstreamID][]trace.Thread{}
	active := 0
	for _, stream := range streams {
		threads, err := f.Repository().Threads(stream)
		fixturekit.Must(t, err)
		for _, th := range threads {
			if th.Identity.Role != intake.MasonRole && th.Identity.Role != intake.ReviewerRole {
				continue
			}
			pending[stream] = append(pending[stream], th)
			for _, turn := range th.Turns {
				if turn.CompletedAt.IsZero() {
					active++
				}
			}
		}
	}
	if active == 0 {
		t.Fatal("restart control has no legitimate active or queued work")
	}
	return pending
}

func assertParallelWorkRetained(t *testing.T, f *journey.ShedFixture, before map[config.WorkstreamID][]trace.Thread) {
	t.Helper()
	for stream, threads := range before {
		for _, th := range threads {
			intakefixture.Soon(t, "original worker requests and interrupted recovery to survive restart", func() bool {
				after := f.Thread(t, stream, th.Identity.ID)
				if len(after.Turns) < len(th.Turns) {
					t.Fatalf("restart lost worker requests: before=%+v after=%+v", th, after)
				}
				for i, original := range th.Turns {
					current := after.Turns[i]
					if !reflect.DeepEqual(original.Request, current.Request) {
						t.Fatalf("restart replaced original request: before=%+v after=%+v", original, current)
					}
					if !original.CompletedAt.IsZero() {
						continue
					}
					if current.CompletedAt.IsZero() {
						if original.Claim != nil && current.Claim == nil {
							return false
						}
						continue
					}
					if current.Status() != "interrupted" || current.Response == nil {
						t.Fatalf("live worker lost its interrupted response: %+v", current)
					}
					descendants := 0
					for _, next := range after.Turns {
						if next.Request.Cause == current.Response.ID {
							if next.Request.Task != original.Request.Task || next.Request.AgentID != original.Request.AgentID {
								t.Fatalf("recovery changed the original task: %+v", next)
							}
							descendants++
						}
					}
					if descendants == 0 {
						return false
					}
					if descendants != 1 {
						t.Fatalf("restart duplicated recovery for %s: %d", current.Request.ID, descendants)
					}
				}
				return true
			})
		}
	}
}
