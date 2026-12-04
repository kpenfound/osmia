package executionjourney

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func unitStallTask(repo *trace.Repository) admission.Task {
	return admission.Task{Family: "confirmed-stall", Key: "unit/" + routingUnit,
		Target: admission.Target{Project: string(repo.Project()), Workstream: string(fixturekit.Stream), Unit: routingUnit, Kind: "unit", ID: routingUnit},
		Cause:  string(repo.Project()) + "/" + string(fixturekit.Stream), Decision: "resolve-unexplained-stall",
		Evidence: []admission.Evidence{{Ref: "workflow/" + trace.UnitSubject(routingUnit), Version: execution.UnitChecking + "/1"},
			{Ref: "progress", Version: fixturekit.DemoStart.UTC().Format(time.RFC3339Nano)},
			{Ref: "owner-progress", Version: seal.DocumentID + "/1"}}}
}

type stallActivity struct {
	Routes      []router.Record
	Judgments   int
	Deliveries  []trace.TaskDelivery
	ManagerRuns int
	EventTurns  []trace.TurnRequest
	Advice      []trace.TurnRequest
	Outbox      []trace.OutboxEntry
}

func (j *routingJourney) activityIn(repo *trace.Repository) stallActivity {
	j.t.Helper()
	out := stallActivity{Routes: journey.RouteRecords(j.t, repo, fixturekit.Stream), Judgments: len(j.jev.Requests()), ManagerRuns: len(j.manager.Calls()), Advice: j.advice.all()}
	var err error
	out.Deliveries, err = repo.TaskDeliveries(fixturekit.Stream)
	fixturekit.Must(j.t, err)
	out.Outbox, err = repo.Outbox(fixturekit.Stream)
	fixturekit.Must(j.t, err)
	threads, err := repo.Threads(fixturekit.Stream)
	fixturekit.Must(j.t, err)
	for _, th := range threads {
		for _, q := range th.Turns {
			if q.Request.Actor != events.Actor || th.Identity.Role != trace.Manager {
				j.t.Fatalf("a stall queued an unattributed turn: %+v", q.Request)
			}
			out.EventTurns = append(out.EventTurns, q.Request)
		}
	}
	return out
}

func (j *routingJourney) blocked(what, subject string, actor trace.Actor, cause, reason string) string {
	t := j.t
	t.Helper()
	var found []trace.Transition
	intakefixture.Soon(t, "the blocked "+what+" of "+routingUnit, func() bool {
		transitions, err := trace.Read[trace.Transition](j.repo, fixturekit.Stream)
		fixturekit.Must(t, err)
		found = slices.DeleteFunc(transitions, func(tr trace.Transition) bool { return tr.Subject != subject })
		return len(found) > 0
	})
	tr := found[0]
	if len(found) != 1 || tr.ID != subject+"-1" || tr.From != "" || tr.To != "blocked-1" || tr.Unit != routingUnit || tr.Actor != actor || tr.Cause != cause ||
		tr.Reason != "unit "+routingUnit+" stays "+reason+": candidate diff: invalid recorded commit \"base-commit\"" {
		t.Fatalf("the blocked %s of %s: %+v", what, routingUnit, found)
	}
	return tr.ID
}

func (j *routingJourney) blockedChecks() string {
	j.t.Helper()
	return j.blocked("checks", execution.CheckBlockedSubject(routingUnit), execution.ChecksActor, execution.ReportDocument(routingUnit),
		"checking: its checks failed, and its candidate's evidence cannot be read")
}

func (j *routingJourney) blockedReview() string {
	j.t.Helper()
	return j.blocked("review", execution.ReviewBlockedSubject(routingUnit), trace.Actor{Kind: "service", ID: "reviewer"}, execution.CheckingTransitionID(routingUnit, 1),
		"reviewing: its reviewer bundle cannot be assembled")
}

func (j *routingJourney) blockedDecision(source string) noticeDecision {
	return noticeDecision{source: source, task: j.blockedTask}
}

func (j *routingJourney) blockedTask(e trace.OutboxEntry) admission.Task {
	subject := strings.TrimSuffix(e.TransitionID, "-1")
	return admission.Task{Family: "manager-notification", Key: subject,
		Target: admission.Target{Project: string(j.repo.Project()), Workstream: string(fixturekit.Stream), Kind: "notification", ID: subject},
		Cause:  e.TransitionID + "/" + e.Event.ID, Decision: "resolve blocked unit evidence",
		Evidence: []admission.Evidence{{Ref: subject, Version: e.TransitionID}}}
}

