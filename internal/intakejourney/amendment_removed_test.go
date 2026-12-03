package intakejourney

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func removalUnit(id, criterion string, dependsOn ...string) plan.Unit {
	return plan.Unit{ID: id, Title: "Build " + id, Task: "Build " + id, Acceptance: []string{criterion + " holds, shown by " + id + " is built (reviewer-judgement)"},
		Criteria: []string{criterion}, DependsOn: append([]string{}, dependsOn...), Footprint: []string{"internal.trace"}}
}

func removalPlan(t *testing.T, units ...plan.Unit) string {
	t.Helper()
	graph, err := plan.Encode(plan.Plan{Version: plan.Version, Units: units})
	fixturekit.Must(t, err)
	return string(graph)
}

var (
	keptResume = removalUnit("resume", "spec#1")
	keptDedupe = removalUnit("dedupe", "spec#2", "resume")
	goneReady  = removalUnit("report", "spec#2")
	gonePlan   = removalUnit("audit", "spec#2", "resume")
)

type removalFixture struct {
	f          *journey.ShedFixture
	stream     config.WorkstreamID
	repository *trace.Repository
}

func newRemovalFixture(t *testing.T, key string, units ...plan.Unit) removalFixture {
	t.Helper()
	graph := removalPlan(t, units...)
	f, _ := journey.NewMasonFixture(t, 1, graph)
	base := strings.TrimSpace(fixturekit.DemoGit(t, f.Clone, "-C", f.Clone, "rev-parse", "HEAD"))
	stream, repository := journey.SeedBuild(t, f, key, graph, config.WorkspacesGit, base)
	return removalFixture{f: f, stream: stream, repository: repository}
}

func (r removalFixture) approve(t *testing.T, id string, units ...plan.Unit) (intake.AmendmentDebate, trace.Amendment) {
	t.Helper()
	return approveAmendmentAs(t, r.f, r.repository, r.stream, id, fixturekit.ValidSpec, removalPlan(t, units...))
}

func (r removalFixture) state(t *testing.T, unit string) trace.WorkflowState {
	t.Helper()
	state, err := r.repository.Workflow(r.stream, trace.UnitSubject(unit))
	fixturekit.Must(t, err)
	return state
}

func (r removalFixture) expect(t *testing.T, want map[string]string) {
	t.Helper()
	for unit, value := range want {
		if got := r.state(t, unit); got.Value != value {
			t.Errorf("unit %s is %+v, want %s", unit, got, value)
		}
	}
}

func (r removalFixture) move(t *testing.T, unit, to string) {
	t.Helper()
	state := r.state(t, unit)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "fixture-" + unit + "-" + to, Revision: 1, Project: r.repository.Project(), Workstream: r.stream, Unit: unit, At: r.f.Clock.Now(), Actor: intake.MasonActor, Cause: "fixture"}
	_, err := r.repository.Transact(context.Background(), trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: trace.UnitSubject(unit), From: state.Value, To: to, Reason: "fixture"}})
	fixturekit.Must(t, err)
}

func (r removalFixture) transitionsTo(t *testing.T, unit, to string) int {
	t.Helper()
	transitions, err := trace.Read[trace.Transition](r.repository, r.stream)
	fixturekit.Must(t, err)
	n := 0
	for _, tr := range transitions {
		if tr.Subject == trace.UnitSubject(unit) && tr.To == to {
			n++
		}
	}
	return n
}

