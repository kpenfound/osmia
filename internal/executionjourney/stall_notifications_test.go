package executionjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type adviceLog struct {
	mu       sync.Mutex
	requests []trace.TurnRequest
}

func (l *adviceLog) advise(_ context.Context, req trace.TurnRequest, _ coreadapter.Scope) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, req)
	return ""
}

func (l *adviceLog) all() []trace.TurnRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

func recordAdvice(opts *journey.Options) *adviceLog {
	l, threads := &adviceLog{}, opts.Threads
	opts.Threads = func(repo *trace.Repository, cfg *config.Config) (coreadapter.Reconciler, error) {
		bound, err := threads(repo, cfg)
		if err != nil {
			return nil, err
		}
		dispatcher := bound.(thread.Dispatcher)
		dispatcher.Runner.Advise = l.advise
		return dispatcher, nil
	}
	return l
}

type settledDecision struct {
	task  admission.Task
	cause string
	body  string
	at    time.Time
}

func (j *routingJourney) assertActivity() {
	t := j.t
	t.Helper()
	manager, err := j.repo.ManagerThread(fixturekit.Stream)
	fixturekit.Must(t, err)
	deliveries, err := j.repo.TaskDeliveries(fixturekit.Stream)
	fixturekit.Must(t, err)
	calls, advice := j.manager.Calls(), j.advice.all()
	if len(manager.Turns) != len(j.decisions) || len(deliveries) != len(j.decisions) || len(calls) != len(j.decisions) || len(advice) != len(j.decisions) {
		var reserved, queued []string
		for _, delivery := range deliveries {
			reserved = append(reserved, delivery.Task.Key+" "+delivery.Reference.Delivery)
		}
		for _, turn := range manager.Turns {
			queued = append(queued, fmt.Sprintf("%s status=%s attempts=%d admission=%+v", turn.Request.TurnID, turn.Status(), len(turn.Attempts), turn.Admission))
		}
		t.Fatalf("manager reservations=%d enqueues=%d advice=%d models=%d want=%d deliveries=%v turns=%v", len(deliveries), len(manager.Turns), len(advice), len(calls), len(j.decisions), reserved, queued)
	}
	for i, want := range j.decisions {
		turn := manager.Turns[i]
		delivery, err := j.repo.TaskDelivery(turn.Request.Task)
		fixturekit.Must(t, err)
		if !reflect.DeepEqual(delivery.Task, want.task) || delivery.Assessment.Disposition != admission.Actionable || !delivery.Assessment.Complete ||
			turn.Response == nil || turn.CompletedAt.IsZero() || turn.Admission != nil || len(turn.Attempts) != 1 || turn.Request.Cause != want.cause || turn.Request.Actor != events.Actor ||
			turn.Request.TurnID != want.task.Identity() || !turn.Request.At.Equal(want.at) ||
			!strings.Contains(turn.Request.Prompt, "Required decision: "+want.task.Decision+".") || !strings.Contains(turn.Request.Prompt, want.body) ||
			!reflect.DeepEqual(advice[i], turn.Request) || calls[i].Scope.Turn != turn.Request.TurnID || calls[i].Scope.Role != trace.Manager {
			t.Fatalf("manager activity lacks the original decision %+v: turn=%+v delivery=%+v advice=%+v model=%+v", want, turn, delivery, advice[i], calls[i])
		}
	}
}

type stallReceipt struct {
	routes      []router.Record
	transitions []trace.Transition
	documents   []trace.Document
	events      []trace.OutboxEntry
	deliveries  []trace.TaskDelivery
	threads     []trace.Thread
}

