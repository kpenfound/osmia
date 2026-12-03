package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/api"
	checkrun "github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/checkselect"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/telemetry"
	"github.com/kpenfound/osmia/internal/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	slotWait    = 11 * time.Minute
	listingTime = 3 * time.Second
	prepareTime = 2 * time.Second
	checkTime   = 40 * time.Second
)

// SpanObserver returns the recordspans observer that sends to sink. The
// external test package sets it, because recordspans imports this package.
var SpanObserver func(sink *telemetry.Sink) func(trace.CommitDetail)

type timedChecks struct {
	*fakeChecks
	clock      *fixturekit.FixedClock
	unlaunched bool
}

func (c *timedChecks) List(ctx context.Context, dir string, identity api.CheckIdentity) ([]string, error) {
	c.clock.Advance(listingTime)
	return c.fakeChecks.List(ctx, dir, identity)
}

func (c *timedChecks) Check(ctx context.Context, dir string, identity api.CheckIdentity, links []string) (api.CheckResult, error) {
	c.clock.Advance(prepareTime)
	if !c.unlaunched {
		checkrun.ReportLaunch(ctx)
		c.clock.Advance(checkTime)
		checkrun.ReportLaunch(ctx)
	}
	return c.fakeChecks.Check(ctx, dir, identity, links)
}

type timedRun struct {
	f        *buildFixture
	clock    *fixturekit.FixedClock
	exporter *tracetest.InMemoryExporter
	sink     *telemetry.Sink
}

func timeRun(t *testing.T, f *buildFixture) *timedRun {
	t.Helper()
	r := &timedRun{f: f, clock: &fixturekit.FixedClock{At: f.clock.Now()}, exporter: tracetest.NewInMemoryExporter()}
	var err error
	r.sink, err = telemetry.New(config.Telemetry{}, telemetry.Options{Exporter: r.exporter})
	must(t, err)
	t.Cleanup(func() { r.sink.Close() })
	f.repository.ObserveSpans(SpanObserver(r.sink))
	f.s.Now = r.clock.Now
	f.s.AcquireCheckSlot = func(context.Context, config.ProjectID, config.WorkstreamID, string) (func(), error) {
		r.clock.Advance(slotWait)
		return func() {}, nil
	}
	return r
}

func (r *timedRun) checks(fake *fakeChecks) *timedChecks {
	return &timedChecks{fakeChecks: fake, clock: r.clock}
}

func (r *timedRun) spans(t *testing.T) fixturekit.Spans {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	must(t, r.sink.Flush(ctx))
	return fixturekit.SpansOf(r.exporter).Named("osmia.check.run")
}

func (r *timedRun) requireSpan(t *testing.T, want map[string]string) tracetest.SpanStub {
	t.Helper()
	spans := r.spans(t)
	if len(spans) != 1 {
		t.Fatalf("%d check run spans:\n%s", len(spans), spans.Summary())
	}
	for _, key := range []string{telemetry.KeyCheckDecideMS, telemetry.KeyCheckRunMS, telemetry.KeyCheckTotal, telemetry.KeyCheckSelection, telemetry.KeyCheckSelectionReason, telemetry.KeyCovered} {
		got, ok := fixturekit.Attr(spans[0], key)
		if expected, sent := want[key]; ok != sent || got != expected {
			t.Errorf("%s is %q (sent: %t), want %q (sent: %t)", key, got, ok, expected, sent)
		}
	}
	return spans[0]
}

var timedLinks = []string{
	"dag+check://release/version-round-trip",
	fixturekit.SmartPackageA,
	fixturekit.SmartPackageA + "&go-test=TestBuilt",
	fixturekit.SmartPackageA + "&go-test=TestChunks",
}

func selectFirst(s *Controller) {
	answers := map[string]systemone.Answer{}
	for _, name := range []string{"check-0", "check-1", "check-2"} {
		answers[name] = jevtest.Noul(.02)
	}
	answers["check-0"] = jevtest.Noul(.92)
	useJevProvider(s, &jevtest.Provider{Results: []jevtest.Result{{Response: systemone.Response{Model: "jev-test", Answers: answers}}}})
}

