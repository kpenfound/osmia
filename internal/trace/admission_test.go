package trace

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
)

func TestFinalStartSuppressionIsAtomicAndClaimOwned(t *testing.T) {
	for _, boundary := range []string{boundaryBeforeCommit, boundaryCommitted} {
		t.Run(boundary, func(t *testing.T) {
			r, root, p, _ := newThread(t)
			ctx := context.Background()
			enqueue(t, r, "one")
			enqueue(t, r, "two")
			q := claimTurn(t, r, "claim")
			attempt := TurnAttempt{Number: 1, Profile: q.Request.Profile, Path: "replay", Reason: "authorized task", At: at}
			if err := r.RecordAttempt(ctx, streamID, "mason", "one", "claim", attempt); err != nil {
				t.Fatal(err)
			}
			observation := admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "task retired"}
			if _, err := r.SettleUnstartedTurnAdmission(ctx, streamID, "mason", "one", "wrong-token", observation, at); !errors.Is(err, ErrClaim) {
				t.Fatalf("competing observer changed a live claim: %v", err)
			}
			s := mustScoped(t, r, streamID)
			injected := errors.New("interrupted settlement")
			s.failPublication = func(step string) error {
				if step == boundary {
					return injected
				}
				return nil
			}
			if _, err := r.SettleUnstartedTurnAdmission(ctx, streamID, "mason", "one", "claim", observation, at); !errors.Is(err, injected) {
				t.Fatalf("interruption: %v", err)
			}
			s.failPublication = nil
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(root, p)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			thread := mustThread(t, reopened)
			committed := boundary == boundaryCommitted
			first := thread.Turns[0]
			if committed != (first.Admission != nil) || committed != (first.Attempts[0].Admission != nil) || first.Response != nil {
				t.Fatalf("partial admission settlement: %+v", thread)
			}
			if committed {
				next, err := reopened.ClaimTurn(ctx, streamID, "mason", "next", "/owned/next", at.Add(time.Second))
				if err != nil || next.Request.TurnID != "two" {
					t.Fatalf("suppressed turn obstructed successor: %+v %v", next, err)
				}
			} else if first.Claim == nil || first.Attempts[0].Result != nil || thread.Active != "one" {
				t.Fatalf("ambiguous invocation lost its claim: %+v", thread)
			}
		})
	}
}

func TestCancellingDeferredWorkSettlesWithoutAnAgentResponse(t *testing.T) {
	r, _, _, _ := newThread(t)
	ctx := context.Background()
	enqueue(t, r, "one")
	claimTurn(t, r, "claim")
	if _, err := r.SettleTurnAdmission(ctx, streamID, "mason", "one", "claim", admission.Assessment{Disposition: admission.Unknown, Explanation: "authority unavailable"}, at); err != nil {
		t.Fatal(err)
	}
	n, err := r.CancelTurns(ctx, streamID, at.Add(time.Second), Actor{Kind: "owner", ID: "local"}, "work cancelled")
	if err != nil || n != 1 {
		t.Fatalf("cancellation: %d %v", n, err)
	}
	th := mustThread(t, r)
	if th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil || th.Active != "" {
		t.Fatalf("deferred work became an agent response: %+v", th)
	}
}

func authorizedTask() admission.Task {
	return admission.Task{Family: "workflow", Key: "unit/u1/implementation", Target: admission.Target{Project: string(projectID), Workstream: string(streamID), Kind: "unit", ID: "u1"}, Cause: "implementing-transition", Decision: "implementation-report", Evidence: []admission.Evidence{{Ref: "assignment", Version: "1"}, {Ref: "state", Version: "2"}}}
}

