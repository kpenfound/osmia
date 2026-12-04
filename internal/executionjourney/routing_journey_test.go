package executionjourney

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/cli"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/jev/jevfixture"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	routingUnit      = "u1"
	routingCandidate = "candidate-0001"
)

type askedLog struct {
	mu       sync.Mutex
	triggers []string
}

func (l *askedLog) add(trigger string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.triggers = append(l.triggers, trigger)
}

func (l *askedLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.triggers)
}

type routingJourney struct {
	t         *testing.T
	opts      journey.Options
	s         *journey.Service
	c         *journey.Client
	repo      *trace.Repository
	clock     *fixturekit.FixedClock
	jev       *jevfixture.Transitions
	asked     *askedLog
	hooks     *fixturekit.Hooks
	spans     *tracetest.InMemoryExporter
	passes    *atomic.Int64
	manager   *fixturekit.ManagerTurns
	advice    *adviceLog
	settled   stallActivity
	decisions []settledDecision
}

func newRoutingJourney(t *testing.T, p *jevfixture.Transitions) *routingJourney {
	t.Helper()
	ctx := context.Background()
	opts, cfg := journey.ConversationFixture(t, "routing-")
	repo, err := trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	fixturekit.RecordHanded(t, repo, fixturekit.Stream, "stdin", fixturekit.DemoStart)
	seeder := trace.Actor{Kind: "service", ID: "journey-seeder"}
	seed := func(id, subject, unit, to string) {
		t.Helper()
		h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream, Unit: unit, At: fixturekit.DemoStart, Actor: seeder, Cause: "seed"}
		_, err := repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: subject, To: to, Reason: "seeded"}})
		fixturekit.Must(t, err)
	}
	seed("journey-feature", trace.FeatureSubject, "", intake.BuildingState)
	seed("journey-unit", trace.UnitSubject(routingUnit), routingUnit, execution.UnitChecking)
	spec := "# Resumable uploads\nPreserve acknowledged chunks and resume interrupted uploads.\n\n## Acceptance criteria\n1. Resume from the last acknowledgement.\n"
	graph, err := plan.Encode(plan.Plan{Version: plan.Version, Units: []plan.Unit{{ID: routingUnit, Task: "Resume interrupted uploads.", Acceptance: []string{"Never resend acknowledged chunks."}, Criteria: []string{"spec#1"}}}})
	fixturekit.Must(t, err)
	sealed, err := seal.Encode(seal.Seal{Version: seal.Version, Seal: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1}, SpecHash: seal.SpecHash(spec), Base: seal.Base{Remote: "upstream", Branch: "main", Commit: strings.Repeat("a", 40)}, Branch: "osmia/routing-fixture", Workspace: "/routing-fixture"})
	fixturekit.Must(t, err)
	docHeader := func(id string) trace.Header {
		return trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: intake.OwnerActor, Cause: "seed"}
	}
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{
		{Header: docHeader(plan.SpecDocument), Path: plan.SpecPath, Content: spec},
		{Header: docHeader(plan.PlanDocument), Path: plan.PlanPath, Content: string(graph)},
		{Header: docHeader(seal.DocumentID), Path: seal.Path, Content: string(sealed)},
	}))
	report, err := json.Marshal(execution.UnitReport{Unit: routingUnit, Turn: "turn-1", Seal: 1, Outcome: "done", Branch: "unit-branch", Base: "base-commit", Candidate: routingCandidate})
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: trace.UnitSubject(routingUnit) + "-report", Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream, Unit: routingUnit, At: fixturekit.DemoStart, Actor: seeder, Cause: "seed"},
		Path: "units/" + routingUnit + "/report.json", Content: string(report) + "\n"}}))
	failed, err := json.Marshal(execution.UnitCheckRun{Unit: routingUnit, Run: 1, Candidate: routingCandidate, Base: "base-commit", Report: 1, Status: execution.ChecksFailed, Failed: []string{"dag://?check=test"}, ExitCode: 1, StartedAt: fixturekit.DemoStart, FinishedAt: fixturekit.DemoStart})
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: execution.CheckDocumentID(routingUnit, 1), Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream, Unit: routingUnit, At: fixturekit.DemoStart, Actor: execution.ChecksActor, Cause: execution.ReportDocument(routingUnit)},
		Path: execution.CheckPath(routingUnit, 1), Content: string(failed) + "\n"}}))
	fixturekit.Must(t, repo.Close())

	j := &routingJourney{t: t, opts: opts, clock: &fixturekit.FixedClock{At: fixturekit.DemoStart}, jev: p, asked: &askedLog{}, hooks: fixturekit.NewHooks(t), spans: tracetest.NewInMemoryExporter(), manager: &fixturekit.ManagerTurns{}}
	script := p.Script
	p.Script = func(a jevfixture.Ask) jevfixture.Reply {
		j.asked.add(a.Trigger)
		if script == nil {
			return jevfixture.DefaultFits(a)
		}
		return script(a)
	}
	journey.RunManager(&opts, cfg, j.manager)
	j.advice = recordAdvice(&opts)
	journey.AppendConfig(j.t, &opts, jevfixture.Config(jevfixture.Key(j.t, true)))
	j.start(&opts)
	j.settleNotices("the starting notices", []string{"factory-policy-adaptive"}, j.blockedDecision(j.blockedChecks()))
	return j
}