func TestApplyingAnAmendmentRemovesUnstartedUnitsInItsOneCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	started, merged := removalUnit("started", "spec#2"), removalUnit("landed", "spec#2")
	unblocked := removalUnit("notify", "spec#2", "report")
	r := newRemovalFixture(t, "removed", keptResume, keptDedupe, goneReady, gonePlan, started, merged, unblocked)
	r.expect(t, map[string]string{"report": intake.UnitReady, "audit": intake.UnitPlanned, "notify": intake.UnitPlanned})
	r.move(t, "started", intake.UnitImplementing)
	r.move(t, "landed", intake.UnitMerged)
	a, req := r.approve(t, "1", keptResume, keptDedupe, removalUnit("notify", "spec#2"))
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	r.expect(t, map[string]string{"report": intake.UnitReady, "audit": intake.UnitPlanned})
	before := map[string]trace.WorkflowState{"started": r.state(t, "started"), "landed": r.state(t, "landed")}

	generation := r.repository.GenerationFor(r.stream)
	r.f.S.Boundary = func(name string) error {
		if name == "amendment-applied" {
			return errors.New("the service stopped")
		}
		return nil
	}
	if err := a.One(ctx, r.stream, req); err == nil {
		t.Fatal("the interrupted application reported no error")
	}
	r.f.S.Boundary = nil
	if got := r.repository.GenerationFor(r.stream); got != generation+1 {
		t.Fatalf("the application took %d commits, want 1", got-generation)
	}
	want := map[string]string{"report": intake.UnitRemoved, "audit": intake.UnitRemoved, "notify": intake.UnitReady, "resume": intake.UnitReady, "dedupe": intake.UnitPlanned}
	r.expect(t, want)
	for unit, from := range map[string]string{"report": intake.UnitReady, "audit": intake.UnitPlanned} {
		moved := intakefixture.TransitionByID(t, r.repository, r.stream, trace.UnitSubject(unit)+"_removed_amendment_1")
		if moved.From != from || moved.To != intake.UnitRemoved || moved.Actor != intake.AmendmentActor || moved.Reason != "amendment 1 takes unit "+unit+" out of the plan of seal 1 before it started" {
			t.Fatalf("removal of %s %+v", unit, moved)
		}
	}
	applied := intakefixture.TransitionByID(t, r.repository, r.stream, "amendment-1-applied")
	if !strings.Contains(applied.Reason, "; removed before they started audit, report; ready with every dependency merged notify") {
		t.Fatalf("applied %q", applied.Reason)
	}
	if body := intakefixture.NoticeOf(t, r.repository, r.stream, applied.ID); !strings.Contains(body, "removed before they started audit, report") {
		t.Fatalf("notice %q", body)
	}

	fixturekit.Must(t, r.repository.Close())
	repository, err := trace.Open(r.f.S.Current().Root, r.f.S.Current().Project)
	fixturekit.Must(t, err)
	defer repository.Close()
	r.repository = repository
	r.f.S.SetSole(&journey.ActiveProject{Repository: repository})
	a = intake.AmendmentDebate{Debate: &intake.Debate{S: r.f.S.Intake().DebateDependencies(), Repository: repository}}
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentRuled)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentRuled)
	state, err := repository.Workflow(r.stream, intake.AmendmentSubject("1"))
	fixturekit.Must(t, err)
	fixturekit.Must(t, a.ApplyAmendment(ctx, r.stream, req, trace.WorkflowState{Value: intake.AmendmentResealed, Version: state.Version - 2}))
	r.expect(t, want)
	for _, unit := range []string{"report", "audit"} {
		if n := r.transitionsTo(t, unit, intake.UnitRemoved); n != 1 {
			t.Fatalf("unit %s was recorded as removed %d times", unit, n)
		}
	}
	for unit, state := range before {
		if got := r.state(t, unit); got != state {
			t.Fatalf("unit %s went from %+v to %+v", unit, state, got)
		}
	}
}

