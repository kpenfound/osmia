package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/intake"
	kindreg "github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

const absentReason = "is no longer in the plan"

type absentFixture struct {
	*stallFixture
	logs  *fixturekit.SyncBuffer
	seals int
}

func newAbsentFixture(t *testing.T, states map[string]string) *absentFixture {
	t.Helper()
	f := &absentFixture{stallFixture: newStallFixture(t, "[capacity]\nper_workstream = 8\n", nil), logs: &fixturekit.SyncBuffer{}}
	f.s.logger = slog.New(slog.NewJSONHandler(f.logs, nil))
	f.s.setSole(&activeProject{repository: f.repo})
	units := []string{stallUnit}
	for unit, state := range states {
		units = append(units, unit)
		f.transition(t, "stall-seed-"+unit, trace.UnitSubject(unit), "", state, unit, stallSeeder, fixturekit.DemoStart)
	}
	f.sealPlan(t, units...)
	return f
}

func (f *absentFixture) sealPlan(t *testing.T, units ...string) {
	t.Helper()
	p := plan.Plan{Version: plan.Version}
	for _, unit := range units {
		p.Units = append(p.Units, plan.Unit{ID: unit, Title: unit, Task: "Build it", Footprint: []string{unit + "/**"}, Acceptance: []string{"It works."}, Criteria: []string{"spec#1"}})
	}
	encoded, err := plan.Encode(p)
	fixturekit.Must(t, err)
	revision := f.seals + 1
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(plan.PlanDocument, revision), Path: plan.PlanPath, Content: string(encoded)}}))
	f.seal(t, revision)
}

func (f *absentFixture) seal(t *testing.T, planRevision int) {
	t.Helper()
	f.seals++
	if f.seals == 1 {
		fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(plan.SpecDocument, 1), Path: plan.SpecPath, Content: "# Spec\n"}}))
	}
	f.recordSeal(t, fixturekit.Stream, seal.Seal{Seal: f.seals, Revision: shed.Pin{Spec: 1, Plan: planRevision}})
}

func (f *stallFixture) recordSeal(t *testing.T, stream config.WorkstreamID, s seal.Seal) {
	t.Helper()
	s.Version, s.Round, s.SpecHash = seal.Version, 1, seal.SpecHash("# Spec\n")
	s.Base = seal.Base{Remote: "upstream", Branch: "main", Commit: strings.Repeat("a", 40)}
	s.Branch, s.Workspace = "osmia/"+string(stream), "/nonexistent/"+string(stream)
	encoded, err := seal.Encode(s)
	fixturekit.Must(t, err)
	h := f.stallDocument(seal.DocumentID, s.Seal)
	h.Workstream = stream
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: seal.Path, Content: string(encoded)}}))
}

func (f *absentFixture) remove(t *testing.T, removed []string, kept ...string) {
	t.Helper()
	data, err := json.Marshal(amendment.Application{Amendment: "1", Removed: removed})
	fixturekit.Must(t, err)
	f.sealPlan(t, kept...)
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(amendment.DocumentID("1"), 1), Path: amendment.Path("1"), Content: string(data) + "\n"}}))
	f.transition(t, "amendment-applied", intake.AmendmentSubject("1"), "", intake.AmendmentApplied, "", stallSeeder, fixturekit.DemoStart)
}

func (f *absentFixture) breakPlan(t *testing.T) {
	t.Helper()
	f.seal(t, 99)
}

const unreadablePlanCause = "has no recorded plan.json revision 99"

