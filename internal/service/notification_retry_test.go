package service

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type notificationRetryKit struct {
	*followUpKit
	s     *Service
	entry trace.OutboxEntry
	task  admission.Task
}

func newNotificationRetryKit(t *testing.T) *notificationRetryKit {
	t.Helper()
	ctx := context.Background()
	k := newFollowUpKit(t)
	s := notificationService(k)
	_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	entry := notificationTransition(t, k, trace.UnitSubject("review"), "contested", trace.NoticeKind)
	task, observed := s.notificationTask(ctx, k.repo, k.stream, entry)
	if observed.Disposition != admission.Actionable {
		t.Fatalf("contest is not actionable: %+v", observed)
	}
	return &notificationRetryKit{followUpKit: k, s: s, entry: entry, task: task}
}

func (k *notificationRetryKit) reference() admission.Reference {
	return admission.Reference{Project: string(k.repo.Project()), Workstream: string(k.stream), Delivery: k.task.Identity()}
}

func (k *notificationRetryKit) restart(t *testing.T) {
	t.Helper()
	k.reopen(t)
	k.s.projects[0].repository = k.repo
}

func (k *notificationRetryKit) pass(t *testing.T) {
	t.Helper()
	fixturekit.Must(t, notificationDeliverer(t, k.s, k.repo, k.repo).Pass(context.Background()))
}

func (k *notificationRetryKit) manager(t *testing.T) trace.Thread {
	t.Helper()
	th, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	return th
}

func (k *notificationRetryKit) delivery(t *testing.T) trace.TaskDelivery {
	t.Helper()
	d, err := k.repo.TaskDelivery(k.reference())
	fixturekit.Must(t, err)
	return d
}

func (k *notificationRetryKit) run(t *testing.T, failure string) trace.QueuedTurn {
	t.Helper()
	runner := thread.Runner{Store: k.repo, Now: k.now, Assess: k.s.assessTurn(k.repo), Turns: stallTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "session"}, FinalResponse: "Handled", IsError: failure != ""}, nil
	})}
	q, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	if err != nil && failure == "" {
		t.Fatal(err)
	}
	return q
}

func (k *notificationRetryKit) settled(t *testing.T) trace.OutboxEntry {
	t.Helper()
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	i := slices.IndexFunc(entries, func(e trace.OutboxEntry) bool { return e.Event.ID == k.entry.Event.ID })
	return entries[i]
}

func assertNotificationChain(t *testing.T, d trace.TaskDelivery, turns []trace.QueuedTurn) {
	t.Helper()
	requests := d.Requests()
	if len(requests) != len(turns) {
		t.Fatalf("%d reserved requests for %d queued turns: %+v", len(requests), len(turns), d)
	}
	seen := map[string]bool{}
	for i, q := range turns {
		if !reflect.DeepEqual(q.Request, requests[i]) || q.Request.Task != d.Reference || seen[q.Request.TurnID] || seen[q.Request.ID] {
			t.Fatalf("turn %d is not its distinct reserved request: %+v", i, q.Request)
		}
		seen[q.Request.TurnID], seen[q.Request.ID] = true, true
		if i > 0 && (q.Request.ParentTurn != turns[i-1].Request.TurnID || q.Request.Cause != turns[i-1].Response.ID) {
			t.Fatalf("turn %d does not follow the attempt before it: %+v", i, q.Request)
		}
	}
}

func TestNotificationRetriesExtendOneDelivery(t *testing.T) {
	t.Parallel()
	k := newNotificationRetryKit(t)
	for range events.MaxDeliveryFailures {
		k.pass(t)
		k.pass(t)
		if q := k.run(t, "provider unavailable"); q.Status() != "failed" {
			t.Fatalf("attempt ended %s", q.Status())
		}
		k.at = k.at.Add(time.Hour)
		k.restart(t)
		assertNotificationChain(t, k.delivery(t), k.manager(t).Turns)
	}
	for range 3 {
		k.pass(t)
		k.restart(t)
	}
	held := k.manager(t)
	if len(held.Turns) != events.MaxDeliveryFailures {
		t.Fatalf("held event has %d attempts", len(held.Turns))
	}
	if _, yes := events.Held(k.settled(t), held); !yes || k.settled(t).Acknowledged {
		t.Fatalf("event is not held after its failures: %+v", k.settled(t))
	}
	deliveries, err := k.repo.TaskDeliveries(k.stream)
	fixturekit.Must(t, err)
	if len(deliveries) != 1 {
		t.Fatalf("retries made %d logical deliveries", len(deliveries))
	}
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_owner", Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "owner-message"}, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "owner", Profile: held.Turns[0].Request.Profile, Prompt: "Try again."}
	_, err = k.s.enqueueOwnerTask(context.Background(), k.repo, req)
	fixturekit.Must(t, err)
	k.at = k.at.Add(time.Minute)
	k.run(t, "")
	k.at = k.at.Add(time.Hour)
	k.pass(t)
	if q := k.run(t, ""); q.Request.Task != k.reference() || q.Status() != "idle" {
		t.Fatalf("owner answer did not resume the same delivery: %+v", q)
	}
	k.pass(t)
	k.pass(t)
	if !k.settled(t).Acknowledged || len(k.manager(t).Turns) != events.MaxDeliveryFailures+2 {
		t.Fatalf("resumed delivery did not settle once: %+v", k.settled(t))
	}
}

