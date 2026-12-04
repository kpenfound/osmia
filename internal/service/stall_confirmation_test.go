package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestStallConfirmationClearsOnIncompleteProgressWaitAndTerminal(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"failed discovery", "failed scan before target", "failed required plan", "progress", "explained work", "terminal"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := newStallFixture(t, "", nil)
			w := f.watch("45m")
			f.clock.QuietFor(2 * time.Hour)
			if got := f.pass(t, w); len(got) != 0 {
				t.Fatalf("first scan raised %+v", got)
			}
			switch scenario {
			case "failed discovery":
				fixturekit.Must(t, f.repo.SetQuestionReadBoundary(func(config.WorkstreamID) error { return errors.New("read unavailable") }))
				f.clock.Advance(time.Minute)
				if err := w.Pass(context.Background()); err == nil {
					t.Fatal("failed discovery completed")
				}
				fixturekit.Must(t, f.repo.SetQuestionReadBoundary(nil))
			case "failed scan before target":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				f.clock.Advance(time.Minute)
				if err := w.Pass(ctx); err == nil {
					t.Fatal("canceled scan completed")
				}
			case "failed required plan":
				f.sealWorkstream(t, "# Spec\n", "invalid plan")
				f.clock.Advance(time.Minute)
				if err := w.Pass(context.Background()); err == nil {
					t.Fatal("invalid required plan completed")
				}
				f.sealWorkstreamRepair(t)
			case "progress":
				f.transition(t, "progress", trace.UnitSubject(stallUnit), UnitImplementing, UnitChecking, stallUnit, stallSeeder, f.clock.Now())
				f.pass(t, w)
				f.clock.Advance(time.Hour)
			case "explained work":
				f.queueTurn(t, stallUnit, f.clock.Now())
				if got := f.pass(t, w); len(got) != 0 {
					t.Fatalf("queued work raised %+v", got)
				}
				_, err := f.repo.CancelQueuedTurn(context.Background(), fixturekit.Stream, "mason_stall", "stall-turn", f.clock.Now(), stallActor, "task settled")
				fixturekit.Must(t, err)
			case "terminal":
				f.transition(t, "merged", trace.UnitSubject(stallUnit), UnitImplementing, UnitMerged, stallUnit, stallSeeder, f.clock.Now())
				if got := f.pass(t, w); len(got) != 0 {
					t.Fatalf("terminal progress raised %+v", got)
				}
				f.transition(t, "new-task", trace.UnitSubject(stallUnit), UnitMerged, UnitImplementing, stallUnit, stallSeeder, f.clock.Now())
				f.clock.Advance(time.Hour)
			}
			if got := f.pass(t, w); len(got) != 0 {
				t.Fatalf("first scan after reset raised %+v", got)
			}
			if got := f.pass(t, w); len(got) != 2 {
				t.Fatalf("second complete scan after reset raised %+v", got)
			}
		})
	}
}

func (f *stallFixture) sealWorkstreamRepair(t *testing.T) {
	t.Helper()
	documents, err := trace.Read[trace.Document](f.repo, fixturekit.Stream)
	fixturekit.Must(t, err)
	var repaired []trace.Document
	for _, doc := range documents {
		switch doc.ID {
		case "plan":
			doc.Content = `{"version":2,"units":[{"id":"u1","title":"Work","task":"Build","acceptance":["Works"],"criteria":["spec#1"]}]}`
		case "seal":
			var pin seal.Seal
			fixturekit.Must(t, json.Unmarshal([]byte(doc.Content), &pin))
			pin.Revision.Plan = 2
			data, err := seal.Encode(pin)
			fixturekit.Must(t, err)
			doc.Content = string(data)
		default:
			continue
		}
		doc.Revision++
		doc.At = f.clock.Now()
		repaired = append(repaired, doc)
	}
	fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), repaired))
}