func TestTaskDeliveryConcurrentReservationAndRestart(t *testing.T) {
	r, root, p, _ := newThread(t)
	ctx := context.Background()
	task := authorizedTask()
	observed := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
	const count = 12
	results, errs := make(chan TaskDelivery, count), make(chan error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			req := threadRequest("one")
			req.Prompt = string(rune('a' + i))
			delivery, err := r.ReserveTaskDelivery(ctx, task, observed, req)
			results <- delivery
			errs <- err
		})
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first TaskDelivery
	for result := range results {
		if first.Reference.Delivery == "" {
			first = result
		}
		if !reflect.DeepEqual(first, result) {
			t.Fatalf("competing logical deliveries: %+v %+v", first, result)
		}
	}
	if len(mustThread(t, r).Turns) != 0 {
		t.Fatal("reservation enqueued work before recovery")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root, p)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	deliveries, err := reopened.TaskDeliveries(streamID)
	if err != nil || len(deliveries) != 1 || !reflect.DeepEqual(deliveries[0], first) {
		t.Fatalf("restart reservations: %+v %v", deliveries, err)
	}
	for range count {
		wg.Go(func() {
			_, err := reopened.EnqueueTurn(ctx, first.Request)
			if err != nil {
				t.Errorf("enqueue recovery: %v", err)
			}
		})
	}
	wg.Wait()
	repeated := task
	repeated.Cause = "missed-event-recovery"
	repeated.Evidence = []admission.Evidence{task.Evidence[1], task.Evidence[0]}
	reused, err := reopened.ReserveTaskDelivery(ctx, repeated, observed, threadRequest("two"))
	if err != nil || reused.Reference != first.Reference {
		t.Fatalf("observation bookkeeping minted a delivery: %+v %v", reused, err)
	}
	thread := mustThread(t, reopened)
	if len(thread.Turns) != 1 || thread.Turns[0].Request.Task != first.Reference {
		t.Fatalf("duplicate delivery: %+v", thread)
	}
	task.Evidence[0].Version = "2"
	changed, err := reopened.ReserveTaskDelivery(ctx, task, admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}, threadRequest("two"))
	if err != nil || changed.Reference == first.Reference {
		t.Fatalf("relevant evidence identity: %+v %v", changed, err)
	}
}

func TestSuppressedDeliveryCannotBeReopenedByAnOlderObserver(t *testing.T) {
	r, _, _, _ := newThread(t)
	task := authorizedTask()
	actionable := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
	delivery, err := r.ReserveTaskDelivery(context.Background(), task, actionable, threadRequest("one"))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RecordTaskObservation(context.Background(), delivery.Reference, admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "decision settled"}, at); err != nil {
		t.Fatal(err)
	}
	var blocked *admission.Blocked
	if err := r.RecordTaskObservation(context.Background(), delivery.Reference, actionable, at); !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
		t.Fatalf("stale observer reopened suppressed delivery: %v", err)
	}
}

func TestTaskDeliveryCommitInterruptionRecoversOneReservation(t *testing.T) {
	for _, boundary := range []string{boundaryBeforeCommit, boundaryCommitted} {
		t.Run(boundary, func(t *testing.T) {
			r, root, p, _ := newThread(t)
			s := mustScoped(t, r, streamID)
			ctx := context.Background()
			injected := errors.New("interrupted")
			s.failPublication = func(step string) error {
				if step == boundary {
					return injected
				}
				return nil
			}
			task := authorizedTask()
			observation := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
			if _, err := r.ReserveTaskDelivery(ctx, task, observation, threadRequest("one")); !errors.Is(err, injected) {
				t.Fatalf("interruption: %v", err)
			}
			s.failPublication = nil
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(root, p)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			delivery, err := reopened.ReserveTaskDelivery(ctx, task, observation, threadRequest("one"))
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := reopened.EnqueueTurn(ctx, delivery.Request); err != nil {
					t.Fatal(err)
				}
			}
			if len(mustThread(t, reopened).Turns) != 1 {
				t.Fatal("crash recovery duplicated delivery")
			}
		})
	}
}

func TestTaskDeliveryRejectsAbsentIncompleteAndObsoleteEvidence(t *testing.T) {
	r, _, _, _ := newThread(t)
	task := authorizedTask()
	for _, assessment := range []admission.Assessment{
		{}, {Disposition: admission.Unknown}, {Disposition: admission.Obsolete, Complete: true},
		{Disposition: admission.Pending, Complete: true},
		{Disposition: admission.Actionable, Complete: false, Evidence: task.Evidence},
		{Disposition: admission.Actionable, Complete: true},
	} {
		if _, err := r.ReserveTaskDelivery(context.Background(), task, assessment, threadRequest("one")); err == nil {
			t.Fatalf("unauthorized assessment: %+v", assessment)
		}
	}
	reservations, err := r.TaskDeliveries(streamID)
	if err != nil || len(reservations) != 0 {
		t.Fatalf("unauthorized deliveries: %+v %v", reservations, err)
	}
}