func TestAnAmendmentLeavesARemovedUnitsWorkspaceAndRecordsOnceItStarted(t *testing.T) {
	t.Parallel()
	r := newRemovalFixture(t, "removed-started", keptResume, keptDedupe, goneReady)
	journey.SeedReview(t, r.f, r.repository, r.stream, "report", "report the skipped chunks")
	workspaces := journey.NewUnitWorkspaces(r.f.S.Current(), r.repository)
	before, _, found, err := workspaces.Find(context.Background(), r.stream, "report")
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("the started unit has no workspace")
	}
	records := func() []string {
		docs, err := trace.Read[trace.Document](r.repository, r.stream)
		fixturekit.Must(t, err)
		var out []string
		for _, d := range docs {
			if d.Unit == "report" {
				out = append(out, d.Path)
			}
		}
		return out
	}
	state, documents := r.state(t, "report"), records()
	thread, err := r.repository.Thread(r.stream, intake.MasonAgent("report"))
	fixturekit.Must(t, err)

	a, req := r.approve(t, "1", keptResume, keptDedupe)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentApplied)
	if got := r.state(t, "report"); got != state || got.Value != intake.UnitReviewing {
		t.Fatalf("the started unit went from %+v to %+v", state, got)
	}
	if got := records(); !slices.Equal(got, documents) {
		t.Fatalf("the started unit's records went from %q to %q", documents, got)
	}
	if after, _, found, err := workspaces.Find(context.Background(), r.stream, "report"); err != nil || !found || after.Path != before.Path {
		t.Fatalf("the started unit's workspace is %+v (found %t), was %+v: %v", after, found, before, err)
	}
	if after, err := r.repository.Thread(r.stream, intake.MasonAgent("report")); err != nil || len(after.Turns) != len(thread.Turns) {
		t.Fatalf("the started unit's thread has %d turns, had %d: %v", len(after.Turns), len(thread.Turns), err)
	}
	if reason := intakefixture.TransitionByID(t, r.repository, r.stream, "amendment-1-applied").Reason; strings.Contains(reason, "removed before they started") {
		t.Fatalf("applied %q", reason)
	}
}

func TestAnApplicationWhoseRemovedUnitStartsMeanwhileIsRetried(t *testing.T) {
	t.Parallel()
	r := newRemovalFixture(t, "removed-raced", keptResume, keptDedupe, goneReady, gonePlan)
	a, req := r.approve(t, "1", keptResume, keptDedupe)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	read := a.S.BuildState
	a.S.BuildState = func(repository *trace.Repository, stream config.WorkstreamID) (intake.BuildState, bool, error) {
		b, found, err := read(repository, stream)
		a.S.BuildState = read
		r.move(t, "report", intake.UnitImplementing)
		return b, found, err
	}
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	r.expect(t, map[string]string{"report": intake.UnitImplementing, "audit": intake.UnitPlanned})
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentApplied)
	r.expect(t, map[string]string{"report": intake.UnitImplementing, "audit": intake.UnitRemoved})
}

func TestAnAmendmentThatAddsARemovedUnitAgainHasItBuilt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRemovalFixture(t, "readded", keptResume, keptDedupe, goneReady, gonePlan)
	journey.SeedReview(t, r.f, r.repository, r.stream, "resume", journey.ResumeReport)
	journey.ApproveDirectly(t, r.f.S, r.repository, r.stream, "resume", "spec#1")
	a, req := r.approve(t, "1", keptResume, keptDedupe)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentApplied)
	r.expect(t, map[string]string{"report": intake.UnitRemoved, "audit": intake.UnitRemoved})
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentRuled)

	a, req = r.approve(t, "2", keptResume, keptDedupe, removalUnit("report", "spec#2", "resume"), removalUnit("audit", "spec#2"))
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	r.expect(t, map[string]string{"report": intake.UnitRemoved, "audit": intake.UnitRemoved})
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentApplied)
	r.expect(t, map[string]string{"report": intake.UnitPlanned, "audit": intake.UnitReady})
	if reason := intakefixture.TransitionByID(t, r.repository, r.stream, "amendment-2-applied").Reason; !strings.Contains(reason, "added audit ready, report planned (waiting for resume)") {
		t.Fatalf("applied %q", reason)
	}

	lands := &journey.Foreman{Masons: journey.NewMasonController(r.f.S, r.repository)}
	fixturekit.Must(t, lands.Pass(ctx))
	ops := journey.LandOperations(t, r.repository, r.stream)
	if len(ops) != 1 {
		t.Fatalf("landing operations %+v", ops)
	}
	if outcome, err := lands.Apply(ctx, ops[0].Operation); err != nil || outcome.Outcome != "succeeded" {
		t.Fatalf("the landing of resume %+v: %v", outcome, err)
	}
	r.expect(t, map[string]string{"resume": intake.UnitMerged, "report": intake.UnitReady, "dedupe": intake.UnitReady})
	masons := journey.NewMasonController(r.f.S, r.repository)
	for _, unit := range []string{"audit", "report"} {
		b, found, err := masons.Read(r.stream)
		fixturekit.Must(t, err)
		if !found {
			t.Fatal("the workstream is not building")
		}
		if started, blocked, err := masons.Start(ctx, b, unit); err != nil || !started || blocked {
			t.Fatalf("the mason of %s: started %t, blocked %t: %v", unit, started, blocked, err)
		}
		if turns := intakefixture.MasonTurns(t, r.repository, r.stream, unit, execution.MasonTurnID(unit)); len(turns) != 1 {
			t.Fatalf("the mason of %s has turns %+v", unit, turns)
		}
	}
	r.expect(t, map[string]string{"report": intake.UnitImplementing, "audit": intake.UnitImplementing})
}