func TestCheckRunSpansSplitDecidingFromRunning(t *testing.T) {
	t.Parallel()
	if checkselect.Leaves(timedLinks) == len(timedLinks) {
		t.Fatal("the listing has no link with narrower ones, so leaves and links are the same count")
	}
	for _, c := range []struct {
		name   string
		smart  bool
		fake   *fakeChecks
		status string
		want   map[string]string
	}{
		{"selected", true, &fakeChecks{Links: timedLinks, Outcomes: passing()}, ChecksPassed, map[string]string{
			telemetry.KeyCheckDecideMS: "5000", telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckTotal: "3", telemetry.KeyCheckSelection: "selected", telemetry.KeyCovered: "1"}},
		{"full without Jev", false, &fakeChecks{Links: timedLinks, Outcomes: passing()}, ChecksPassed, map[string]string{
			telemetry.KeyCheckDecideMS: "2000", telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckSelection: "full", telemetry.KeyCheckSelectionReason: string(jev.ReasonUnconfigured)}},
		{"full with a listing", true, &fakeChecks{Outcomes: passing()}, ChecksPassed, map[string]string{
			telemetry.KeyCheckDecideMS: "5000", telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckTotal: "0", telemetry.KeyCovered: "0", telemetry.KeyCheckSelection: "full", telemetry.KeyCheckSelectionReason: checkrun.SelectionNoChecks}},
		{"full after a failed listing", true, &fakeChecks{ListErr: errors.New("engine unreachable"), Outcomes: passing()}, ChecksPassed, map[string]string{
			telemetry.KeyCheckDecideMS: "5000", telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckSelection: "full", telemetry.KeyCheckSelectionReason: checkrun.SelectionUnlisted}},
		{"incomplete", true, &fakeChecks{Links: timedLinks, Outcomes: []checkOutcome{{Result: engineFailure}}}, ChecksIncomplete, map[string]string{
			telemetry.KeyCheckDecideMS: "5000", telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckTotal: "3", telemetry.KeyCheckSelection: "selected", telemetry.KeyCovered: "1"}},
		{"refused", true, &fakeChecks{Links: timedLinks, Outcomes: []checkOutcome{{Result: api.CheckResult{ExitCode: 1, Output: "Error: no checks matched\n", Refusal: "no checks matched"}}, {Result: api.CheckResult{Output: passedReport}}}}, ChecksPassed, map[string]string{
			telemetry.KeyCheckDecideMS: "5000", telemetry.KeyCheckRunMS: "82000", telemetry.KeyCheckTotal: "3", telemetry.KeyCheckSelection: "full", telemetry.KeyCheckSelectionReason: checkrun.SelectionRefused}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, stream, repository := newChecksFixture(t, "timed-run", c.fake)
			r := timeRun(t, f)
			f.s.Checks = r.checks(c.fake)
			if c.smart {
				selectFirst(f.s)
			}
			queued := r.clock.Now()
			runChecks(t, f.s, repository, stream)
			span := r.requireSpan(t, c.want)
			if status, _ := fixturekit.Attr(span, telemetry.KeyOutcome); status != c.status {
				t.Fatalf("outcome %q, want %q", status, c.status)
			}
			if !span.StartTime.Equal(queued.Add(slotWait)) {
				t.Fatalf("the span starts at %s, want %s", span.StartTime, queued.Add(slotWait))
			}
		})
	}
}

func TestCloudWorkIsInTheRunningTime(t *testing.T) {
	t.Parallel()
	local, cloud := &fakeChecks{Outcomes: []checkOutcome{{Result: engineFailure}}}, &fakeChecks{Outcomes: passing()}
	f, stream, repository := newChecksFixture(t, "timed-cloud", local)
	r := timeRun(t, f)
	f.s.Checks, f.s.CloudChecks = r.checks(local), r.checks(cloud)
	runChecks(t, f.s, repository, stream)
	if run := onlyRun(t, repository, stream); run.Status != ChecksPassed || !run.Engines.UsedCloud() {
		t.Fatalf("check run %+v", run)
	}
	r.requireSpan(t, map[string]string{telemetry.KeyCheckDecideMS: "2000", telemetry.KeyCheckRunMS: "82000", telemetry.KeyCheckSelection: "full", telemetry.KeyCheckSelectionReason: string(jev.ReasonUnconfigured)})
}

func TestRunsThatNeverLaunchSendNeitherTimesNorMode(t *testing.T) {
	t.Parallel()
	fake := &fakeChecks{Links: timedLinks, Outcomes: []checkOutcome{{Result: api.CheckResult{ExitCode: -1}, Err: errors.New("exec: dagger: not found")}}}
	f, stream, repository := newChecksFixture(t, "timed-unlaunched", fake)
	r := timeRun(t, f)
	checks := r.checks(fake)
	checks.unlaunched = true
	f.s.Checks = checks
	selectFirst(f.s)
	runChecks(t, f.s, repository, stream)
	if run := onlyRun(t, repository, stream); run.Status != ChecksIncomplete || run.Execution != nil {
		t.Fatalf("check run %+v", run)
	}
	r.requireSpan(t, map[string]string{telemetry.KeyCheckTotal: "3", telemetry.KeyCovered: "1"})
}