func stallDecision(rec router.Record) noticeDecision {
	return noticeDecision{source: routeTransition(rec), task: func(trace.OutboxEntry) admission.Task { return *rec.Task }}
}

type noticeDecision struct {
	source string
	task   func(trace.OutboxEntry) admission.Task
}

func (j *routingJourney) settleNotices(what string, quiet []string, decisions ...noticeDecision) {
	t := j.t
	t.Helper()
	sources := slices.Clone(quiet)
	for _, d := range decisions {
		sources = append(sources, d.source)
	}
	notices := func() map[string]trace.OutboxEntry {
		outbox, err := j.repo.Outbox(fixturekit.Stream)
		fixturekit.Must(t, err)
		found := map[string]trace.OutboxEntry{}
		for _, e := range outbox {
			if e.Event.Operation == nil && slices.Contains(sources, e.TransitionID) {
				found[e.TransitionID] = e
			}
		}
		return found
	}
	intakefixture.Soon(t, what, func() bool { return len(notices()) == len(sources) })
	before := j.activityIn(j.repo)
	if len(before.EventTurns) != len(j.settled.EventTurns) || before.ManagerRuns != j.settled.ManagerRuns || len(before.Advice) != len(j.settled.Advice) || !reflect.DeepEqual(before.Deliveries, j.settled.Deliveries) ||
		slices.ContainsFunc(decisions, func(d noticeDecision) bool { return notices()[d.source].Acknowledged }) {
		t.Fatalf("%s reached the manager before its event window: %+v", what, before)
	}
	tasks := map[string]admission.Task{}
	for _, d := range decisions {
		tasks[d.source] = d.task(notices()[d.source])
	}
	j.clock.Advance(j.s.Cfg.EventWindow())
	delivered := j.clock.Now()
	intakefixture.Soon(t, "the manager's delivery of "+what, func() bool {
		found := notices()
		return !slices.ContainsFunc(sources, func(id string) bool { return !found[id].Acknowledged })
	})
	intakefixture.Soon(t, "the settled operations of "+what, func() bool {
		outbox, err := j.repo.Outbox(fixturekit.Stream)
		fixturekit.Must(t, err)
		return !slices.ContainsFunc(outbox, func(e trace.OutboxEntry) bool { return e.Event.Operation != nil && !e.Acknowledged })
	})
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	settled := j.activityIn(j.repo)
	if settled.Judgments != before.Judgments || !reflect.DeepEqual(settled.Routes, before.Routes) {
		t.Fatalf("delivering %s: %+v, before %+v", what, settled, before)
	}
	for _, e := range settled.Outbox {
		if e.Event.Operation != nil {
			continue
		}
		if !slices.Contains(sources, e.TransitionID) {
			if !slices.ContainsFunc(j.settled.Outbox, func(settled trace.OutboxEntry) bool { return reflect.DeepEqual(settled, e) }) {
				t.Fatalf("%s came with a notice of another source: %+v", what, e)
			}
			continue
		}
		task, decided := tasks[e.TransitionID]
		claims, acknowledgements := 0, 0
		for _, action := range e.History {
			switch action.Kind {
			case "claim":
				claims++
				if decided != (action.Token == task.Identity()) || slices.ContainsFunc(settled.EventTurns, func(turn trace.TurnRequest) bool {
					return !decided && (turn.TurnID == action.Token || turn.TurnID == events.TurnID(action.Token))
				}) {
					t.Fatalf("%s was claimed for another decision than %+v: %+v", what, task, e)
				}
			case "acknowledge":
				acknowledgements++
			}
		}
		if claims != 1 || acknowledgements != 1 {
			t.Fatalf("%s was claimed %d times and acknowledged %d times: %+v", what, claims, acknowledgements, e)
		}
	}
	j.settled = settled
	for _, d := range decisions {
		j.decisions = append(j.decisions, settledDecision{task: tasks[d.source], cause: d.source, body: notices()[d.source].Event.Body, at: delivered})
	}
	j.assertActivity()
}

func (j *routingJourney) noActivity(when string) {
	j.t.Helper()
	if got := j.activityIn(j.repo); len(got.Routes) != 0 || got.Judgments != 0 || !reflect.DeepEqual(got, j.settled) {
		j.t.Fatalf("%s: %+v, want %+v", when, got, j.settled)
	}
	j.assertActivity()
}