func (f *absentFixture) stallUntilCards(t *testing.T) {
	t.Helper()
	w := f.watch("45m")
	f.clock.QuietFor(46 * time.Minute)
	f.confirm(t, w)
	for _, x := range f.log.occurrences() {
		if _, err := f.s.RouteExit(context.Background(), x); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.QuietFor(100 * time.Minute)
	f.pass(t, w)
}

func (f *absentFixture) unreadablePasses(t *testing.T) {
	t.Helper()
	w := f.watch("45m")
	f.log.reset()
	for range 2 {
		f.clock.Advance(time.Minute)
		if err := w.Pass(context.Background()); err == nil || !strings.Contains(err.Error(), unreadablePlanCause) {
			t.Fatalf("a scan with an unreadable plan = %v", err)
		}
	}
	if got := f.log.occurrences(); len(got) != 0 {
		t.Fatalf("a scan with an unreadable plan raised %+v", got)
	}
}

func (f *absentFixture) cardsByUnit(t *testing.T) map[string]InboxEntry {
	t.Helper()
	out := map[string]InboxEntry{}
	for _, e := range recoveryEntriesOf(t, f.s, f.repo, fixturekit.Stream) {
		out[e.Unit] = e
	}
	return out
}

func (f *absentFixture) unit(t *testing.T, unit string) trace.WorkflowState {
	t.Helper()
	state, err := f.repo.Workflow(fixturekit.Stream, trace.UnitSubject(unit))
	fixturekit.Must(t, err)
	return state
}

func (f *absentFixture) stalled(unit string) bool {
	return len(f.exitsOf(fixturekit.Stream, trace.UnitSubject(unit))) != 0
}

func TestAUnitAnAmendmentRemovedIsNeverRaisedAsStalled(t *testing.T) {
	t.Parallel()
	f := newAbsentFixture(t, map[string]string{"gone": UnitPlanned, "gone-ready": UnitReady, "gone-started": UnitImplementing, "kept": UnitPlanned})
	f.remove(t, []string{"gone", "gone-ready", "gone-started"}, stallUnit, "kept")

	f.stallUntilCards(t)
	for _, quiet := range []time.Duration{3 * time.Hour, 48 * time.Hour, 30 * 24 * time.Hour} {
		f.clock.QuietFor(quiet)
		f.confirm(t, f.watch("45m"))
		for _, gone := range []string{"gone", "gone-ready", "gone-started"} {
			if f.stalled(gone) {
				t.Fatalf("unit %s is absent from the plan and was raised as stalled after %s", gone, quiet)
			}
		}
	}
	cards := f.cardsByUnit(t)
	for _, kept := range []string{stallUnit, "kept"} {
		if _, ok := cards[kept]; !ok {
			t.Fatalf("unit %s of the plan has no recovery card: %+v", kept, cards)
		}
	}
	marks, _, _, err := readRecoveryRecords(f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	for _, m := range marks {
		if strings.HasPrefix(m.Unit, "gone") {
			t.Fatalf("a recovery card was recorded for absent unit %s", m.Unit)
		}
	}
}

func TestAStalledFollowUpUnitIsRaised(t *testing.T) {
	t.Parallel()
	f := newAbsentFixture(t, map[string]string{"gone": UnitPlanned})
	f.remove(t, []string{"gone"}, stallUnit)
	content, err := json.Marshal([]followup.Unit{{Review: 1, Criterion: "spec#1", Gap: "Close the gap.", Unit: plan.Unit{ID: "followup", Title: "Close the gap", Footprint: []string{"followup/**"}}}})
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(followup.DocumentID, 1), Path: followup.Path, Content: string(content)}}))
	f.transition(t, "stall-seed-followup", trace.UnitSubject("followup"), "", UnitPlanned, "followup", stallSeeder, fixturekit.DemoStart)

	f.clock.QuietFor(46 * time.Minute)
	f.confirm(t, f.watch("45m"))
	if !f.stalled("followup") || f.stalled("gone") {
		t.Fatalf("follow-up stalled %t, removed unit stalled %t", f.stalled("followup"), f.stalled("gone"))
	}
}