func (j *routingJourney) stallReceipt(repo *trace.Repository) stallReceipt {
	t := j.t
	t.Helper()
	var out stallReceipt
	var err error
	intakefixture.Soon(t, "the stall notices to be durably acknowledged", func() bool {
		out.events, err = repo.Outbox(fixturekit.Stream)
		fixturekit.Must(t, err)
		for _, event := range out.events {
			if event.Event.Operation == nil && !event.Acknowledged {
				return false
			}
		}
		return true
	})
	out.routes = journey.RouteRecords(t, repo, fixturekit.Stream)
	out.transitions, err = trace.Read[trace.Transition](repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	out.documents, err = trace.Read[trace.Document](repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	out.deliveries, err = repo.TaskDeliveries(fixturekit.Stream)
	fixturekit.Must(t, err)
	out.threads, err = repo.Threads(fixturekit.Stream)
	fixturekit.Must(t, err)
	return out
}

func (j *routingJourney) assertStallSource(receipt stallReceipt) {
	t := j.t
	t.Helper()
	if len(receipt.routes) != 2 {
		t.Fatalf("confirmed unit and automatic workstream stall routes=%+v", receipt.routes)
	}
	var rec router.Record
	for _, route := range receipt.routes {
		if route.Trigger == execution.TriggerStalled && route.Subject == trace.UnitSubject(routingUnit) {
			rec = route
			continue
		}
		workstream := admission.Task{Family: "confirmed-stall", Key: "workstream/" + string(fixturekit.Stream),
			Target: admission.Target{Project: string(j.repo.Project()), Workstream: string(fixturekit.Stream), Kind: "workstream", ID: string(fixturekit.Stream)},
			Cause:  string(j.repo.Project()) + "/" + string(fixturekit.Stream), Decision: "resolve-unexplained-stall",
			Evidence: []admission.Evidence{{Ref: "workflow/feature", Version: "building/1"}, {Ref: "progress", Version: fixturekit.DemoStart.UTC().Format(time.RFC3339Nano)}, {Ref: "workflow-progress", Version: seal.DocumentID + "/1"}, {Ref: "owner-progress", Version: seal.DocumentID + "/1"}}}
		if route.Task == nil || !reflect.DeepEqual(*route.Task, workstream) || route.Cause != workstream.Identity() || route.HeaderCause != workstream.Identity() ||
			route.Actor != (trace.Actor{Kind: "service", ID: "stall-watchdog"}) || route.Subject != trace.FeatureSubject || route.Trigger != "ws.stalled" ||
			route.State != router.StateCommitted || route.Outcome != router.OutcomeFollowed || route.Target != execution.TargetWait || route.DecidedBy != "code" || route.JevRequested || route.Judgment != "" {
			t.Fatalf("unexpected workstream workflow route: %+v", route)
		}
	}
	want := unitStallTask(j.repo)
	if rec.Task == nil || !reflect.DeepEqual(*rec.Task, want) || rec.Cause != want.Identity() || rec.HeaderCause != trace.UnitSubject(routingUnit)+"-move-1" ||
		rec.Project != string(j.repo.Project()) || rec.Workstream != string(fixturekit.Stream) || rec.Unit != routingUnit || rec.Actor != (trace.Actor{Kind: "service", ID: "stall-watchdog"}) ||
		rec.Subject != trace.UnitSubject(routingUnit) || rec.Trigger != execution.TriggerStalled || rec.From != execution.UnitChecking || rec.Version != 1 || rec.Default != execution.TargetWait ||
		!rec.Raised.Equal(fixturekit.DemoStart.Add(47*time.Minute)) || rec.Judgment == "" || !rec.JevRequested {
		t.Fatalf("stall lost its exact source authority: %+v want task=%+v", rec, want)
	}
	seed := intakefixture.TransitionByID(t, j.repo, fixturekit.Stream, "journey-unit")
	if seed.Actor != (trace.Actor{Kind: "service", ID: "journey-seeder"}) || seed.Cause != "seed" || seed.Unit != routingUnit || seed.Subject != rec.Subject || seed.To != rec.From || !seed.At.Equal(fixturekit.DemoStart) {
		t.Fatalf("original unit source changed: %+v", seed)
	}
	matched, judgments := 0, 0
	for _, document := range receipt.documents {
		if document.ID == trace.UnitSubject(routingUnit)+"-report" {
			var report execution.UnitReport
			fixturekit.Must(t, json.Unmarshal([]byte(document.Content), &report))
			if !reflect.DeepEqual(report, execution.UnitReport{Unit: routingUnit, Turn: "turn-1", Seal: 1, Outcome: "done", Branch: "unit-branch", Base: "base-commit", Candidate: routingCandidate}) || document.Revision != 1 || document.Cause != "seed" || document.Actor != seed.Actor {
				t.Fatalf("original candidate report changed: %+v %+v", document, report)
			}
			matched++
		}
		if !strings.HasPrefix(document.Path, "judgments/") {
			continue
		}
		if document.ID != rec.Judgment {
			t.Fatalf("judgment beyond the one authorized stall route: %+v", document)
		}
		var judgment jev.Record
		fixturekit.Must(t, json.Unmarshal([]byte(document.Content), &judgment))
		if judgment.State == jev.StateStarted {
			continue
		}
		if judgment.Task != jev.TransitionTask || judgment.State != jev.StateAccepted || judgment.Requests != 1 || len(j.jev.Requests()) != 1 ||
			judgment.Occurrence == nil || judgment.Occurrence.Key != rec.Occurrence {
			t.Fatalf("unexpected routing judgment: %+v route=%+v", judgment, rec)
		}
		body, err := j.jev.Requests()[0].Body(judgment.Model)
		fixturekit.Must(t, err)
		var sent, stored any
		fixturekit.Must(t, json.Unmarshal(body, &sent))
		fixturekit.Must(t, json.Unmarshal(judgment.Request, &stored))
		if !reflect.DeepEqual(sent, stored) {
			t.Fatalf("provider request differs from the persisted judgment: sent=%s stored=%s", body, judgment.Request)
		}
		judgments++
	}
	if matched != 1 || judgments != 1 {
		t.Fatalf("source reports=%d accepted routing judgments=%d", matched, judgments)
	}
	state, err := json.Marshal(j.jev.Requests()[0].State)
	fixturekit.Must(t, err)
	var encoded string
	if json.Unmarshal(state, &encoded) == nil {
		state = []byte(encoded)
	}
	var observed struct {
		Trigger, Subject, State string
		Facts                   map[string]any
	}
	fixturekit.Must(t, json.Unmarshal(state, &observed))
	if observed.Trigger != rec.Trigger || observed.Subject != rec.Subject || observed.State != rec.From ||
		observed.Facts["complete_scans"] != float64(2) || observed.Facts["stall_identity"] != want.Identity() ||
		observed.Facts["minutes_quiet"] != float64(47) || observed.Facts["last_progress"] != fixturekit.DemoStart.UTC().Format(time.RFC3339) {
		t.Fatalf("routing request lacks the two-scan source evidence: %s", state)
	}
	notices := 0
	for _, entry := range receipt.events {
		if entry.Event.Kind != trace.NoticeKind {
			continue
		}
		var source trace.Transition
		for _, tr := range receipt.transitions {
			if tr.ID == entry.TransitionID {
				source = tr
			}
		}
		if source.Subject == "factory-policy" && source.ID == "factory-policy-adaptive" && source.Cause == "factory-policy" {
			continue
		}
		if decided := slices.IndexFunc(j.decisions, func(d settledDecision) bool { return d.cause == source.ID && d.task.Family == "manager-notification" }); decided >= 0 {
			if entry.Event.Body != j.decisions[decided].body || source.Unit != routingUnit || !entry.At.Equal(source.At) || !entry.Acknowledged {
				t.Fatalf("blocked evidence notice lost its source: entry=%+v source=%+v", entry, source)
			}
			continue
		}
		workstream := false
		for _, route := range receipt.routes {
			if route.Subject == trace.FeatureSubject && source.Subject == "route-"+router.Name(route.Occurrence) {
				body := fmt.Sprintf("Workstream %s has made no progress for 47 minutes (since %s, an owner action) and nothing explains the quiet: no owner card about it, pause, running or queued turn, operation awaiting reconciliation, dependency or external wait, backoff or existing failure handling. You may finish when the outstanding decision has an outcome. The service reassesses deterministically; another agent turn requires fresh actionable evidence.", fixturekit.Stream, fixturekit.DemoStart.UTC().Format(time.RFC3339))
				if source.ID != source.Subject+"-committed" || source.Cause != route.Task.Identity() || source.Actor != (trace.Actor{Kind: "service", ID: "router"}) || source.Unit != "" ||
					entry.Event != trace.Notice("ws-stalled-1-"+route.Task.Identity(), trace.ManagerKey, body) || !entry.At.Equal(source.At) {
					t.Fatalf("automatic workstream receipt lost its source: entry=%+v source=%+v route=%+v", entry, source, route)
				}
				workstream = true
			}
		}
		id, actor := rec.Transition, rec.Actor
		expected := trace.Notice(id, "unit", fmt.Sprintf("Unit %s: jev moved unit %s from checking to reviewing; its reviewer reviews candidate %s again: %s.", routingUnit, routingUnit, routingCandidate, rec.Note))
		if rec.State == router.StateHeld {
			id = "route-" + router.Name(rec.Occurrence) + "-" + router.StateHeld
			actor = trace.Actor{Kind: "service", ID: "router"}
			expected = trace.Notice(id, trace.ManagerKey, fmt.Sprintf("Jev held %s at %s without moving it (trigger %s): its two orderings of the targets disagreed. Jev's view: %s. Nothing was committed.", rec.Subject, rec.From, rec.Trigger, rec.Reason))
		}
		if !workstream && (source.ID != id || source.Cause != rec.HeaderCause || source.Actor != actor || source.Project != j.repo.Project() || source.Workstream != fixturekit.Stream || source.Unit != routingUnit || !entry.At.Equal(source.At) ||
			entry.Event != expected) {
			t.Fatalf("notice lost exact route/source attribution: entry=%+v source=%+v route=%+v", entry, source, rec)
		}
		acks := 0
		for _, action := range entry.History {
			if action.Kind == "acknowledge" {
				acks++
			}
		}
		if !entry.Acknowledged || acks != 1 {
			t.Fatalf("notice durable acknowledgements=%d: %+v", acks, entry)
		}
		notices++
	}
	if notices != 2 {
		t.Fatalf("stall notice receipts=%d: %+v", notices, receipt.events)
	}
}