func (j *routingJourney) confirmStall() {
	t := j.t
	t.Helper()
	want := unitStallTask(j.repo)
	scanned := func(at time.Duration, identity string, count int) {
		t.Helper()
		gotAt, complete, gotIdentity, gotCount := j.access().StallObservation(j.repo.Project(), fixturekit.Stream, routingUnit)
		if !complete || !gotAt.Equal(fixturekit.DemoStart.Add(at)) || gotIdentity != identity || gotCount != count {
			t.Fatalf("scan at %s: complete=%v identity=%q confirmations=%d, want %q %d at %s", gotAt, complete, gotIdentity, gotCount, identity, count, at)
		}
	}
	j.stall(40 * time.Minute)
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	scanned(40*time.Minute, "", 0)
	j.noActivity("a unit quiet for 40 minutes")

	j.stall(46 * time.Minute)
	scanned(46*time.Minute, want.Identity(), 1)
	j.noActivity("the first eligible scan")
	var callbacks sync.WaitGroup
	for range 24 {
		callbacks.Go(func() {
			if err := j.access().ObserveStalls(context.Background(), j.repo); err != nil {
				t.Error(err)
			}
		})
	}
	callbacks.Wait()
	for range 3 {
		fixturekit.Must(t, j.access().ObserveStalls(context.Background(), j.repo))
	}
	j.access().ArmStallWatchdog(j.repo.Project())
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	scanned(46*time.Minute, want.Identity(), 1)
	j.noActivity("callbacks at the first scan's time")

	j.stall(47 * time.Minute)
}

func (j *routingJourney) confirmedRoute(what string) router.Record {
	t := j.t
	t.Helper()
	rec := j.awaitRoutes(what, execution.TriggerStalled, trace.UnitSubject(routingUnit), 1)[0]
	want := unitStallTask(j.repo)
	if rec.Task == nil || !reflect.DeepEqual(*rec.Task, want) || rec.Unit != routingUnit || rec.From != execution.UnitChecking || rec.Version != 1 || !strings.Contains(rec.Occurrence, want.Identity()) || rec.Actor != (trace.Actor{Kind: "service", ID: "stall-watchdog"}) || !rec.Raised.Equal(fixturekit.DemoStart.Add(47*time.Minute)) {
		t.Fatalf("the stalled route lost its source: %+v, want task %+v", rec, want)
	}
	if n := len(j.jev.Requests()); n != 1 {
		t.Fatalf("the confirmed stall asked Jev %d times, want 1", n)
	}
	return rec
}

func (j *routingJourney) stalledRoutes(repo *trace.Repository) []router.Record {
	j.t.Helper()
	var out []router.Record
	for _, rec := range journey.RouteRecords(j.t, repo, fixturekit.Stream) {
		if rec.Trigger == execution.TriggerStalled && rec.Subject == trace.UnitSubject(routingUnit) {
			out = append(out, rec)
		}
	}
	return out
}

func routeTransition(rec router.Record) string {
	return "route-" + router.Name(rec.Occurrence) + "-" + rec.State
}

func (j *routingJourney) workstreamRoute() router.Record {
	t := j.t
	t.Helper()
	recs := j.awaitRoutes("the workstream's stalled exit", intake.TriggerStalled, trace.FeatureSubject, 1)
	if rec := recs[0]; len(recs) != 1 || rec.State != router.StateCommitted || rec.Outcome != router.OutcomeFollowed || rec.Target != intake.TargetWait || rec.JevRequested || rec.Judgment != "" ||
		rec.Task == nil || rec.Task.Key != "workstream/"+string(fixturekit.Stream) || rec.Task.Target.Unit != "" || rec.Task.Decision != "resolve-unexplained-stall" {
		t.Fatalf("the workstream's stalled exits %+v", recs)
	}
	return recs[0]
}

func (j *routingJourney) answerAfterWorkstreamRoute(ctx context.Context) error {
	return awaitFixture(ctx, func() (bool, error) {
		recs, err := router.Records(j.repo, fixturekit.Stream)
		return slices.ContainsFunc(recs, func(rec router.Record) bool { return rec.Subject == trace.FeatureSubject && rec.Finished() }), err
	})
}