func TestConcurrentStallCallbacksCountOneScan(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	w := f.watch("45m")
	f.clock.QuietFor(2 * time.Hour)
	scan := func() {
		t.Helper()
		var wg sync.WaitGroup
		for range 24 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := w.Pass(context.Background()); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	scan()
	if got := f.log.occurrences(); len(got) != 0 {
		t.Fatalf("callbacks confirmed one scan: %+v", got)
	}
	f.clock.Advance(time.Minute)
	scan()
	if got := f.log.occurrences(); len(got) != 2 {
		t.Fatalf("second distinct scan: %+v", got)
	}
	f.log.mu.Lock()
	defer f.log.mu.Unlock()
	if len(f.log.exits) != 2 {
		t.Fatalf("concurrent delivery count: %d", len(f.log.exits))
	}
}

func TestStallIdentitySurvivesIncidentalWritesAndRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStallFixture(t, "", nil)
	w := f.watch("45m")
	f.clock.QuietFor(2 * time.Hour)
	fixturekit.Must(t, w.Pass(ctx))
	h := f.stallDocument("unrelated", 1)
	h.At = f.clock.Now()
	fixturekit.Must(t, f.repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "tools/unrelated.json", Content: "{}"}}))
	f.clock.Advance(time.Minute)
	got := f.pass(t, w)
	if len(got) != 2 {
		t.Fatalf("incidental write broke confirmation: %+v", got)
	}
	for _, exit := range got {
		if exit.Task == nil || exit.Cause != exit.Task.Identity() {
			t.Fatalf("exit has no shared task identity: %+v", exit)
		}
		_, err := f.s.RouteExit(ctx, exit)
		fixturekit.Must(t, err)
	}
	asked := len(f.jev.TransitionRequests())
	original := f.repo
	fixturekit.Must(t, original.Close())
	reopened, err := trace.Open(f.s.current().Root, f.s.current().Project)
	fixturekit.Must(t, err)
	defer reopened.Close()
	f.repo = reopened
	for _, active := range f.s.projects {
		if active.id == reopened.Project() {
			active.repository = reopened
		}
	}
	f.s.stalls = stallClocks{}
	w = f.watch("45m")
	f.clock.Advance(time.Minute)
	if got := f.pass(t, w); len(got) != 0 {
		t.Fatalf("restart first scan raised %+v", got)
	}
	f.clock.Advance(time.Minute)
	if got := f.pass(t, w); len(got) != 0 {
		t.Fatalf("restart repeated a delivered decision: %+v", got)
	}
	if len(f.jev.TransitionRequests()) != asked {
		t.Fatal("restart repeated a judgment")
	}
	records, err := router.Records(reopened, fixturekit.Stream)
	fixturekit.Must(t, err)
	if len(records) != 2 {
		t.Fatalf("durable decisions: %+v", records)
	}
}

type stallTurns func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error)

func (f stallTurns) Run(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return f(ctx, p)
}

func TestQueuedStallRefreshSuppressesProgressBeforeAdviceAndExecution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStallFixture(t, "", nil)
	f.clock.QuietFor(2 * time.Hour)
	exit := f.confirm(t, f.watch("45m"))[execution.TriggerStalled]
	manager, err := f.repo.EnsureManager(ctx, fixturekit.Stream, f.clock.Now(), stallActor)
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "stall-request", Revision: 1, Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.clock.Now(), Actor: stallActor, Cause: exit.Cause}
	req := trace.TurnRequest{Header: h, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "stall", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Resolve the confirmed stall"}
	port := f.s.taskAdmission(f.repo)
	delivery, err := port.Reserve(ctx, *exit.Task, req)
	fixturekit.Must(t, err)
	_, err = port.Enqueue(ctx, delivery.Reference)
	fixturekit.Must(t, err)
	calls, advice := 0, 0
	runner := thread.Runner{Store: f.repo, Now: f.clock.Now, Assess: f.s.assessTurn(f.repo),
		Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" },
		Turns: stallTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			calls++
			return coreadapter.SessionResult{}, nil
		}),
	}
	f.transition(t, "progress", trace.UnitSubject(stallUnit), UnitImplementing, UnitChecking, stallUnit, stallSeeder, f.clock.Now())
	_, err = runner.RunNext(ctx, fixturekit.Stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: "/owned/manager", Scope: coreadapter.Scope{Turn: delivery.Request.TurnID}})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
		t.Fatalf("stale queued stall: %v", err)
	}
	th, err := f.repo.ManagerThread(fixturekit.Stream)
	fixturekit.Must(t, err)
	q := th.Turns[len(th.Turns)-1]
	if calls != 0 || advice != 0 || q.Response != nil || len(q.Attempts) != 0 || q.Status() != "suppressed" {
		t.Fatalf("stale escalation executed: calls %d advice %d turn %+v", calls, advice, q)
	}
}