func TestAStalledEvaluatorUnitOfAHillClimbWorkstreamIsRaised(t *testing.T) {
	t.Parallel()
	const stream config.WorkstreamID = "w_fedcba9876543210fedcba9876543210"
	f := newStallFixture(t, "", nil)
	fixturekit.Must(t, f.repo.CreateWorkstreamKind(context.Background(), stream, "", kindreg.HillClimb, fixturekit.DemoStart, ownerActor))
	h := f.stallDocument(climb.SpecDocument, 1)
	h.Workstream = stream
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: climb.SpecPath, Content: climbBuildingSpec}}))
	f.recordSeal(t, stream, seal.Seal{Kind: kindreg.HillClimb, Seal: 1, Revision: shed.Pin{Spec: 1}})
	f.transitionOn(t, stream, "climb-feature", trace.FeatureSubject, "", BuildingState, "", fixturekit.DemoStart)
	for _, unit := range []string{climb.EvaluatorUnitID, "gone"} {
		f.transitionOn(t, stream, "climb-"+unit, trace.UnitSubject(unit), "", UnitImplementing, unit, fixturekit.DemoStart)
	}

	f.clock.QuietFor(46 * time.Minute)
	f.confirm(t, f.watch("45m"))
	if len(f.exitsOf(stream, trace.UnitSubject(climb.EvaluatorUnitID))) == 0 {
		t.Fatal("the stalled evaluator unit was not raised")
	}
	if len(f.exitsOf(stream, trace.UnitSubject("gone"))) != 0 {
		t.Fatal("a unit the evaluator plan does not name was raised as stalled")
	}
}

func TestAnOpenRecoveryCardOfAnAbsentUnitLeavesTheInboxAndCannotBeApproved(t *testing.T) {
	t.Parallel()
	f := newAbsentFixture(t, map[string]string{"gone": UnitPlanned, "gone-started": UnitImplementing})
	f.stallUntilCards(t)
	before := f.cardsByUnit(t)
	for _, unit := range []string{stallUnit, "gone", "gone-started"} {
		if _, ok := before[unit]; !ok {
			t.Fatalf("stalled unit %s has no recovery card: %+v", unit, before)
		}
	}

	f.remove(t, []string{"gone", "gone-started"}, stallUnit)
	generation := f.repo.GenerationFor(fixturekit.Stream)
	cards := f.cardsByUnit(t)
	if _, ok := cards[stallUnit]; len(cards) != 1 || !ok {
		t.Fatalf("the inbox lists %+v, want only the card of the unit in the plan", cards)
	}
	feed, err := f.s.feedRecoveries(f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	for _, e := range feed {
		want := recoveryStale
		if e.Recovery.Unit == stallUnit {
			want = recoveryOpen
		}
		if e.Recovery.State != want {
			t.Fatalf("the feed shows the card of %s as %s, want %s", e.Recovery.Unit, e.Recovery.State, want)
		}
	}
	for _, unit := range []string{"gone", "gone-started"} {
		state := f.unit(t, unit)
		_, refused := f.s.approveRecovery(context.Background(), string(fixturekit.Stream), recoveryRequestOf(t, before[unit]))
		if refused == nil || refused.Code != Conflict || !strings.Contains(refused.Message, "unit "+unit+" "+absentReason) {
			t.Fatalf("approving the card of absent unit %s = %+v", unit, refused)
		}
		if got := f.unit(t, unit); got != state {
			t.Fatalf("a refused approval moved %s from %+v to %+v", unit, state, got)
		}
	}
	if got := f.repo.GenerationFor(fixturekit.Stream); got != generation {
		t.Fatalf("reading and refusing the cards wrote %d commits", got-generation)
	}

	f.transition(t, "gone-kicked", trace.UnitSubject("gone"), UnitPlanned, UnitReady, "gone", stallSeeder, f.clock.Now())
	_, refused := f.s.approveRecovery(context.Background(), string(fixturekit.Stream), recoveryRequestOf(t, before["gone"]))
	if refused == nil || refused.Code != Conflict || !strings.Contains(refused.Message, absentReason) {
		t.Fatalf("approving the card of an absent unit in another state = %+v", refused)
	}
}

func TestMovingAnAbsentUnitIsRefusedAsAConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	targets := map[string][]string{
		UnitPlanned:      {UnitReady, UnitPlanned, UnitImplementing},
		UnitReady:        {UnitReady, UnitPlanned},
		UnitImplementing: {UnitImplementing, UnitChecking, UnitReviewing, UnitApproved, UnitContested, UnitReady},
		UnitChecking:     {UnitImplementing},
		UnitReviewing:    {UnitApproved},
		UnitApproved:     {UnitImplementing},
		UnitContested:    {UnitImplementing},
		UnitWaiting:      {UnitImplementing},
	}
	states, removed := map[string]string{}, []string{}
	for state := range targets {
		states["gone-"+state] = state
		removed = append(removed, "gone-"+state)
	}
	f := newAbsentFixture(t, states)
	f.remove(t, removed, stallUnit)
	scope := intakefixture.ClaimContestManagerTurn(t, f.repo, f.repo.Project(), fixturekit.Stream)
	controls := &runtimeControls{}
	controls.service.Store(f.s)
	tool := controls.moveUnit(f.repo, scope)

	for state, names := range targets {
		unit := "gone-" + state
		before := f.unit(t, unit)
		for _, to := range names {
			_, refused := f.s.ownerMove(ctx, string(fixturekit.Stream), unit, UnitMoveRequest{To: to, Note: "Move it."})
			if refused == nil || refused.Code != Conflict || !strings.Contains(refused.Message, "unit "+unit+" "+absentReason) {
				t.Fatalf("the owner's move of %s to %s = %+v", unit, to, refused)
			}
			input, err := json.Marshal(map[string]string{"unit": unit, "to": to, "note": "Move it."})
			fixturekit.Must(t, err)
			var out struct {
				Recorded bool   `json:"recorded"`
				Reason   string `json:"reason"`
			}
			fixturekit.Must(t, json.Unmarshal([]byte(intakefixture.Handle(t, tool, string(input))), &out))
			if out.Recorded || !strings.Contains(out.Reason, "unit "+unit+" "+absentReason) {
				t.Fatalf("the manager's move of %s to %s = %+v", unit, to, out)
			}
		}
		if got := f.unit(t, unit); got != before {
			t.Fatalf("a refused move took %s from %+v to %+v", unit, before, got)
		}
	}
	if records := routeRecordsOf(t, f.repo, fixturekit.Stream); len(records) != 0 {
		t.Fatalf("a refused move was routed: %+v", records)
	}
}

