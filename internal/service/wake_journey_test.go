package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type placementGate struct {
	mu      sync.Mutex
	turn    string
	held    bool
	reached chan struct{}
	release chan struct{}
}

func newPlacementGate(turn string) *placementGate {
	return &placementGate{turn: turn, reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *placementGate) wait(ctx context.Context, turn string) error {
	g.mu.Lock()
	hold := turn == g.turn && !g.held
	g.held = g.held || hold
	g.mu.Unlock()
	if !hold {
		return nil
	}
	close(g.reached)
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *placementGate) prepare(opts *Options) {
	threads := opts.Threads
	opts.Threads = func(r *trace.Repository, cfg *config.Config) (coreadapter.Reconciler, error) {
		bound, err := threads(r, cfg)
		if err != nil {
			return nil, err
		}
		d, ok := bound.(thread.Dispatcher)
		if !ok {
			return nil, fmt.Errorf("the configured threads are a %T, not a dispatcher", bound)
		}
		place := d.Runner.Place
		d.Runner.Place = func(ctx context.Context, th trace.Thread, q trace.QueuedTurn) (thread.Placed, error) {
			if err := g.wait(ctx, q.Request.TurnID); err != nil {
				return thread.Placed{}, err
			}
			if place == nil {
				return thread.Placed{}, nil
			}
			return place(ctx, th, q)
		}
		return d, nil
	}
}

func (g *placementGate) await(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(90 * time.Second):
		t.Fatalf("turn %s never reached placement", g.turn)
	}
}

func engineRuns(e *fixturekit.DemoEngine, match func(string) bool) int {
	e.Mu.Lock()
	defer e.Mu.Unlock()
	n := 0
	for _, name := range e.Runs {
		if match(name) {
			n++
		}
	}
	return n
}

func runsOf(turn string) func(string) bool { return func(name string) bool { return name == turn } }

func resealInPlace(t *testing.T, now time.Time, repo *trace.Repository, stream config.WorkstreamID, notify []string) int {
	t.Helper()
	ctx := context.Background()
	current, doc, found, err := seal.Latest(repo, stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("the workstream has no seal")
	}
	from := amendment.Pin{Seal: current.Seal, SealRevision: doc.Revision, Spec: current.Revision.Spec, Plan: current.Revision.Plan}
	current.Seal++
	content, err := seal.Encode(current)
	fixturekit.Must(t, err)
	doc.Revision, doc.At, doc.Actor, doc.Cause, doc.Content = doc.Revision+1, now, foremanActor, "fixture-reseal", string(content)
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{doc}))
	to := amendment.Pin{Seal: current.Seal, SealRevision: doc.Revision, Spec: current.Revision.Spec, Plan: current.Revision.Plan}
	id := fmt.Sprint(to.Seal)
	data, err := json.Marshal(amendment.Application{Amendment: id, From: from, To: to, Notify: notify})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: amendment.DocumentID(id), Revision: 1, Project: repo.Project(), Workstream: stream, At: now, Actor: foremanActor, Cause: "fixture-reseal"}
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: amendment.Path(id), Content: string(data)}}))
	return current.Seal
}

func turnNamed(th trace.Thread, turn string) (trace.QueuedTurn, bool) {
	i := slices.IndexFunc(th.Turns, func(q trace.QueuedTurn) bool { return q.Request.TurnID == turn })
	if i < 0 {
		return trace.QueuedTurn{}, false
	}
	return th.Turns[i], true
}

func startedAttempts(q trace.QueuedTurn) int {
	n := 0
	for _, a := range q.Attempts {
		if a.Admission == nil {
			n++
		}
	}
	return n
}

func documentRevisions(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, id string) int {
	t.Helper()
	docs, err := trace.DocumentsByID(repo, stream, id)
	fixturekit.Must(t, err)
	return len(docs)
}