func (j *routingJourney) start(opts *journey.Options) {
	j.t.Helper()
	opts.Reconciliation.Now = j.clock.Now
	opts.JevProvider = j.jev.Factory()
	opts.TelemetryExporter = j.spans
	passes, onPass := intakefixture.ScheduleCounter()
	j.passes, opts.SchedulePassed = passes, onPass

	os.Setenv(service.RoutingPublishTokenEnv, "journey-publisher-token")
	j.opts = *opts
	j.s, j.c = journey.StartT(j.t, *opts)
	j.repo = j.s.Sole().Repository
}

func (j *routingJourney) access() service.TestAccess { return service.InspectForTest(j.s.Core()) }

func (j *routingJourney) stall(d time.Duration) {
	j.t.Helper()
	j.clock.Mu.Lock()
	j.clock.At = fixturekit.DemoStart.Add(d)
	j.clock.Mu.Unlock()
	j.access().ArmStallWatchdog(j.repo.Project())
	intakefixture.Soon(j.t, "the completed watchdog observation", func() bool {
		at, complete, _, _ := j.access().StallObservation(j.repo.Project(), fixturekit.Stream, routingUnit)
		return complete && at.Equal(j.clock.Now())
	})
}

func (j *routingJourney) awaitRoutes(what, trigger, subject string, n int) []router.Record {
	j.t.Helper()
	var found []router.Record
	intakefixture.Soon(j.t, what, func() bool {
		found = found[:0]
		for _, rec := range journey.RouteRecords(j.t, j.repo, fixturekit.Stream) {
			if rec.Trigger == trigger && rec.Subject == subject && rec.Finished() {
				found = append(found, rec)
			}
		}
		return len(found) >= n
	})
	return found
}

func (j *routingJourney) routeSpans(trigger string, n int) fixturekit.Spans {
	j.t.Helper()
	var spans fixturekit.Spans
	intakefixture.Soon(j.t, "the route span of "+trigger, func() bool {
		spans = fixturekit.SpansOf(j.spans).Named("osmia.transition.route").With("osmia.trigger", trigger)
		return len(spans) >= n
	})
	return spans
}

func (j *routingJourney) publish() []fixturekit.HooksPost {
	j.t.Helper()
	res, err := j.access().PublishToHearsay(context.Background(), j.repo, j.hooks.URL)
	fixturekit.Must(j.t, err)
	if res.Unreachable || len(res.Failures) != 0 {
		j.t.Fatalf("the publish pass: %+v", res)
	}
	return j.hooks.Take()
}

func (j *routingJourney) feedTransitions() []api.FeedTransition {
	j.t.Helper()
	var feed api.FeedResponse
	fixturekit.Must(j.t, j.c.Do(context.Background(), "GET", api.Prefix+"/feed/"+string(fixturekit.Stream), nil, &feed))
	var out []api.FeedTransition
	for _, e := range feed.Entries {
		if e.Kind == "transition" && e.Transition != nil {
			out = append(out, *e.Transition)
		}
	}
	return out
}

