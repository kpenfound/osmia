package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func notificationService(k *followUpKit) *Service {
	s := &Service{projects: []*activeProject{{id: k.project.ID, repository: k.repo}}}
	s.options.Reconciliation.Now = k.now
	return s
}

func notificationDeliverer(t *testing.T, s *Service, repo *trace.Repository, target *trace.Repository) *events.Deliverer {
	t.Helper()
	d, err := events.New(repo, events.Options{Now: s.now,
		Profile: func() (coreadapter.Profile, error) {
			return coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, nil
		},
		Observe: func(ctx context.Context, stream config.WorkstreamID, entry trace.OutboxEntry) (admission.Task, admission.Assessment) {
			return s.notificationTask(ctx, repo, stream, entry)
		}, Enqueue: s.enqueueNotification,
		ManagerTarget: func(context.Context, config.WorkstreamID) (*trace.Repository, func(), error) {
			return target, func() {}, nil
		},
	})
	fixturekit.Must(t, err)
	return d
}

func notificationTransition(t *testing.T, k *followUpKit, subject, to, kind string) trace.OutboxEntry {
	t.Helper()
	state, err := k.repo.Workflow(k.stream, subject)
	fixturekit.Must(t, err)
	id := fmt.Sprintf("%s-%d", subject, state.Version+1)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: serviceActor, Cause: "test"}
	if unit, ok := strings.CutPrefix(subject, "unit-"); ok {
		h.Unit = unit
	}
	_, err = k.repo.Transact(context.Background(), trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: subject, From: state.Value, To: to, Reason: "recorded evidence"}, Events: []trace.Event{{ID: trace.EventID(id, "notice"), Kind: kind, Body: "Inspect this observation"}}})
	fixturekit.Must(t, err)
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if entry.TransitionID == id {
			return entry
		}
	}
	t.Fatal("notification transition has no outbox entry")
	return trace.OutboxEntry{}
}

func TestNotificationsAdmitOnlyOutstandingDecisions(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	s := notificationService(k)
	ctx := context.Background()
	_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	notificationTransition(t, k, "unit-routine", "implementing", trace.NoticeKind)
	notificationTransition(t, k, "memory-watch", "changed", trace.NoticeKind)
	notificationTransition(t, k, "unit-progress", "checking", trace.ProgressKind)
	unknown := notificationTransition(t, k, delivery.FinalReviewSubject, "reviewed-1", trace.NoticeKind)
	for range 3 {
		fixturekit.Must(t, d.Pass(ctx))
	}
	manager, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 0 {
		t.Fatalf("observations queued manager turns: %+v", manager.Turns)
	}
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if entry.Event.ID == unknown.Event.ID {
			if entry.Acknowledged || len(entry.History) != 0 {
				t.Fatalf("unknown evidence was consumed: %+v", entry)
			}
		} else if !entry.Acknowledged {
			t.Fatalf("routine evidence did not settle: %+v", entry)
		}
	}
	notificationTransition(t, k, trace.UnitSubject("review"), "contested", trace.NoticeKind)
	fixturekit.Must(t, d.Pass(ctx))
	fixturekit.Must(t, d.Pass(ctx))
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 || manager.Turns[0].Request.Task == (admission.Reference{}) {
		t.Fatalf("outstanding decision has no unique durable delivery: %+v", manager.Turns)
	}
	if prompt := manager.Turns[0].Request.Prompt; !strings.Contains(prompt, "Required decision: resolve contested unit review") || !strings.Contains(prompt, "Current evidence:") || !strings.Contains(prompt, "unit-review") {
		t.Fatalf("decision prompt lacks current task evidence: %s", prompt)
	}
	k.unit(t, "review", UnitImplementing)
	model := watchModel()
	advice := 0
	runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo), Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string {
		advice++
		return ""
	}}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "stale")})
	if !errors.Is(err, trace.ErrNoTurn) {
		var blocked *admission.Blocked
		if !errors.As(err, &blocked) {
			t.Fatal(err)
		}
	}
	if len(model.Calls()) != 0 || advice != 0 {
		t.Fatalf("stale decision invoked model=%d advice=%d", len(model.Calls()), advice)
	}
	notificationTransition(t, k, trace.UnitSubject("later"), "contested", trace.NoticeKind)
	fixturekit.Must(t, d.Pass(ctx))
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "valid")})
	fixturekit.Must(t, err)
	if len(model.Calls()) != 1 || advice != 1 {
		t.Fatalf("later decision model=%d advice=%d", len(model.Calls()), advice)
	}
	fixturekit.Must(t, d.Pass(ctx))
	k.reopen(t)
	s.projects[0].repository = k.repo
	d = notificationDeliverer(t, s, k.repo, k.repo)
	fixturekit.Must(t, d.Pass(ctx))
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 2 || manager.Turns[0].Admission == nil || manager.Turns[0].Response != nil {
		t.Fatalf("suppression or restart duplicated decision: %+v", manager.Turns)
	}
}