func (r *timedRun) stopMidRun(t *testing.T, stream config.WorkstreamID, repository *trace.Repository, fake *fakeChecks) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake.Outcomes = []checkOutcome{{Cancel: cancel}, {Result: api.CheckResult{Output: passedReport}}}
	c := &checkers{masons: r.f.controller()}
	must(t, c.Pass(context.Background()))
	ops, err := repository.Operations(stream)
	must(t, err)
	i := slices.IndexFunc(ops, func(op trace.OperationRecord) bool { return op.Operation.Action == CheckAction })
	if _, err := c.Apply(ctx, ops[i].Operation); !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped run returned %v", err)
	}
	r.clock.Advance(5 * time.Hour)
}

func TestAResumedRunCountsNoTimeBeforeTheRestart(t *testing.T) {
	t.Parallel()
	fake := &fakeChecks{Links: timedLinks}
	f, stream, repository := newChecksFixture(t, "timed-resumed", fake)
	r := timeRun(t, f)
	f.s.Checks = r.checks(fake)
	selectFirst(f.s)
	started := r.clock.Now().Add(slotWait)
	r.stopMidRun(t, stream, repository, fake)
	runChecks(t, f.s, repository, stream)
	if run := onlyRun(t, repository, stream); run.Status != ChecksPassed || run.Execution == nil || !run.Execution.Resumed {
		t.Fatalf("check run %+v", run)
	}
	span := r.requireSpan(t, map[string]string{telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckTotal: "3", telemetry.KeyCheckSelection: "selected", telemetry.KeyCovered: "1"})
	if !span.StartTime.Equal(started) {
		t.Fatalf("the resumed run's span starts at %s, want %s", span.StartTime, started)
	}
}

func TestASupersededRunThatHadSavedItsSelectionSendsNoMode(t *testing.T) {
	t.Parallel()
	fake := &fakeChecks{Links: timedLinks}
	f, stream, repository := newChecksFixture(t, "timed-superseded", fake)
	r := timeRun(t, f)
	f.s.Checks = r.checks(fake)
	selectFirst(f.s)
	r.stopMidRun(t, stream, repository, fake)
	state, err := repository.Workflow(stream, trace.UnitSubject("resume"))
	must(t, err)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "resume-returned", Revision: 1, Project: repository.Project(), Workstream: stream, Unit: "resume", At: f.s.Now(), Actor: foremanActor, Cause: ReportDocument("resume")}
	_, err = repository.Transact(context.Background(), trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: trace.UnitSubject("resume"), From: UnitChecking, To: UnitImplementing, Reason: "returned to its mason"}})
	must(t, err)
	runChecks(t, f.s, repository, stream)
	if run := onlyRun(t, repository, stream); run.Status != ChecksSuperseded || run.Selection == nil || run.Execution != nil {
		t.Fatalf("check run %+v", run)
	}
	r.requireSpan(t, map[string]string{telemetry.KeyCheckTotal: "3", telemetry.KeyCovered: "1"})
}

func TestDeclaredVerificationRerunsAreNotInTheRunningTime(t *testing.T) {
	lever := installLever(t, mixedReport, `["checkout","coupon"]`)
	f, stream, repository := verifyingFixture(t, "timed-verification", [][]string{flowCall("a1")}, true)
	r := timeRun(t, f)
	fake := &fakeChecks{Outcomes: passing()}
	f.s.Checks = r.checks(fake)
	var once sync.Once
	f.s.Now = func() time.Time {
		if _, err := os.Stat(lever.log); err == nil {
			once.Do(func() { r.clock.Advance(time.Hour) })
		}
		return r.clock.Now()
	}
	runChecks(t, f.s, repository, stream)
	if runs := lever.runs(t); len(runs) != 1 {
		t.Fatalf("%d lever runs: %q", len(runs), runs)
	}
	span := r.requireSpan(t, map[string]string{telemetry.KeyCheckDecideMS: "2000", telemetry.KeyCheckRunMS: "40000", telemetry.KeyCheckSelection: "full", telemetry.KeyCheckSelectionReason: string(jev.ReasonUnconfigured)})
	if span.EndTime.Sub(span.StartTime) < time.Hour {
		t.Fatalf("the span does not cover the rerun: %s to %s", span.StartTime, span.EndTime)
	}
}

func TestARunWhoseRunnerReportsNoLaunchRecordsNoExecution(t *testing.T) {
	t.Parallel()
	f, stream, repository := newChecksFixture(t, "timed-none", &fakeChecks{Outcomes: passing()})
	runChecks(t, f.s, repository, stream)
	run, content := recordedRun(t, repository, stream, 1)
	var fields map[string]json.RawMessage
	must(t, json.Unmarshal([]byte(content), &fields))
	if _, ok := fields["execution"]; ok || run.Execution != nil {
		t.Fatalf("the run records execution %s", fields["execution"])
	}
}