func TestSuppressedFirstMasonTurnRecoversInTheRunningService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	passed, counting := countingSchedule()
	f, _ := newMasonFixturePrepared(t, 2, intakefixture.IndependentPlan, counting)
	base := strings.TrimSpace(fixturekit.DemoGit(t, f.clone, "-C", f.clone, "rev-parse", "HEAD"))
	stream, repo := seedBuild(t, f, "suppressed-mason-journey", intakefixture.IndependentPlan, config.WorkspacesGit, base)
	m := newMasonController(f.s, repo)
	b, found, err := m.read(stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("building workstream missing")
	}
	if started, _, err := m.start(ctx, b, "resume"); err != nil || !started {
		t.Fatalf("the unit did not start: %v", err)
	}
	masonID := masonAgent("resume")
	first := masonThread(t, repo, stream, masonID).Turns[0].Request
	sealed := resealInPlace(t, f.clock.Now(), repo, stream, []string{"dedupe"})
	advanceObservation(f)
	fixturekit.Must(t, repo.Close())

	replacement := fmt.Sprintf("%s-seal-%d", first.TurnID, sealed)
	f.engine.Mu.Lock()
	f.engine.Turns[first.TurnID] = func(context.Context, agent.Request, *agent.Turn, *mcp.ClientSession) (*agent.Result, error) {
		t.Error("the resealed first mason turn reached the model")
		return nil, fmt.Errorf("unreachable")
	}
	f.engine.Turns[replacement] = func(ctx context.Context, req agent.Request, _ *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		if err := intakefixture.ReportDone("Resumed from the last chunk")(ctx, req, tools); err != nil {
			return nil, err
		}
		return &agent.Result{ClaudeID: "session-" + req.Name, ResultText: "Done", SessionDir: req.SessionDir, NumTurns: 1}, nil
	}
	f.engine.Turns[masonTurnID("dedupe")] = intakefixture.HoldMasonTurn
	others := f.engine.Turns["*"]
	f.engine.Turns["*"] = func(ctx context.Context, req agent.Request, verified *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		if strings.HasPrefix(req.Name, masonTurnID("dedupe")) {
			return intakefixture.HoldMasonTurn(ctx, req, verified, tools)
		}
		return others(ctx, req, verified, tools)
	}
	f.engine.Mu.Unlock()

	f.start(t)
	t.Cleanup(func() { f.stop(t) })
	intakefixture.Soon(t, "the replacement mason turn to complete", func() bool {
		q, ok := turnNamed(masonThread(t, f.repository(), stream, masonID), replacement)
		return ok && !q.CompletedAt.IsZero()
	})
	check := func(when string) {
		t.Helper()
		r := f.repository()
		th := masonThread(t, r, stream, masonID)
		var firsts []trace.QueuedTurn
		for _, q := range th.Turns {
			if q.Request.TurnID == first.TurnID || strings.HasPrefix(q.Request.TurnID, first.TurnID+"-seal-") {
				firsts = append(firsts, q)
			}
		}
		if len(firsts) != 2 || firsts[0].Request.TurnID != first.TurnID || firsts[1].Request.TurnID != replacement {
			t.Fatalf("%s: the unit's first turns are %+v, want the suppressed turn and one replacement", when, firsts)
		}
		settled, next := firsts[0], firsts[1]
		if settled.Status() != admission.SuppressedOutcome || settled.Response != nil || startedAttempts(settled) != 0 {
			t.Fatalf("%s: the resealed first turn did not settle unstarted: %+v", when, settled)
		}
		if next.Request.Task == first.Task || next.Request.Task == (admission.Reference{}) || next.Request.ParentTurn != "" || startedAttempts(next) != 1 || next.Status() != "idle" {
			t.Fatalf("%s: the replacement did not run once on its own delivery: %+v", when, next)
		}
		if runs := engineRuns(f.engine, runsOf(first.TurnID)); runs != 0 {
			t.Fatalf("%s: the resealed first turn started %d model sessions", when, runs)
		}
		if runs := engineRuns(f.engine, runsOf(replacement)); runs != 1 {
			t.Fatalf("%s: the replacement started %d model sessions, want 1", when, runs)
		}
		original, err := r.TaskDelivery(first.Task)
		fixturekit.Must(t, err)
		current, err := r.TaskDelivery(next.Request.Task)
		fixturekit.Must(t, err)
		if len(original.Requests()) != 1 || len(current.Requests()) != 1 || current.Request.TurnID != replacement {
			t.Fatalf("%s: reservations: original %d, replacement %d from %s", when, len(original.Requests()), len(current.Requests()), current.Request.TurnID)
		}
		if got := f.s.taskAdmission(r).Assess(ctx, first.Task); got.Disposition != admission.Obsolete {
			t.Fatalf("%s: the settled delivery is current again: %+v", when, got)
		}
		if got := documentRevisions(t, r, stream, reportDocument("resume")); got != 1 {
			t.Fatalf("%s: the replacement's report was recorded %d times", when, got)
		}
	}
	intakefixture.AwaitFurtherPasses(t, passed, 3)
	check("after the replacement ran")
	f.stop(t)
	f.start(t)
	intakefixture.AwaitFurtherPasses(t, passed, 3)
	check("after a full service restart")
}