func (j *routingJourney) awaitHoldNotice(first router.Record) {
	j.t.Helper()
	j.settleNotices("the stall notices", nil, stallDecision(j.workstreamRoute()), stallDecision(first))
	j.assertHeldReceipt(first)
}

func (j *routingJourney) assertHeldReceipt(first router.Record) {
	t, repo := j.t, j.repo
	t.Helper()
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	j.assertActivity()
	if routes := j.stalledRoutes(repo); len(routes) != 1 || !reflect.DeepEqual(routes[0], first) {
		t.Fatalf("the held decision changed: %+v, want %+v", routes, first)
	}
	if hold, stalled := j.holdNotices(), j.stalledNotices(); hold != 1 || stalled != 0 {
		t.Fatalf("the manager got %d notices of the hold and %d of a stall, want 1 and 0", hold, stalled)
	}
	if got := j.activityIn(repo); got.Judgments != 1 || !reflect.DeepEqual(got, j.settled) {
		t.Fatalf("the held decision's activity: %+v, want %+v", got, j.settled)
	}
	transitions, err := trace.Read[trace.Transition](repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	held := 0
	for _, tr := range transitions {
		if tr.ID == routeTransition(first) && tr.Subject == "route-"+router.Name(first.Occurrence) && tr.To == router.StateHeld {
			held++
		}
	}
	if held != 1 {
		t.Fatalf("the hold has %d source transitions", held)
	}
	if state := intakefixture.UnitWorkflow(t, repo, fixturekit.Stream, routingUnit); state.Value != execution.UnitChecking || state.Version != 1 {
		t.Fatalf("a held stall moved the unit: %+v", state)
	}
}

func (j *routingJourney) awaitRecovery(first router.Record) api.InboxEntry {
	t := j.t
	t.Helper()
	var cards []api.InboxEntry
	intakefixture.Soon(t, "the recovery card of the held decision", func() bool {
		cards = j.recoveryCards()
		return len(cards) > 0
	})
	m := cards[0].Recovery
	if len(cards) != 1 || m == nil || m.Occurrence != first.Occurrence || m.Origin != api.RecoveryStall || m.Subject != first.Subject || m.From != first.From || m.Version != first.Version || !cards[0].OpenedAt.Equal(j.clock.Now()) {
		t.Fatalf("the recovery cards %+v do not pin the held decision %+v", cards, first)
	}
	return cards[0]
}

func (j *routingJourney) assertRestartReceipt() {
	t := j.t
	t.Helper()
	before, receipt, cards := j.activityIn(j.repo), j.stallReceipt(j.repo), j.recoveryCards()
	j.assertStallSource(receipt)
	state := intakefixture.UnitWorkflow(t, j.repo, fixturekit.Stream, routingUnit)
	unchanged := func(when string, repo *trace.Repository) {
		t.Helper()
		if got := j.activityIn(repo); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s changed the activity:\n%+v\nwant\n%+v", when, got, before)
		}
		if got := intakefixture.UnitWorkflow(t, repo, fixturekit.Stream, routingUnit); !reflect.DeepEqual(got, state) {
			t.Fatalf("%s moved the unit: %+v, want %+v", when, got, state)
		}
		if got := j.stallReceipt(repo); !reflect.DeepEqual(got, receipt) {
			t.Fatalf("%s changed the stall receipt:\n%+v\nwant\n%+v", when, got, receipt)
		}
	}
	scan := func(when string) {
		t.Helper()
		for range 2 {
			j.clock.Advance(time.Minute)
			j.stall(j.clock.Now().Sub(fixturekit.DemoStart))
			intakefixture.AwaitFurtherPasses(t, j.passes, 2)
			unchanged(when, j.repo)
			j.assertActivity()
			if got := j.recoveryCards(); !reflect.DeepEqual(got, cards) {
				t.Fatalf("%s changed the recovery cards: %+v, want %+v", when, got, cards)
			}
		}
	}
	scan("a complete scan before the restart")
	project := j.s.Current().Project
	j.c.Close()
	fixturekit.Must(t, j.s.Close())
	reopened, err := trace.Open(j.s.Current().Root, project)
	fixturekit.Must(t, err)
	unchanged("reopening the trace", reopened)
	fixturekit.Must(t, reopened.Close())
	j.start(&j.opts)
	scan("a complete scan after the restart")
	j.assertStallSource(j.stallReceipt(j.repo))
}