func TestNotificationReservationRecoversConcurrentObservers(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	s := notificationService(k)
	ctx := context.Background()
	manager, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	entry := notificationTransition(t, k, trace.UnitSubject("review"), "contested", trace.NoticeKind)
	task, observed := s.notificationTask(ctx, k.repo, k.stream, entry)
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: events.Actor, Cause: entry.TransitionID},
		AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, Profile: coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, Prompt: "Resolve the contest"}
	_, err = k.repo.ReserveTaskDelivery(ctx, task, observed, req)
	fixturekit.Must(t, err)
	k.reopen(t)
	s.projects[0].repository = k.repo
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			failures <- notificationDeliverer(t, s, k.repo, k.repo).Pass(ctx)
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		fixturekit.Must(t, err)
	}
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 || manager.Turns[0].Request.Task.Delivery != task.Identity() {
		t.Fatalf("reservation replay changed logical delivery: %+v", manager.Turns)
	}
}

func TestLegacyNotificationsSettleBeforeLaterOwnerInput(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	s := notificationService(k)
	ctx := context.Background()
	manager, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	entry := notificationTransition(t, k, "memory-watch", "changed", trace.NoticeKind)
	token := "legacy-notification"
	_, err = k.repo.Claim(ctx, k.stream, entry.Event.ID, token, events.Actor.ID, k.at, time.Minute)
	fixturekit.Must(t, err)
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "legacy-request", Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: events.Actor, Cause: entry.TransitionID},
		AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: events.TurnID(token), Profile: coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, Prompt: "Inspect changed handles"}
	_, err = k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	req.ID, req.TurnID, req.Actor, req.Cause = "owner-request", "owner-message", ownerActor, "owner-message"
	_, err = k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	model := watchModel()
	runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	fixturekit.Must(t, err)
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(model.Calls()) != 1 || manager.Turns[0].Admission == nil || manager.Turns[0].Response != nil || manager.Turns[1].Response == nil {
		t.Fatalf("legacy settlement obstructed owner input: %+v, calls=%d", manager.Turns, len(model.Calls()))
	}
}

func TestNotificationUsesSharedManagerAcrossMemberObservers(t *testing.T) {
	for _, cross := range []bool{false, true} {
		t.Run(fmt.Sprint(cross), func(t *testing.T) {
			s, manager, group := workgroupFeedFixture(t, cross, 2)
			ctx := context.Background()
			now := fixturekit.DemoStart.Add(time.Minute)
			s.options.Reconciliation.Now = func() time.Time { return now }
			source := s.projects[0].repository
			stream := fixturekit.Stream
			state, err := source.Workflow(stream, trace.UnitSubject("decision"))
			fixturekit.Must(t, err)
			h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "shared-contest", Revision: 1, Project: source.Project(), Workstream: stream, Unit: "decision", At: now, Actor: serviceActor, Cause: "review"}
			_, err = source.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: trace.UnitSubject("decision"), From: state.Value, To: UnitContested, Reason: "review needs a decision"}, Events: []trace.Event{trace.Notice(h.ID, "unit", "Resolve the contested review")}})
			fixturekit.Must(t, err)
			for range 3 {
				fixturekit.Must(t, notificationDeliverer(t, s, source, manager).Pass(ctx))
			}
			th, err := manager.ManagerThread(group.Members[0])
			fixturekit.Must(t, err)
			if len(th.Turns) != 1 || th.Turns[0].Request.Workstream != group.Members[0] {
				t.Fatalf("member observation missed shared manager: %+v", th)
			}
			reserved, err := manager.TaskDelivery(th.Turns[0].Request.Task)
			fixturekit.Must(t, err)
			if reserved.Task.Target.Project != string(source.Project()) || reserved.Task.Target.Workstream != string(stream) || reserved.Reference.Project != string(manager.Project()) {
				t.Fatalf("source and shared delivery authority changed: %+v", reserved)
			}
			model := watchModel()
			runner := thread.Runner{Store: manager, Now: s.now, Turns: model, Assess: s.assessTurn(manager)}
			_, err = runner.RunNext(ctx, group.Members[0], trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "shared")})
			fixturekit.Must(t, err)
			fixturekit.Must(t, notificationDeliverer(t, s, source, manager).Pass(ctx))
			if len(model.Calls()) != 1 {
				t.Fatalf("shared decision invoked %d models", len(model.Calls()))
			}
		})
	}
}