func TestSuppressedClimbTurnsRecoverInTheRunningService(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(climbLoopSpec, `"max_attempts": 3`, `"max_attempts": 1`, 1)
	cases := []struct {
		role     string
		executed bool
		gated    string
	}{
		{masonRole, false, "climb-mason-1-1"},
		{reviewerRole, false, "reviewer-climb-attempt-1-review-1"},
		{masonRole, true, "climb-mason-1-2"},
		{reviewerRole, true, "reviewer-climb-attempt-1-review-2"},
	}
	for _, tc := range cases {
		name := tc.role + "/first-turn-unstarted"
		if tc.executed {
			name = tc.role + "/after-a-turn-ran"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			gate := newPlacementGate(tc.gated)
			passed, counting := countingSchedule()
			engine := newEvaluatorEngine(100, 103, 101, 90)
			c := newClimbFixturePrepared(t, engine, false, nil, spec, nil, func(opts *Options) {
				counting(opts)
				gate.prepare(opts)
			})
			defer c.stop(t)
			c.playAttempt(1, map[string]string{"src/parse.go": "package src\n// faster\n"}, "cache the parsed corpus")
			agentID := execution.ClimbMasonAgent
			if tc.role == reviewerRole {
				agentID = reviewerAgent(climb.AttemptUnit(1))
			}
			if tc.executed {
				first := map[string]string{masonRole: "climb-mason-1-1", reviewerRole: "reviewer-climb-attempt-1-review-1"}[tc.role]
				c.shedFixture.engine.Mu.Lock()
				c.shedFixture.engine.Turns[first] = func(_ context.Context, req agent.Request, _ *agent.Turn, _ *mcp.ClientSession) (*agent.Result, error) {
					return &agent.Result{ClaudeID: "session-" + req.Name, ResultText: "I need another turn.", SessionDir: req.SessionDir, NumTurns: 1}, nil
				}
				c.shedFixture.engine.Mu.Unlock()
			}
			stream := c.ratified(t)
			c.diagnose(t, stream)
			c.awaitInner(t, stream, climb.InnerAwaitingApproval)
			card, _ := c.card(t)
			if _, err := c.c.ApproveClimb(ctx, stream, approvalOf(card)); err != nil {
				t.Fatal(err)
			}
			gate.await(t)
			held, ok := turnNamed(masonThread(t, c.repository(), stream, agentID), tc.gated)
			if !ok {
				t.Fatalf("the held turn %s is not on thread %s", tc.gated, agentID)
			}
			sealed := resealInPlace(t, c.clock.Now(), c.repository(), stream, nil)
			advanceObservation(c.shedFixture)
			replacement := fmt.Sprintf("climb-mason-1-seal-%d", sealed)
			if tc.role == reviewerRole {
				replacement = fmt.Sprintf("%s-review-seal-%d", agentID, sealed)
			}
			if tc.role == masonRole && !tc.executed {
				c.shedFixture.engine.Mu.Lock()
				c.shedFixture.engine.Turns[replacement] = c.shedFixture.engine.Turns["climb-mason-1-1"]
				c.shedFixture.engine.Mu.Unlock()
			}
			close(gate.release)
			c.awaitClimb(t, stream, climb.InnerConcluding)

			check := func(when string) {
				t.Helper()
				r := c.repository()
				th := masonThread(t, r, stream, agentID)
				settled, _ := turnNamed(th, tc.gated)
				if settled.Status() != admission.SuppressedOutcome || settled.Response != nil || startedAttempts(settled) != 0 {
					t.Fatalf("%s: the held turn did not settle unstarted: %+v", when, settled)
				}
				if runs := engineRuns(c.shedFixture.engine, runsOf(tc.gated)); runs != 0 {
					t.Fatalf("%s: the suppressed turn started %d model sessions", when, runs)
				}
				attempts := c.attemptsRecorded(t, stream)
				if len(attempts) != 1 || attempts[0].Number != 1 {
					t.Fatalf("%s: recorded attempts %+v", when, attempts)
				}
				got, replaced := turnNamed(th, replacement)
				if tc.executed {
					if replaced || slices.ContainsFunc(th.Turns, func(q trace.QueuedTurn) bool { return strings.Contains(q.Request.TurnID, "-seal-") }) {
						t.Fatalf("%s: a turn suppressed after earlier work was queued again as a new first turn: %+v", when, th.Turns)
					}
					if len(th.Turns) != 2 {
						t.Fatalf("%s: the attempt's %s thread holds %d turns, want the turn that ran and the suppressed one", when, tc.role, len(th.Turns))
					}
					if attempts[0].Outcome != climb.OutcomeDiscarded || !strings.Contains(attempts[0].Reason, "lost its authority before it started") {
						t.Fatalf("%s: the attempt did not end on the suppressed turn: %+v", when, attempts[0])
					}
					d, err := r.TaskDelivery(held.Request.Task)
					fixturekit.Must(t, err)
					if len(d.Requests()) != 2 || d.Request.TurnID != th.Turns[0].Request.TurnID {
						t.Fatalf("%s: the original delivery holds %d requests from %s, want the turn that ran and its continuation", when, len(d.Requests()), d.Request.TurnID)
					}
					return
				}
				if !replaced || got.Request.Task == held.Request.Task || got.Request.ParentTurn != "" || startedAttempts(got) != 1 || got.Response == nil {
					t.Fatalf("%s: the replacement did not run once on its own delivery: %+v", when, got)
				}
				if runs := engineRuns(c.shedFixture.engine, runsOf(replacement)); runs != 1 {
					t.Fatalf("%s: the replacement started %d model sessions, want 1", when, runs)
				}
				if len(th.Turns) != 2 {
					t.Fatalf("%s: the attempt's %s thread holds %d turns, want the suppressed turn and one replacement", when, tc.role, len(th.Turns))
				}
				original, err := r.TaskDelivery(held.Request.Task)
				fixturekit.Must(t, err)
				current, err := r.TaskDelivery(got.Request.Task)
				fixturekit.Must(t, err)
				if len(original.Requests()) != 1 || len(current.Requests()) != 1 {
					t.Fatalf("%s: reservations: original %d, replacement %d", when, len(original.Requests()), len(current.Requests()))
				}
				if attempts[0].Outcome != climb.OutcomeKept {
					t.Fatalf("%s: the replacement's work was not kept: %+v", when, attempts[0])
				}
			}
			intakefixture.AwaitFurtherPasses(t, passed, 3)
			check("after the climb concluded")
			c.restart(t)
			intakefixture.AwaitFurtherPasses(t, passed, 3)
			check("after a full service restart")
		})
	}
}