func TestWorkAssignedToARemovedUnitIsOpenAgain(t *testing.T) {
	t.Parallel()
	r := newRemovalFixture(t, "removed-discovery", keptResume, keptDedupe, gonePlan)
	id := "discovery-" + strings.Repeat("a", 64)
	for i, d := range []intake.WorkDiscovery{{Disposition: "open"}, {Disposition: "assigned", Unit: "audit", Reason: "It belongs there."}} {
		d.ID, d.Description, d.Criterion = id, "Handle empty uploads", "spec#2"
		content, err := json.Marshal(d)
		fixturekit.Must(t, err)
		h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: i + 1, Project: r.repository.Project(), Workstream: r.stream, At: r.f.Clock.Now(), Actor: trace.Actor{Kind: "agent", ID: trace.Manager}, Cause: "fixture"}
		doc := trace.Document{Header: h, Path: "discoveries/" + id + ".json", Content: string(content) + "\n"}
		h.Schema, h.ID, h.Revision = "osmia.trace.transition", id+"-"+string(rune('1'+i)), 1
		from := ""
		if i > 0 {
			from = "open"
		}
		_, err = r.repository.RecordDocumentsWith(context.Background(), []trace.Document{doc}, trace.Transaction{ExpectedVersion: uint64(i), Transition: trace.Transition{Header: h, Subject: id, From: from, To: d.Disposition, Reason: "fixture"}})
		fixturekit.Must(t, err)
	}
	a, req := r.approve(t, "1", keptResume, keptDedupe)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentResealed)
	intakefixture.Step(t, a, r.stream, req, intake.AmendmentApplied)
	docs := intakefixture.StreamDocuments(t, r.repository, r.stream, id)
	var latest intake.WorkDiscovery
	fixturekit.Must(t, json.Unmarshal([]byte(docs[len(docs)-1].Content), &latest))
	if len(docs) != 3 || latest.Disposition != "open" || latest.Unit != "" || latest.Description != "Handle empty uploads" || !strings.Contains(latest.Reason, "amendment 1 removed unit audit") {
		t.Fatalf("the discovery of a removed unit has %d revisions, the last %+v", len(docs), latest)
	}
	if body := intakefixture.NoticeOf(t, r.repository, r.stream, id+"-3"); !strings.Contains(body, "is open again: amendment 1 removed unit audit") {
		t.Fatalf("notice %q", body)
	}
}

func (r removalFixture) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	r.f.Clock.Mu.Lock()
	r.f.Clock.At = r.f.Clock.At.Add(d)
	r.f.Clock.Mu.Unlock()
	service.InspectForTest(r.f.S.Core()).ArmStallWatchdog(r.f.Repository().Project())
}

func (r removalFixture) stalled(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, rec := range journey.RouteRecords(t, r.f.Repository(), r.stream) {
		if rec.Trigger == execution.TriggerStalled && rec.Finished() {
			out[rec.Unit]++
		}
	}
	return out
}