type beforeRoute struct {
	execution.Router
	run func()
}

func (r beforeRoute) Route(ctx context.Context, x router.Exit) (router.Result, error) {
	r.run()
	return r.Router.Route(ctx, x)
}

// A unit an amendment removes between the owner's command and the move being
// applied does not move.
func TestAMoveOfAUnitRemovedBeforeItIsAppliedIsRefused(t *testing.T) {
	t.Parallel()
	f := newAbsentFixture(t, map[string]string{"gone": UnitImplementing})
	before := f.unit(t, "gone")
	c := f.s.execution()
	c.Router = beforeRoute{Router: c.Router, run: func() { f.remove(t, []string{"gone"}, stallUnit) }}
	_, refused := c.OwnerMove(context.Background(), string(fixturekit.Stream), "gone", UnitMoveRequest{To: UnitContested, Note: "Hold it."})
	if refused == nil || refused.Code != Conflict || !strings.Contains(refused.Message, "unit gone "+absentReason) {
		t.Fatalf("the move of a unit removed meanwhile = %+v", refused)
	}
	if got := f.unit(t, "gone"); got != before {
		t.Fatalf("a refused move took the unit from %+v to %+v", before, got)
	}
}

// A move whose plan stops being readable before it is applied fails with its
// cause logged.
func TestAMoveWhosePlanBecomesUnreadableBeforeItIsAppliedFails(t *testing.T) {
	t.Parallel()
	f := newAbsentFixture(t, nil)
	before := f.unit(t, stallUnit)
	c := f.s.execution()
	c.Router = beforeRoute{Router: c.Router, run: func() { f.breakPlan(t) }}
	_, failed := c.OwnerMove(context.Background(), string(fixturekit.Stream), stallUnit, UnitMoveRequest{To: UnitContested, Note: "Hold it."})
	if failed == nil || failed.Code != Internal || !strings.Contains(f.logs.String(), unreadablePlanCause) {
		t.Fatalf("the move = %+v and the log holds %s", failed, f.logs)
	}
	if got := f.unit(t, stallUnit); got != before {
		t.Fatalf("a failed move took the unit from %+v to %+v", before, got)
	}
}