func TestQueuedStallRouteRefreshesBeforeJudgment(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	f.clock.QuietFor(2 * time.Hour)
	exit := f.confirm(t, f.watch("45m"))[execution.TriggerStalled]
	f.queueTurn(t, stallUnit, f.clock.Now())
	_, err := f.s.RouteExit(context.Background(), exit)
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
		t.Fatalf("route admission: %v", err)
	}
	if len(f.jev.Requests()) != 0 {
		t.Fatal("stale queued exit invoked judgment")
	}
}

func TestCrossRepoChangeObservesOtherMemberWorkAndReadFailures(t *testing.T) {
	ctx := context.Background()
	f := newCrossRepoStall(t)
	c := lifecycle.WorkgroupChange{ID: "c1", Workgroup: f.g.ID, Host: f.g.Members[0], State: "drafting"}
	f.seedChange(t, c, 1, fixturekit.DemoStart)
	subject := lifecycle.WorkgroupChangeDocument(c.ID)
	f.clock.QuietFor(2 * time.Hour)
	if got := changeStalls(f.pass(t), subject); len(got) != 0 {
		t.Fatalf("first scan: %+v", got)
	}
	input, _ := json.Marshal(lifecycle.DeltaTurnInput{Address: fixturekit.Quiet, Change: c.ID, Role: intake.ArchitectRole, Agent: intake.ArchitectAgent, Tool: lifecycle.DeltaDraftTool})
	event := trace.EventID("other-member", "delta")
	op := coreadapter.Operation{ID: trace.OperationID(f.other.Project(), fixturekit.Quiet, event), Boundary: coreadapter.RunnerBoundary, Action: lifecycle.DeltaTurnAction, Input: input}
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, Revision: 1, ID: "member-delta", Project: f.other.Project(), Workstream: fixturekit.Quiet, At: fixturekit.DemoStart, Actor: stallActor, Cause: subject}
	_, err := f.other.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: "member-delta", To: "queued", Reason: "delta task"}, Events: []trace.Event{{ID: event, Kind: "operation", Body: "delta task", Operation: &op}}})
	fixturekit.Must(t, err)
	if got := changeStalls(f.confirm(t), subject); len(got) != 0 {
		t.Fatalf("other member's old queued work became a stall: %+v", got)
	}
	fixturekit.Must(t, f.other.Close())
	f.clock.Advance(time.Minute)
	if err := f.watch().Pass(ctx); err == nil {
		t.Fatal("unavailable member was a complete scan")
	}
	if got := changeStalls(f.log.occurrencesSlice(), subject); len(got) != 0 {
		t.Fatalf("failed member read delivered %+v", got)
	}
}

func (l *exitLog) occurrencesSlice() []router.Exit {
	var out []router.Exit
	for _, x := range l.occurrences() {
		out = append(out, x)
	}
	return out
}

func TestStallConfirmationResetsOnRuntimePause(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	cfg := f.s.current()
	store, _, err := runtime.Open(runtime.Inputs{Config: cfg, Workstreams: map[config.ProjectID][]config.WorkstreamID{f.repo.Project(): {fixturekit.Stream}}})
	fixturekit.Must(t, err)
	defer store.Close()
	f.s.store = store
	f.clock.QuietFor(2 * time.Hour)
	w := f.watch("45m")
	f.pass(t, w)
	target := runtime.Target{Scope: "workstream", Project: f.repo.Project(), Workstream: fixturekit.Stream}
	fixturekit.Must(t, store.SetPause(runtime.Pause{Target: target, Mode: "soft", Reason: "owner", Source: runtime.PauseOwner, SetAt: f.clock.Now()}))
	if got := f.pass(t, w); len(got) != 0 {
		t.Fatalf("pause raised %+v", got)
	}
	fixturekit.Must(t, store.ClearPause(target, runtime.PauseOwner))
	if got := f.pass(t, w); len(got) != 0 {
		t.Fatalf("pause retained confirmation: %+v", got)
	}
	if got := f.pass(t, w); len(got) != 2 {
		t.Fatalf("unexplained scans after pause: %+v", got)
	}
}