func (j *routingJourney) cli(args ...string) string {
	j.t.Helper()
	root, err := config.ResolveRoot(j.opts.Config.Root, "")
	fixturekit.Must(j.t, err)
	var out, diag bytes.Buffer
	code := cli.Run(context.Background(), append([]string{"--root", root.String()}, args...), strings.NewReader(""), &out, &diag)
	if code != 0 || diag.Len() != 0 {
		j.t.Fatalf("osmia %s: code=%d stderr=%s\n%s", strings.Join(args, " "), code, diag.String(), out.String())
	}
	return out.String()
}

func (j *routingJourney) recoveryCards() []api.InboxEntry {
	j.t.Helper()
	inbox, err := j.c.Inbox(context.Background())
	fixturekit.Must(j.t, err)
	var out []api.InboxEntry
	for _, e := range inbox.Entries {
		if e.Kind == api.InboxRecovery {
			out = append(out, e)
		}
	}
	return out
}

func (j *routingJourney) jevOnlyAskedAboutExits() {
	j.t.Helper()
	for _, trigger := range j.asked.all() {
		if !router.ValidTrigger(trigger) {
			j.t.Fatalf("Jev was asked about %q, which is not the trigger of a routed exit", trigger)
		}
	}
	if all, narrow := len(j.jev.Requests()), len(j.jev.TransitionRequests()); all != narrow {
		j.t.Fatalf("Jev got %d requests and %d of them were transition requests", all, narrow)
	}
}

func (j *routingJourney) noticesContaining(text string) int {
	j.t.Helper()
	outbox, err := j.repo.Outbox(fixturekit.Stream)
	fixturekit.Must(j.t, err)
	n := 0
	for _, e := range outbox {
		if strings.Contains(e.Event.Body, text) {
			n++
		}
	}
	return n
}

func (j *routingJourney) stalledNotices() int {
	j.t.Helper()
	return j.noticesContaining("Unit " + routingUnit + " has made no progress")
}

func (j *routingJourney) holdNotices() int {
	j.t.Helper()
	return j.noticesContaining("Jev held " + trace.UnitSubject(routingUnit) + " at " + execution.UnitChecking + " without moving it (trigger " + execution.TriggerStalled + ")")
}