func TestAPlanThatCannotBeReadRaisesNoStallAndHidesNoCard(t *testing.T) {
	t.Parallel()
	quiet := newAbsentFixture(t, map[string]string{"waits": UnitPlanned})
	quiet.breakPlan(t)
	quiet.clock.QuietFor(3 * time.Hour)
	quiet.unreadablePasses(t)
	if cards := quiet.cardsByUnit(t); len(cards) != 0 {
		t.Fatalf("with an unreadable plan the units have the cards %+v", cards)
	}
	quiet.logs.Reset()
	w := quiet.watch("45m")
	quiet.firstPassed(w)
	quiet.clock.Advance(time.Minute)
	fixturekit.Must(t, w.Run(context.Background()))
	if !strings.Contains(quiet.logs.String(), unreadablePlanCause) {
		t.Fatalf("the watchdog logged no cause: %s", quiet.logs)
	}

	f := newAbsentFixture(t, map[string]string{"waits": UnitPlanned})
	f.stallUntilCards(t)
	f.breakPlan(t)
	f.unreadablePasses(t)
	f.logs.Reset()
	cards := f.cardsByUnit(t)
	if _, ok := cards["waits"]; !ok || len(cards) != 2 || !strings.Contains(f.logs.String(), unreadablePlanCause) {
		t.Fatalf("the inbox lists %+v and the log holds %s", cards, f.logs)
	}

	f.logs.Reset()
	_, failed := f.s.approveRecovery(context.Background(), string(fixturekit.Stream), recoveryRequestOf(t, cards[stallUnit]))
	if failed == nil || failed.Code != Internal {
		t.Fatalf("approving a card with an unreadable plan = %+v", failed)
	}
	for unit, to := range map[string]string{stallUnit: UnitImplementing, "waits": UnitReady} {
		f.logs.Reset()
		_, failed := f.s.ownerMove(context.Background(), string(fixturekit.Stream), unit, UnitMoveRequest{To: to, Note: "Move it."})
		if failed == nil || failed.Code != Internal {
			t.Fatalf("a move of %s with an unreadable plan = %+v", unit, failed)
		}
		if !strings.Contains(f.logs.String(), unreadablePlanCause) {
			t.Fatalf("the move of %s logged no cause: %s", unit, f.logs)
		}
	}
	scope := intakefixture.ClaimContestManagerTurn(t, f.repo, f.repo.Project(), fixturekit.Stream)
	controls := &runtimeControls{}
	controls.service.Store(f.s)
	if out, err := controls.moveUnit(f.repo, scope).Handle(context.Background(), json.RawMessage(`{"unit":"`+stallUnit+`","to":"implementing","note":"Move it."}`)); err == nil {
		t.Fatalf("the manager's move with an unreadable plan = %s", out)
	}
	if got := f.unit(t, stallUnit); got.Value != UnitImplementing || got.Version != 1 {
		t.Fatalf("a failed move took the unit to %+v", got)
	}
}

// A workstream with no sealed plan has no plan a unit could be absent from.
func TestAUnitOfAWorkstreamWithoutAPlanIsNotAbsent(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	current, err := execution.ReadCurrentPlan(f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	if got := current.Membership(stallUnit); got != execution.PlanUnknown {
		t.Fatalf("membership without a plan = %v", got)
	}
}

func TestAMoveProposalRebuiltForAnAbsentUnitIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ state, to string }{{UnitPlanned, UnitReady}, {UnitImplementing, UnitContested}} {
		t.Run(tc.state, func(t *testing.T) {
			t.Parallel()
			f := newAbsentFixture(t, map[string]string{"gone": tc.state})
			state := f.unit(t, "gone")
			x, err := f.s.execution().UnitExit(execution.UnitExitInput{Repo: f.repo, Stream: fixturekit.Stream, Unit: "gone", State: state, Trigger: execution.TriggerMoveProposal,
				Cause: "proposal", Default: tc.to, Targets: []string{tc.to}, Proposed: tc.to, Note: "Move it.", Actor: managerActor, Active: true})
			fixturekit.Must(t, err)
			effects := f.s.router.Effects
			stopped := &router.Effects{}
			stopped.Register(execution.UnitMachine, tc.to, func(context.Context, router.Plan) (router.Effect, error) {
				return router.Effect{}, errors.New("the service stopped")
			})
			f.s.router.Effects = stopped
			if _, err := f.s.RouteExit(ctx, x); err == nil {
				t.Fatal("the stopped move was applied")
			}
			f.s.router.Effects = effects
			if pending, err := router.Pending(f.repo, fixturekit.Stream); err != nil || len(pending) != 1 {
				t.Fatalf("pending proposals %+v, %v", pending, err)
			}

			f.remove(t, []string{"gone"}, stallUnit)
			n, err := f.s.router.Recover(ctx, f.repo, fixturekit.Stream)
			if err != nil || n != 1 {
				t.Fatalf("recovery finished %d proposals: %v", n, err)
			}
			records := routeRecordsOf(t, f.repo, fixturekit.Stream)
			if len(records) != 1 || records[0].State != router.StateRefused || !strings.Contains(records[0].Refusal, "unit gone "+absentReason) {
				t.Fatalf("the rebuilt proposal ended as %+v", records)
			}
			if got := f.unit(t, "gone"); got != state {
				t.Fatalf("a refused proposal took the unit from %+v to %+v", state, got)
			}
		})
	}
}