func TestConfirmedStallRoutesThroughNotificationAdmission(t *testing.T) {
	ctx := context.Background()
	f := newCrossRepoStall(t)
	change := lifecycle.WorkgroupChange{ID: "notification-stall", Workgroup: f.g.ID, Host: f.g.Members[0], State: "drafting"}
	f.seedChange(t, change, 1, fixturekit.DemoStart)
	f.clock.QuietFor(2 * time.Hour)
	exits := changeStalls(f.confirm(t), lifecycle.WorkgroupChangeDocument(change.ID))
	if len(exits) != 1 {
		t.Fatalf("confirmed exits: %+v", exits)
	}
	_, err := f.s.router.Route(ctx, exits[0])
	fixturekit.Must(t, err)
	d := notificationDeliverer(t, f.s, f.repo, f.manager)
	for range 3 {
		fixturekit.Must(t, d.Pass(ctx))
	}
	manager, err := f.manager.ManagerThread(f.g.Members[0])
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 || manager.Turns[0].Request.Task.Delivery != exits[0].Task.Identity() {
		t.Fatalf("confirmed stall lost shared delivery: %+v", manager.Turns)
	}
	model := watchModel()
	runner := thread.Runner{Store: f.manager, Now: f.s.now, Turns: model, Assess: f.s.assessTurn(f.manager)}
	_, err = runner.RunNext(ctx, f.g.Members[0], trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "stall")})
	fixturekit.Must(t, err)
	fixturekit.Must(t, d.Pass(ctx))
	fixturekit.Must(t, notificationDeliverer(t, f.s, f.other, f.manager).Pass(ctx))
	manager, err = f.manager.ManagerThread(f.g.Members[0])
	fixturekit.Must(t, err)
	if len(model.Calls()) != 1 || len(manager.Turns) != 1 {
		t.Fatalf("member observations repeated stall delivery: model=%d turns=%d", len(model.Calls()), len(manager.Turns))
	}
}

func TestNotificationDeliveryRetainsFailureBoundsAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	s := notificationService(k)
	_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	entry := notificationTransition(t, k, trace.UnitSubject("review"), "contested", trace.NoticeKind)
	task, _ := s.notificationTask(ctx, k.repo, k.stream, entry)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	for n := range events.MaxDeliveryFailures {
		fixturekit.Must(t, d.Pass(ctx))
		q, err := k.repo.ClaimTurn(ctx, k.stream, trace.Manager, fmt.Sprintf("failure-%d", n), filepath.Join(t.TempDir(), "failed"), k.at)
		fixturekit.Must(t, err)
		if q.Request.Task.Delivery != task.Identity() {
			t.Fatalf("retry changed delivery: %+v", q.Request)
		}
		h := q.Request.Header
		h.Schema, h.ID = "osmia.trace.turn-response", trace.EventID(q.Request.ID, "response")
		fixturekit.Must(t, k.repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: h, AgentID: trace.Manager, ThreadID: q.Request.ThreadID, TurnID: q.Request.TurnID, RequestID: q.Request.ID, RequestRevision: q.Request.Revision, Failure: "provider unavailable", Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "failed"}, SessionDirectory: q.Claim.SessionDirectory, StartedAt: q.Claim.At, IsError: true}}))
		fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, trace.Manager, q.Request.TurnID, q.Claim.Token, k.at))
		k.at = k.at.Add(time.Hour)
		k.reopen(t)
		s.projects[0].repository = k.repo
		d = notificationDeliverer(t, s, k.repo, k.repo)
	}
	for range 2 {
		fixturekit.Must(t, d.Pass(ctx))
	}
	manager, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != events.MaxDeliveryFailures {
		t.Fatalf("restart reset failure bounds: %+v", manager.Turns)
	}
}