func TestJourneyAStalledUnitIsDepartedFromByJev(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := &jevfixture.Transitions{Script: func(a jevfixture.Ask) jevfixture.Reply {
		if a.Trigger == execution.TriggerStalled {
			return jevfixture.Departs(a, intake.UnitReviewing, 0.93, 0.93)
		}
		return jevfixture.DefaultFits(a)
	}}
	j := newRoutingJourney(t, p)
	p.Wait = j.answerAfterWorkstreamRoute

	j.stall(40 * time.Minute)
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	if recs := journey.RouteRecords(t, j.repo, fixturekit.Stream); len(recs) != 0 {
		t.Fatalf("a unit quiet for 40 minutes raised %+v", recs)
	}

	j.confirmStall()
	rec := j.confirmedRoute("the stalled exit of the unit")
	if rec.State != router.StateCommitted || rec.Outcome != router.OutcomeDeparted || rec.Default != execution.TargetWait || rec.Target != intake.UnitReviewing || rec.DecidedBy != trace.DecidedByJev || rec.Judgment == "" || !rec.JevRequested {
		t.Fatalf("route %+v", rec)
	}
	if state := intakefixture.UnitWorkflow(t, j.repo, fixturekit.Stream, routingUnit); state.Value != intake.UnitReviewing {
		t.Fatalf("the unit is %s", state.Value)
	}
	moved := latestOf(t, j.repo, fixturekit.Stream, trace.UnitSubject(routingUnit))
	if moved.From != execution.UnitChecking || moved.To != intake.UnitReviewing || moved.DecidedBy != trace.DecidedByJev || moved.DefaultTo != execution.TargetWait || moved.Judgment != rec.Judgment || !moved.Departed() {
		t.Fatalf("the departure's transition %+v", moved)
	}

	spans := j.routeSpans(execution.TriggerStalled, 1)
	if len(spans) != 1 {
		t.Fatalf("%d route spans for the stalled unit", len(spans))
	}
	for key, want := range map[string]string{"osmia.outcome": router.OutcomeDeparted, "osmia.default_state": execution.TargetWait, "osmia.next_state": intake.UnitReviewing, "osmia.judgment": rec.Judgment, "osmia.unit.id": routingUnit} {
		if got, _ := fixturekit.Attr(spans[0], key); got != want {
			t.Fatalf("route span %s = %q, want %q: %v", key, got, want, fixturekit.Strings(spans[0]))
		}
	}

	departures := 0
	for _, tr := range j.feedTransitions() {
		if tr.Departed {
			departures++
			if tr.Subject != trace.UnitSubject(routingUnit) || tr.To != intake.UnitReviewing || tr.DecidedBy != trace.DecidedByJev || tr.DefaultTo != execution.TargetWait || tr.Judgment != rec.Judgment {
				t.Fatalf("the feed's departure %+v", tr)
			}
		}
	}
	if departures != 1 {
		t.Fatalf("%d departures in the feed, want 1", departures)
	}
	unit, err := j.c.TraceUnit(ctx, fixturekit.Stream, routingUnit)
	fixturekit.Must(t, err)
	traced := 0
	for _, e := range unit.History {
		if e.Departed {
			traced++
			if e.DecidedBy != trace.DecidedByJev || e.Judgment != rec.Judgment || e.DefaultTo != execution.TargetWait {
				t.Fatalf("the trace's departure %+v", e)
			}
		}
	}
	if traced != 1 {
		t.Fatalf("%d departures in the unit's trace, want 1: %+v", traced, unit.History)
	}
	out := j.cli("trace", string(fixturekit.Stream), "unit", routingUnit)
	if strings.Count(out, "decided by Jev") != 1 || !strings.Contains(out, "reviewing") {
		t.Fatalf("osmia trace:\n%s", out)
	}
	feed := j.cli("feed", string(fixturekit.Stream))
	if strings.Count(feed, "decided by Jev") != 1 {
		t.Fatalf("osmia feed:\n%s", feed)
	}

	posts := j.publish()
	var departed []fixturekit.HooksPost
	for _, d := range fixturekit.Decisions(posts) {
		if strings.Contains(d.Str("decision"), "-jev-route-") {
			departed = append(departed, d)
		}
	}
	if len(departed) != 1 {
		t.Fatalf("%d departures posted to Hearsay, want 1: %d decisions", len(departed), len(fixturekit.Decisions(posts)))
	}
	d := departed[0]
	if d.Source != "osmia-work" || d.Str("author") != "" || d.Str("decider") == "owner" || !strings.Contains(d.Str("context")+d.Str("rationale"), rec.Judgment) {
		t.Fatalf("the departure's decision: %s on %s", d.Raw, d.Source)
	}
	for _, d := range fixturekit.Decisions(j.publish()) {
		if strings.Contains(d.Str("decision"), "-jev-route-") {
			t.Fatalf("the departure was posted again: %s", d.Raw)
		}
	}

	if runtime, err := j.c.Runtime(ctx); err != nil || runtime.Jev.Mode != jev.ModeReady {
		t.Fatalf("Jev's status: %+v %v", runtime.Jev, err)
	}
	if n := len(j.jev.TransitionRequests()); n != 1 {
		t.Fatalf("Jev got %d transition requests, want 1", n)
	}
	j.jevOnlyAskedAboutExits()
	j.settleNotices("the departure", []string{moved.ID, routeTransition(j.workstreamRoute())}, j.blockedDecision(j.blockedReview()))
	j.assertRestartReceipt()
}