func TestNotificationClaimRecoversBeforeEnqueueAcrossRestart(t *testing.T) {
	for _, attempt := range []string{"root", "retry"} {
		for _, reserved := range []bool{false, true} {
			name := attempt + "/claimed"
			if reserved {
				name = attempt + "/reserved"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				k := newNotificationRetryKit(t)
				want := 1
				if attempt == "retry" {
					k.pass(t)
					k.run(t, "provider unavailable")
					k.at = k.at.Add(time.Minute)
					want = 2
				}
				stopped := errors.New("service stopped before enqueue")
				d, err := events.New(k.repo, events.Options{Now: k.now, Profile: func() (coreadapter.Profile, error) {
					return coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, nil
				}, Observe: func(ctx context.Context, stream config.WorkstreamID, entry trace.OutboxEntry) (admission.Task, admission.Assessment) {
					return k.s.notificationTask(ctx, k.repo, stream, entry)
				}, Enqueue: func(ctx context.Context, target *trace.Repository, task admission.Task, req trace.TurnRequest) error {
					if reserved {
						if want == 1 {
							req.ID, req.TurnID = "", ""
						} else {
							last := k.manager(t).Turns[0]
							req.Task, req.Cause, req.ParentTurn = k.reference(), last.Response.ID, last.Request.TurnID
						}
						_, err := k.s.taskAdmission(target).Reserve(ctx, task, req)
						fixturekit.Must(t, err)
					}
					return stopped
				}})
				fixturekit.Must(t, err)
				if err := d.Pass(ctx); !errors.Is(err, stopped) {
					t.Fatalf("pass ended with %v", err)
				}
				var accepted []trace.TurnRequest
				if reserved {
					accepted = k.delivery(t).Requests()
				}
				for range 2 {
					k.at = k.at.Add(2 * time.Minute)
					k.restart(t)
					k.pass(t)
					k.pass(t)
				}
				th := k.manager(t)
				if len(th.Turns) != want {
					t.Fatalf("recovery queued %d turns, want %d: %+v", len(th.Turns), want, th.Turns)
				}
				got := k.delivery(t)
				assertNotificationChain(t, got, th.Turns)
				if reserved && !reflect.DeepEqual(got.Requests(), accepted) {
					t.Fatalf("recovery replaced the reserved request: %+v want %+v", got.Requests(), accepted)
				}
				k.run(t, "")
				k.pass(t)
				k.pass(t)
				if !k.settled(t).Acknowledged || len(k.manager(t).Turns) != want {
					t.Fatalf("recovered delivery did not settle once: %+v", k.settled(t))
				}
			})
		}
	}
}

func TestNotificationRetryKeepsTheFirstReservedContinuation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newNotificationRetryKit(t)
	k.pass(t)
	root := k.run(t, "provider unavailable")
	recovery := root.Request
	recovery.ID, recovery.TurnID = "request_manager-recover-1", "manager-recover-1"
	recovery.Actor, recovery.Cause, recovery.ParentTurn = recoveryActor, root.Response.ID, root.Request.TurnID
	_, err := k.s.taskAdmission(k.repo).Reserve(ctx, k.task, recovery)
	fixturekit.Must(t, err)
	k.at = k.at.Add(time.Hour)
	k.restart(t)
	k.pass(t)
	k.pass(t)
	th := k.manager(t)
	if len(th.Turns) != 2 || th.Turns[1].Request.TurnID != recovery.TurnID {
		t.Fatalf("retry displaced the reserved recovery: %+v", th.Turns)
	}
	assertNotificationChain(t, k.delivery(t), th.Turns)
}

func TestConcurrentNotificationRetriesQueueOneContinuation(t *testing.T) {
	t.Parallel()
	k := newNotificationRetryKit(t)
	k.pass(t)
	k.run(t, "provider unavailable")
	k.at = k.at.Add(time.Hour)
	errs := make(chan error, 4)
	for range cap(errs) {
		d := notificationDeliverer(t, k.s, k.repo, k.repo)
		go func() { errs <- d.Pass(context.Background()) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil && !errors.Is(err, trace.ErrConflict) {
			t.Fatal(err)
		}
	}
	k.pass(t)
	th := k.manager(t)
	if len(th.Turns) != 2 {
		t.Fatalf("concurrent passes queued %d turns", len(th.Turns))
	}
	assertNotificationChain(t, k.delivery(t), th.Turns)
}

func TestNotificationRetryFollowsCurrentEvidence(t *testing.T) {
	for _, evidence := range []string{"unknown", "obsolete"} {
		t.Run(evidence, func(t *testing.T) {
			t.Parallel()
			k := newNotificationRetryKit(t)
			k.pass(t)
			k.run(t, "provider unavailable")
			k.at = k.at.Add(time.Hour)
			before, reserved := k.manager(t).Turns, k.delivery(t).Requests()
			projects := k.s.projects
			if evidence == "unknown" {
				k.s.projects = nil
			} else {
				notificationTransition(t, k.followUpKit, trace.UnitSubject("review"), UnitImplementing, trace.ProgressKind)
			}
			for range 3 {
				k.pass(t)
				k.at = k.at.Add(2 * time.Minute)
			}
			if after := k.manager(t).Turns; !reflect.DeepEqual(after, before) || !reflect.DeepEqual(k.delivery(t).Requests(), reserved) {
				t.Fatalf("%s evidence spent a retry: %+v", evidence, after)
			}
			if evidence == "obsolete" {
				if !k.settled(t).Acknowledged {
					t.Fatal("obsolete event did not settle")
				}
				return
			}
			k.s.projects = projects
			k.restart(t)
			k.pass(t)
			k.run(t, "")
			k.pass(t)
			th := k.manager(t)
			if len(th.Turns) != 2 || !k.settled(t).Acknowledged {
				t.Fatalf("observed retry did not complete once: %+v", th.Turns)
			}
			assertNotificationChain(t, k.delivery(t), th.Turns)
		})
	}
}