func TestWatchAndNotificationShareOneOutstandingDecision(t *testing.T) {
	for _, first := range []string{"watch", "notification", "concurrent"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.contestWatch(t, "task_result")
			s := notificationService(k)
			notificationTransition(t, k, trace.UnitSubject("upload"), UnitContested, trace.NoticeKind)
			d := notificationDeliverer(t, s, k.repo, k.repo)
			if first == "concurrent" {
				f := followUps{now: k.now, profile: followUpProfile}
				errs := make(chan error, 2)
				go func() { errs <- d.Pass(context.Background()) }()
				go func() { errs <- f.pass(context.Background(), k.repo, []config.WorkstreamID{k.stream}) }()
				for range 2 {
					fixturekit.Must(t, <-errs)
				}
			} else if first == "watch" {
				k.pass(t)
				fixturekit.Must(t, d.Pass(context.Background()))
			} else {
				fixturekit.Must(t, d.Pass(context.Background()))
				k.pass(t)
			}
			th, err := k.repo.ManagerThread(k.stream)
			fixturekit.Must(t, err)
			if len(th.Turns) != 2 {
				t.Fatalf("one owner input and one decision expected: %+v", th.Turns)
			}
			model := watchModel()
			runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
			_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
			fixturekit.Must(t, err)
			k.pass(t)
			fixturekit.Must(t, d.Pass(context.Background()))
			th, err = k.repo.ManagerThread(k.stream)
			fixturekit.Must(t, err)
			if len(th.Turns) != 2 || len(model.Calls()) != 1 {
				t.Fatalf("unchanged decision repeated: turns=%d models=%d", len(th.Turns), len(model.Calls()))
			}
		})
	}
}

func TestNotificationUnknownEvidenceAllowsOwnerThenSameDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	s := notificationService(k)
	manager, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	notificationTransition(t, k, trace.FeatureSubject, AssembledState, trace.ProgressKind)
	notificationTransition(t, k, delivery.FinalReviewSubject, "failed-1", trace.NoticeKind)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	fixturekit.Must(t, d.Pass(ctx))
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 0 {
		t.Fatal("incomplete final evidence queued a manager")
	}
	content, err := json.Marshal(delivery.FinalReport{Review: 1, Outcome: "failed", Failure: "review could not complete", Commit: "reviewed-commit"})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: delivery.FinalReportDocument, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: serviceActor, Cause: "final-read"}
	fixturekit.Must(t, k.repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: delivery.FinalReportPath, Content: string(content)}}))
	fixturekit.Must(t, d.Pass(ctx))
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 {
		t.Fatalf("complete final evidence did not deliver: %+v", manager.Turns)
	}
	ref := manager.Turns[0].Request.Task
	req := manager.Turns[0].Request
	req.ID, req.TurnID, req.Task, req.Actor, req.Cause = "new-owner", "owner-message", admission.Reference{}, ownerActor, "owner-message"
	_, err = k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	s.projects = nil
	calls := 0
	runner := thread.Runner{Store: k.repo, Now: k.now, Assess: s.assessTurn(k.repo), Turns: stallTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		calls++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "session"}, FinalResponse: "Handled"}, nil
	})}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "owner")})
	fixturekit.Must(t, err)
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if calls != 1 || manager.Turns[0].Admission == nil || manager.Turns[0].Admission.Assessment.Disposition != admission.Unknown || len(manager.Turns[0].Attempts) != 0 || manager.Turns[1].Response == nil {
		t.Fatalf("unknown notification obstructed owner or spent retry: %+v", manager.Turns)
	}
	k.reopen(t)
	s.projects = []*activeProject{{id: k.project.ID, repository: k.repo}}
	k.at = k.at.Add(2 * time.Minute)
	runner.Store, runner.Assess = k.repo, s.assessTurn(k.repo)
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "notification")})
	fixturekit.Must(t, err)
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if calls != 2 || len(manager.Turns) != 2 || manager.Turns[0].Request.Task != ref || manager.Turns[0].Response == nil {
		t.Fatalf("reobservation changed logical delivery: calls=%d %+v", calls, manager.Turns)
	}
}