func TestJourneyAnUnresolvedHoldBecomesAStallAndARecoveryCardTheOwnerApproves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var stalls int
	var mu sync.Mutex
	p := &jevfixture.Transitions{Script: func(a jevfixture.Ask) jevfixture.Reply {
		r := jevfixture.DefaultFits(a)
		if a.Trigger != execution.TriggerStalled {
			return r
		}
		mu.Lock()
		defer mu.Unlock()
		stalls++
		if stalls == 1 {
			r.PickA, r.PickB = intake.UnitReviewing, execution.TargetWait
		}
		return r
	}}
	j := newRoutingJourney(t, p)
	p.Wait = j.answerAfterWorkstreamRoute
	subject := trace.UnitSubject(routingUnit)

	j.confirmStall()
	first := j.confirmedRoute("the first stall")
	if first.State != router.StateHeld || first.Outcome != router.OutcomeHeld || first.Hold != router.HoldOrdersDisagree {
		t.Fatalf("the first stall: %+v", first)
	}
	if state := intakefixture.UnitWorkflow(t, j.repo, fixturekit.Stream, routingUnit); state.Value != execution.UnitChecking {
		t.Fatalf("a held stall moved the unit to %s", state.Value)
	}
	if hold, stalled := j.holdNotices(), j.stalledNotices(); hold != 1 || stalled != 0 {
		t.Fatalf("the manager got %d notices that Jev held the first stall and %d that the unit stalled, want 1 and 0", hold, stalled)
	}
	if cards := j.recoveryCards(); len(cards) != 0 {
		t.Fatalf("a hold just made has %d recovery cards", len(cards))
	}
	if spans := j.routeSpans(execution.TriggerStalled, 1); spans.With("osmia.outcome", router.OutcomeHeld) == nil {
		t.Fatalf("the hold has no held route span")
	}

	j.awaitHoldNotice(first)
	j.stall(90 * time.Minute)
	j.assertHeldReceipt(first)
	if cards := j.recoveryCards(); len(cards) != 0 {
		t.Fatalf("a stall inside its further window has %d recovery cards", len(cards))
	}
	j.stall(96 * time.Minute)
	j.assertHeldReceipt(first)
	cardAtWindow := j.awaitRecovery(first)

	j.stall(146 * time.Minute)
	var card api.InboxEntry
	intakefixture.Soon(t, "the recovery card", func() bool {
		cards := j.recoveryCards()
		if len(cards) == 1 {
			card = cards[0]
		}
		return len(cards) == 1
	})
	m := card.Recovery
	if m == nil || m.Origin != api.RecoveryStall || m.Subject != subject || m.From != execution.UnitChecking || m.Target != execution.UnitChecking || m.Machine != execution.UnitMachine || m.Occurrence != first.Occurrence || card.Unit != routingUnit {
		t.Fatalf("the card %+v pins %+v", card, m)
	}
	if card.Answer.Method != "POST" || card.Answer.Path != api.Prefix+"/recovery/"+string(fixturekit.Stream) {
		t.Fatalf("the card's answer %+v", card.Answer)
	}
	var open []api.FeedEntry
	var feed api.FeedResponse
	fixturekit.Must(t, j.c.Do(ctx, "GET", api.Prefix+"/feed/"+string(fixturekit.Stream), nil, &feed))
	for _, e := range feed.Entries {
		if e.Kind == "recovery" {
			open = append(open, e)
		}
	}
	if len(open) != 1 || open[0].Recovery == nil || open[0].Recovery.State != "open" || open[0].Recovery.Occurrence != m.Occurrence {
		t.Fatalf("the feed's recovery entries %+v", open)
	}

	j.stall(200 * time.Minute)
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	if cards := j.recoveryCards(); len(cards) != 1 {
		t.Fatalf("later passes made %d cards", len(cards))
	}

	j.assertHeldReceipt(first)
	if !reflect.DeepEqual(cardAtWindow, card) {
		t.Fatalf("the original recovery card changed: before=%+v after=%+v", cardAtWindow, card)
	}
	j.assertRestartReceipt()
	j.assertHeldReceipt(first)
	j.approveRecoveryCard(card, subject)
	j.jevOnlyAskedAboutExits()
}