func TestARemovedUnitNeverHoldsItsWorkstreamBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	graph := removalPlan(t, keptResume, keptDedupe, goneReady, gonePlan)
	f := journey.NewDebateFixtureWith(t, 1, 1, "", nil)
	base := f.Upstream(t)
	stream, repository := journey.SeedBuild(t, f, "never-held", graph, config.WorkspacesGit, base)
	journey.HostFinalReviews(t, f, stream)
	passed, prepare := journey.CountingSchedule()
	prepare(&f.Opts)
	r := removalFixture{f: f, stream: stream, repository: repository}
	r.approve(t, "1", keptResume, keptDedupe)
	fixturekit.Must(t, repository.Close())

	f.Start(t)
	f.AwaitAmendment(t, stream, intake.AmendmentRuled)
	for _, unit := range []string{"report", "audit"} {
		f.AwaitUnit(t, stream, unit, intake.UnitRemoved)
	}
	check := func(when string) {
		t.Helper()
		for unit, n := range r.stalled(t) {
			if unit == "report" || unit == "audit" {
				t.Fatalf("%s: removed unit %s was raised as stalled %d times", when, unit, n)
			}
		}
		inbox, err := f.C.Inbox(ctx)
		fixturekit.Must(t, err)
		for _, e := range inbox.Entries {
			if e.Unit == "report" || e.Unit == "audit" {
				t.Fatalf("%s: the inbox lists %+v", when, e)
			}
		}
		status, err := f.C.Status(ctx, stream)
		fixturekit.Must(t, err)
		var units []string
		for _, u := range status.Units {
			units = append(units, u.Unit)
		}
		if !slices.Equal(units, []string{"resume", "dedupe"}) {
			t.Fatalf("%s: the status lists units %q", when, units)
		}
		var feed api.FeedResponse
		fixturekit.Must(t, f.C.Do(ctx, "GET", api.Prefix+"/feed/"+string(stream), nil, &feed))
		for _, e := range feed.Entries {
			if e.Recovery != nil && (e.Recovery.Unit == "report" || e.Recovery.Unit == "audit") {
				t.Fatalf("%s: the feed shows %+v", when, e.Recovery)
			}
		}
		for _, unit := range []string{"report", "audit"} {
			for _, to := range []string{intake.UnitReady, intake.UnitPlanned, intake.UnitImplementing} {
				_, err := f.C.MoveUnit(ctx, stream, unit, to, "Move it.")
				if !intakefixture.Failed(err, api.Conflict) || !strings.Contains(err.Error(), "unit "+unit+" is no longer in the plan") {
					t.Fatalf("%s: moving %s to %s = %v", when, unit, to, err)
				}
			}
			if got, err := f.UnitState(stream, unit); err != nil || got != intake.UnitRemoved {
				t.Fatalf("%s: unit %s is %q: %v", when, unit, got, err)
			}
		}
	}
	check("after the application")

	r.quiet(t, 3*time.Hour)
	f.S.Until(t, "the watchdog to raise the unit of the plan", func() bool { return r.stalled(t)["resume"] > 0 })
	intakefixture.AwaitFurtherPasses(t, passed, 2)
	check("past the stall window")

	f.Stop(t)
	f.Start(t)
	r.quiet(t, 3*time.Hour)
	f.S.Until(t, "the recovery card of the unit of the plan", func() bool {
		inbox, err := f.C.Inbox(ctx)
		fixturekit.Must(t, err)
		return slices.ContainsFunc(inbox.Entries, func(e api.InboxEntry) bool { return e.Kind == api.InboxRecovery && e.Unit == "resume" })
	})
	check("after a restart")

	journey.MergeDirectly(t, f, f.Repository(), stream, "resume", map[string]string{"internal/trace/resume.go": "package trace\n"})
	journey.MergeDirectly(t, f, f.Repository(), stream, "dedupe", map[string]string{"internal/trace/dedupe.go": "package trace\n"})
	f.Scenario().AwaitFeature(t, stream, intake.AssembledState)
	f.Stop(t)
}