type watchJourneyManager struct {
	mu        sync.Mutex
	notices   []string
	watched   atomic.Bool
	condition map[string]any
}

func (m *watchJourneyManager) turn(ctx context.Context, req agent.Request, tools *mcp.ClientSession) (*agent.Result, error) {
	m.mu.Lock()
	m.notices = append(m.notices, req.Name)
	m.mu.Unlock()
	if strings.Contains(req.Prompt, "contested unit resume") && !strings.Contains(req.Prompt, "blocker_removed") && !m.watched.Load() {
		body, err := fixturekit.CallTool(ctx, tools, "follow_up", m.condition)
		if err != nil || !strings.Contains(body, `"recorded":true`) {
			return nil, fmt.Errorf("follow_up %s: %v", body, err)
		}
		m.watched.Store(true)
	}
	return &agent.Result{ClaudeID: "session-" + req.Name, ResultText: "Decided what to observe.", SessionDir: req.SessionDir, NumTurns: 1}, nil
}

func TestWatchFromADeliveredNoticeWakesOnceInTheRunningService(t *testing.T) {
	t.Parallel()
	passed, counting := countingSchedule()
	f, _ := newMasonFixturePrepared(t, 2, intakefixture.IndependentPlan, counting)
	base := strings.TrimSpace(fixturekit.DemoGit(t, f.clone, "-C", f.clone, "rev-parse", "HEAD"))
	stream, repo := seedBuild(t, f, "watch-journey", intakefixture.IndependentPlan, config.WorkspacesGit, base)
	seedReview(t, f, repo, stream, "resume", resumeReport)
	fixturekit.Must(t, repo.Close())

	manager := &watchJourneyManager{condition: map[string]any{
		"condition": map[string]any{"kind": "blocker_removed", "blocker": map[string]any{"kind": "unit", "id": "dedupe"}},
		"decision":  map[string]any{"kind": "resolve_contested", "id": "resume"},
	}}
	f.engine.Mu.Lock()
	f.engine.Turns[masonTurnID("dedupe")] = intakefixture.HoldMasonTurn
	others := f.engine.Turns["*"]
	f.engine.Turns["*"] = func(ctx context.Context, req agent.Request, verified *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		switch {
		case strings.HasPrefix(req.Name, masonTurnID("dedupe")):
			return intakefixture.HoldMasonTurn(ctx, req, verified, tools)
		case strings.HasPrefix(req.Name, reviewerAgent("resume")+"-"):
			return &agent.Result{ClaudeID: "session-" + req.Name, ResultText: "I cannot judge this candidate.", SessionDir: req.SessionDir, NumTurns: 1}, nil
		}
		th, err := f.repository().ManagerThread(stream)
		if err == nil && slices.ContainsFunc(th.Turns, func(q trace.QueuedTurn) bool { return q.Request.TurnID == req.Name }) {
			return manager.turn(ctx, req, tools)
		}
		return others(ctx, req, verified, tools)
	}
	f.engine.Mu.Unlock()

	f.start(t)
	t.Cleanup(func() { f.stop(t) })
	intakefixture.Soon(t, "the manager to register a watch on the contest notice", manager.watched.Load)

	managerTurns := func() []trace.QueuedTurn {
		th, err := f.repository().ManagerThread(stream)
		fixturekit.Must(t, err)
		return th.Turns
	}
	wakes := func() []trace.QueuedTurn {
		var out []trace.QueuedTurn
		for _, q := range managerTurns() {
			if q.Request.Actor == followUpActor {
				out = append(out, q)
			}
		}
		return out
	}
	managerRuns := func() int {
		ids := map[string]bool{}
		for _, q := range managerTurns() {
			ids[q.Request.TurnID] = true
		}
		return engineRuns(f.engine, func(name string) bool { return ids[name] })
	}
	watch := func() followUp {
		t.Helper()
		recs, err := readFollowUps(f.repository(), stream)
		fixturekit.Must(t, err)
		if len(recs.latest) != 1 {
			t.Fatalf("watches %+v, want the one the manager registered", recs.latest)
		}
		for _, w := range recs.latest {
			return w
		}
		return followUp{}
	}
	registered := watch()
	noticeTurn, found := turnNamed(trace.Thread{Turns: managerTurns()}, registered.Turn)
	notice := noticeTurn.Request
	if !found || registered.State != followUpPending || !strings.Contains(notice.Prompt, "contested unit resume") {
		t.Fatalf("the contest notice turn did not leave its watch pending: %+v from %+v", registered, notice)
	}
	quiet := func(when string, runs int) {
		t.Helper()
		for range 2 {
			fixturekit.Jump(f.clock, f.clock.Now().Add(time.Hour))
			intakefixture.AwaitFurtherPasses(t, passed, 2)
		}
		if got := managerRuns(); got != runs {
			t.Fatalf("%s: the manager started %d model sessions, want %d: %v", when, got, runs, manager.notices)
		}
	}
	quiet("while the blocker stands", 1)
	f.stop(t)
	f.start(t)
	quiet("after a full service restart while the blocker stands", 1)
	if w := wakes(); len(w) != 0 || watch().State != followUpPending {
		t.Fatalf("a false blocker condition woke the manager: %+v", w)
	}

	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, f.repository(), stream, "dedupe", UnitMerged)
	intakefixture.Soon(t, "the watch to wake the manager once", func() bool {
		w := wakes()
		return len(w) == 1 && !w[0].CompletedAt.IsZero()
	})
	wake := wakes()[0]
	if wake.Request.Task == (admission.Reference{}) || wake.Request.Cause != notice.TurnID || !strings.Contains(wake.Request.Prompt, "blocker_removed") || !strings.Contains(wake.Request.Prompt, "resolve_contested resume") || !strings.Contains(wake.Request.Prompt, "blocker unit dedupe is merged") {
		t.Fatalf("the wake lacks its condition, evidence or decision: %+v", wake.Request)
	}
	check := func(when string) {
		t.Helper()
		if w := wakes(); len(w) != 1 || w[0].Request.TurnID != wake.Request.TurnID || startedAttempts(w[0]) != 1 {
			t.Fatalf("%s: wakes %+v, want the one wake run once", when, w)
		}
		d, err := f.repository().TaskDelivery(wake.Request.Task)
		fixturekit.Must(t, err)
		if len(d.Requests()) != 1 {
			t.Fatalf("%s: the wake's delivery holds %d requests", when, len(d.Requests()))
		}
		if got := watch(); got.State != followUpFired && got.State != followUpObsolete || got.FiredTurn != wake.Request.TurnID {
			t.Fatalf("%s: the watch did not settle on its one wake: %+v", when, got)
		}
		if turns := managerTurns(); len(turns) != 2 {
			t.Fatalf("%s: the manager thread holds %d turns, want the notice and one wake", when, len(turns))
		}
	}
	quiet("after the wake", 2)
	check("after the wake")
	f.stop(t)
	f.start(t)
	quiet("after a full service restart", 2)
	check("after a full service restart")
}