func TestARemovedUnitIsNoOutstandingWorkWhateverThePlanSays(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T, *absentFixture){
		"the plan names it again": func(*testing.T, *absentFixture) {},
		"the plan is unreadable": func(t *testing.T, f *absentFixture) {
			f.breakPlan(t)
			f.unreadablePasses(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAbsentFixture(t, map[string]string{"gone": UnitRemoved})
			f.stallUntilCards(t)
			prepare(t, f)
			if cards := f.cardsByUnit(t); len(cards) != 1 || cards[stallUnit].Unit != stallUnit {
				t.Fatalf("the inbox lists %+v", cards)
			}
			for _, rec := range routeRecordsOf(t, f.repo, fixturekit.Stream) {
				if rec.Unit == "gone" {
					t.Fatalf("the removed unit was raised as stalled: %+v", rec)
				}
			}
		})
	}

	f := newAbsentFixture(t, map[string]string{"gone": UnitRemoved})
	states, err := f.repo.WorkflowStates(fixturekit.Stream)
	fixturekit.Must(t, err)
	units, err := unitStates(f.repo, fixturekit.Stream, states)
	fixturekit.Must(t, err)
	if len(units) != 1 || units[0].Unit != stallUnit {
		t.Fatalf("the status lists %+v", units)
	}
	for _, to := range []string{UnitReady, UnitImplementing} {
		if _, refused := f.s.ownerMove(context.Background(), string(fixturekit.Stream), "gone", UnitMoveRequest{To: to, Note: "Move it."}); refused == nil || refused.Code != Conflict {
			t.Fatalf("the move of a removed unit to %s = %+v", to, refused)
		}
	}
	gone, err := TraceUnit(f.repo, fixturekit.Stream, "gone")
	fixturekit.Must(t, err)
	for _, gap := range gone.Gaps {
		if gap.State == LinkUnfinished {
			t.Fatalf("the trace shows unfinished work of a removed unit: %+v", gap)
		}
	}

	f.transition(t, "stall-unit-contested", trace.UnitSubject(stallUnit), UnitImplementing, UnitContested, stallUnit, stallSeeder, fixturekit.DemoStart)
	queued, err := queuedWork(f.s, f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(queued.Items) != 0 || !strings.Contains(queued.Why, "with units 1 contested,") {
		t.Fatalf("queued work %+v", queued)
	}
	scope := intakefixture.ClaimContestManagerTurn(t, f.repo, f.repo.Project(), fixturekit.Stream)
	id := "discovery-" + strings.Repeat("a", 64)
	content, err := json.Marshal(workDiscovery{ID: id, Description: "Handle empty uploads", Criterion: "spec#1", Disposition: "open"})
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: f.stallDocument(id, 1), Path: "discoveries/" + id + ".json", Content: string(content) + "\n"}}))
	tool := recordDiscovery(f.repo, scope, f.s.now)
	out := intakefixture.Handle(t, tool, `{"id":"`+id+`","revision":1,"disposition":"assigned","unit":"gone","reason":"It belongs there."}`)
	if !strings.Contains(out, `"recorded":false`) {
		t.Fatalf("assigning work to a removed unit: %s", out)
	}
}