func TestChangeScopesRequireTwoCompleteMatchingScans(t *testing.T) {
	for _, cross := range []bool{false, true} {
		t.Run(map[bool]string{false: "same repository", true: "cross repository"}[cross], func(t *testing.T) {
			for _, request := range []bool{false, true} {
				t.Run(map[bool]string{false: "change", true: "amendment request"}[request], func(t *testing.T) {
					s, authority, g := workgroupFeedFixture(t, cross, 2)
					clock := &fixturekit.FixedClock{At: fixturekit.DemoStart}
					s.options.Reconciliation.Now = clock.Now
					source := s.projects[0].repository
					id := "c1"
					if request {
						_, err := trace.FileProjectAmendment(context.Background(), authority, trace.ProjectAmendment{Workgroup: g.ID, Origin: g.Members[len(g.Members)-1], Role: "mason", Requester: stallSeeder, Citations: []string{"spec#1"}, Change: "Change the contract", Reason: "contract mismatch"}, fixturekit.DemoStart)
						fixturekit.Must(t, err)
						id = "contract-1"
					} else {
						c := lifecycle.WorkgroupChange{ID: id, Workgroup: g.ID, Host: g.Members[0], State: "drafting"}
						data, err := json.Marshal(c)
						fixturekit.Must(t, err)
						h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: lifecycle.WorkgroupChangeDocument(id), Revision: 1, Project: authority.Project(), Workstream: g.Members[0], At: fixturekit.DemoStart, Actor: stallSeeder, Cause: "seed"}
						fixturekit.Must(t, authority.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: lifecycle.WorkgroupChangePath(id), Content: string(data)}}))
					}
					cfg := *s.current()
					cfg.Loop.StallAfter = "45m"
					log := &exitLog{}
					w := stallWatch{s: s, cfg: &cfg, repository: source, submit: log.submit}
					clock.QuietFor(2 * time.Hour)
					fixturekit.Must(t, w.Pass(context.Background()))
					if got := changeStalls(log.occurrencesSlice(), lifecycle.WorkgroupChangeDocument(id)); len(got) != 0 {
						t.Fatalf("first complete scan: %+v", got)
					}
					clock.Advance(time.Minute)
					fixturekit.Must(t, w.Pass(context.Background()))
					got := changeStalls(log.occurrencesSlice(), lifecycle.WorkgroupChangeDocument(id))
					if len(got) != 1 || got[0].Task == nil || got[0].Task.Target.Project != string(authority.Project()) || got[0].Task.Target.Workstream != string(g.Members[0]) {
						t.Fatalf("confirmed change authority: %+v", got)
					}
				})
			}
		})
	}
}

func TestReadyUnitsKeepCapacityAndDependencyWaitsQuiet(t *testing.T) {
	t.Parallel()
	t.Run("capacity", func(t *testing.T) {
		t.Parallel()
		f := newStallFixture(t, "", nil)
		f.sealWorkstream(t, "# Spec\n", "")
		f.transition(t, "ready", trace.UnitSubject(stallUnit), UnitImplementing, UnitReady, stallUnit, stallSeeder, fixturekit.DemoStart)
		w := f.watch("45m")
		w.cfg.Capacity.Masons = 0
		f.clock.QuietFor(3 * time.Hour)
		if got := f.confirm(t, w); len(got) != 0 {
			t.Fatalf("capacity wait became a stall: %+v", got)
		}
		w.cfg.Capacity.Masons = 1
		if got := f.pass(t, w); len(got) != 0 {
			t.Fatalf("capacity wait retained confirmation: %+v", got)
		}
		if got := f.pass(t, w); len(got) != 2 {
			t.Fatalf("unexplained ready work: %+v", got)
		}
	})
	t.Run("unit dependency", func(t *testing.T) {
		t.Parallel()
		f := newStallFixture(t, "", nil)
		f.sealWorkstream(t, "# Spec\n", `{"version":2,"units":[{"id":"u1","title":"Upstream","task":"Build","acceptance":["Works"],"criteria":["spec#1"]},{"id":"u2","title":"Dependent","task":"Build","depends_on":["u1"],"acceptance":["Works"],"criteria":["spec#1"]}]}`)
		f.transition(t, "dependent-ready", trace.UnitSubject("u2"), "", UnitReady, "u2", stallSeeder, fixturekit.DemoStart)
		f.clock.QuietFor(3 * time.Hour)
		f.confirm(t, f.watch("45m"))
		if got := f.exitsOf(fixturekit.Stream, trace.UnitSubject("u2")); len(got) != 0 {
			t.Fatalf("dependent ready unit: %+v", got)
		}
		if got := f.exitsOf(fixturekit.Stream, trace.UnitSubject(stallUnit)); len(got) != 1 {
			t.Fatalf("unexplained upstream: %+v", got)
		}
	})
}