func (j *routingJourney) approveRecoveryCard(card api.InboxEntry, subject string) {
	t, ctx := j.t, context.Background()
	t.Helper()

	body, err := json.Marshal(card.Answer.Body)
	fixturekit.Must(t, err)
	var req api.RecoveryRequest
	fixturekit.Must(t, json.Unmarshal(body, &req))
	asked := len(j.jev.Requests())
	other := req
	other.Version++
	if _, err := j.c.Recovery(ctx, fixturekit.Stream, other); err == nil {
		t.Fatal("a request that does not pin the card's move was approved")
	}
	if state := intakefixture.UnitWorkflow(t, j.repo, fixturekit.Stream, routingUnit); state.Version != req.Version || len(j.recoveryCards()) != 1 {
		t.Fatalf("a refused approval moved the unit: %+v", state)
	}
	res, err := j.c.Recovery(ctx, fixturekit.Stream, req)
	fixturekit.Must(t, err)
	if res.Subject != subject || res.Target != execution.UnitChecking || res.From != execution.UnitChecking || res.Detail == "" {
		t.Fatalf("the approval's response %+v", res)
	}
	if len(j.jev.Requests()) != asked {
		t.Fatal("approving the card asked Jev")
	}
	moved := latestOf(t, j.repo, fixturekit.Stream, subject)
	if moved.To != execution.UnitChecking || moved.DecidedBy != trace.DecidedByOwner || moved.Actor.Kind != "owner" {
		t.Fatalf("the approved move %+v", moved)
	}
	var pinned bool
	for _, rec := range journey.RouteRecords(t, j.repo, fixturekit.Stream) {
		if rec.Trigger == execution.TriggerMoveOwner && rec.Subject == subject {
			pinned = rec.State == router.StateCommitted && rec.Authority == router.AuthorityOwner && rec.DecidedBy == trace.DecidedByOwner && rec.Outcome == router.OutcomeFollowed && !rec.JevRequested
		}
	}
	if !pinned {
		t.Fatalf("no pinned owner move was routed: %+v", journey.RouteRecords(t, j.repo, fixturekit.Stream))
	}
	if spans := j.routeSpans(execution.TriggerMoveOwner, 1); spans.With("osmia.outcome", router.OutcomeFollowed) == nil {
		t.Fatal("the pinned move has no followed route span")
	}
	if cards := j.recoveryCards(); len(cards) != 0 {
		t.Fatalf("an approved card is still open: %+v", cards)
	}
	if _, err := j.c.Recovery(ctx, fixturekit.Stream, req); err == nil {
		t.Fatal("the card was approved twice")
	}
}

func TestJourneyAStallJevKeepsHoldingEndsOnARecoveryCardTheOwnerApproves(t *testing.T) {
	t.Parallel()
	p := &jevfixture.Transitions{Script: func(a jevfixture.Ask) jevfixture.Reply {
		r := jevfixture.DefaultFits(a)
		if a.Trigger == execution.TriggerStalled {
			r.PickA, r.PickB = intake.UnitReviewing, execution.TargetWait
		}
		return r
	}}
	j := newRoutingJourney(t, p)
	p.Wait = j.answerAfterWorkstreamRoute
	subject := trace.UnitSubject(routingUnit)

	j.confirmStall()
	first := j.confirmedRoute("the first stall")
	if first.State != router.StateHeld || first.Outcome != router.OutcomeHeld || first.Hold != router.HoldOrdersDisagree {
		t.Fatalf("a stall Jev held: %+v", first)
	}
	j.awaitHoldNotice(first)
	j.stall(90 * time.Minute)
	j.assertHeldReceipt(first)
	if cards := j.recoveryCards(); len(cards) != 0 {
		t.Fatalf("a stall inside its further window has %d recovery cards", len(cards))
	}
	j.stall(96 * time.Minute)
	j.assertHeldReceipt(first)
	cardAtWindow := j.awaitRecovery(first)

	j.stall(146 * time.Minute)
	var card api.InboxEntry
	intakefixture.Soon(t, "the recovery card", func() bool {
		cards := j.recoveryCards()
		if len(cards) == 1 {
			card = cards[0]
		}
		return len(cards) == 1
	})
	if m := card.Recovery; m == nil || m.Origin != api.RecoveryStall || m.Subject != subject || m.Target != execution.UnitChecking || m.Occurrence != first.Occurrence {
		t.Fatalf("the card %+v", card.Recovery)
	}
	j.stall(200 * time.Minute)
	intakefixture.AwaitFurtherPasses(t, j.passes, 2)
	j.assertHeldReceipt(first)
	if cards := j.recoveryCards(); len(cards) != 1 || !reflect.DeepEqual(cards[0], cardAtWindow) || !reflect.DeepEqual(card, cardAtWindow) {
		t.Fatalf("the held decision lost its original recovery card: %+v", cards)
	}
	j.assertRestartReceipt()
	j.assertHeldReceipt(first)
	j.approveRecoveryCard(card, subject)
	j.jevOnlyAskedAboutExits()
}