func TestCrossRepoStallUsesSharedDeliveryIdentityAcrossRestart(t *testing.T) {
	ctx := context.Background()
	f := newCrossRepoStall(t)
	change := lifecycle.WorkgroupChange{ID: "c1", Workgroup: f.g.ID, Host: f.g.Members[0], State: "drafting"}
	f.seedChange(t, change, 1, fixturekit.DemoStart)
	f.clock.QuietFor(2 * time.Hour)
	exits := changeStalls(f.confirm(t), lifecycle.WorkgroupChangeDocument(change.ID))
	if len(exits) != 1 {
		t.Fatalf("confirmed change: %+v", exits)
	}
	task := *exits[0].Task
	manager, err := f.manager.ManagerThread(f.g.Members[0])
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "change-stall", Revision: 1, Project: f.manager.Project(), Workstream: f.g.Members[0], At: f.clock.Now(), Actor: stallActor, Cause: task.Cause}
	req := trace.TurnRequest{Header: h, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "change-stall", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Resolve this stall"}
	port := f.s.taskAdmission(f.manager)
	delivery, err := port.Reserve(ctx, task, req)
	fixturekit.Must(t, err)
	if delivery.Reference.Project != string(f.manager.Project()) || delivery.Reference.Workstream != string(f.g.Members[0]) {
		t.Fatalf("delivery authority: %+v", delivery.Reference)
	}
	f.s.stalls = stallClocks{}
	if _, err := port.Enqueue(ctx, delivery.Reference); err == nil {
		t.Fatal("restart authorized a stall without confirmation")
	}
	f.clock.Advance(time.Minute)
	if got := changeStalls(f.pass(t), lifecycle.WorkgroupChangeDocument(change.ID)); len(got) != 0 {
		t.Fatalf("first restart scan: %+v", got)
	}
	f.clock.Advance(time.Minute)
	exits = changeStalls(f.pass(t), lifecycle.WorkgroupChangeDocument(change.ID))
	if len(exits) != 1 || exits[0].Task.Identity() != task.Identity() {
		t.Fatalf("restart changed decision: %+v", exits)
	}
	for range 2 {
		recovered, err := port.Reserve(ctx, *exits[0].Task, req)
		fixturekit.Must(t, err)
		if recovered.Reference != delivery.Reference {
			t.Fatal("restart minted another delivery")
		}
		_, err = port.Enqueue(ctx, recovered.Reference)
		fixturekit.Must(t, err)
	}
	manager, err = f.manager.ManagerThread(f.g.Members[0])
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 || manager.Turns[0].Request.Task != delivery.Reference {
		t.Fatalf("logical delivery count: %+v", manager.Turns)
	}
}

func TestChangeJournalBookkeepingKeepsTheSameStallDecision(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	c := lifecycle.WorkgroupChange{ID: "c1", State: "drafting", Host: fixturekit.Stream}
	f.seedChange(t, c, 1, fixturekit.DemoStart)
	f.clock.QuietFor(2 * time.Hour)
	w := f.watch("45m")
	f.pass(t, w)
	f.seedChange(t, c, 2, f.clock.Now())
	f.clock.Advance(time.Minute)
	f.pass(t, w)
	exits := f.exitsOf(fixturekit.Stream, lifecycle.WorkgroupChangeDocument(c.ID))
	if len(exits) != 1 {
		t.Fatalf("unchanged journal write broke confirmation: %+v", exits)
	}
	_, err := f.s.RouteExit(context.Background(), exits[0])
	fixturekit.Must(t, err)
	f.seedChange(t, c, 3, f.clock.Now())
	f.clock.Advance(time.Minute)
	f.pass(t, w)
	if got := f.exitsOf(fixturekit.Stream, lifecycle.WorkgroupChangeDocument(c.ID)); len(got) != 0 {
		t.Fatalf("journal bookkeeping renewed a delivered decision: %+v", got)
	}
}
