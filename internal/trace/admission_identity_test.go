package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
)

func reserveIdentity(t *testing.T, r *Repository, req TurnRequest) TaskDelivery {
	t.Helper()
	task := authorizedTask()
	d, err := r.ReserveTaskDelivery(context.Background(), task, admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}, req)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTaskDeliveryPreservesProducerPinsAndRejectsRebinding(t *testing.T) {
	t.Parallel()
	r, _, _, _ := newThread(t)
	ctx := context.Background()
	req := threadRequest("mason-u1-1")
	first := reserveIdentity(t, r, req)
	if first.Request.TurnID != req.TurnID || first.Request.ID != req.ID || first.Request.Cause != req.Cause || !first.PinnedIDs {
		t.Fatalf("producer identity lost: %+v", first)
	}
	replay := reserveIdentity(t, r, req)
	if !reflect.DeepEqual(first, replay) {
		t.Fatalf("original request changed: %+v", replay)
	}
	task := authorizedTask()
	observed := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
	other := threadRequest("mason-u1-2")
	if _, err := r.ReserveTaskDelivery(ctx, task, observed, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("a different root rebound authority: %v", err)
	}
	task.Key = "other-unit"
	if _, err := r.ReserveTaskDelivery(ctx, task, observed, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same request rebound to another task: %v", err)
	}
	req.Task = first.Reference
	req.Task.Delivery = "different-delivery"
	if _, err := r.ReserveTaskDelivery(ctx, authorizedTask(), observed, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("a foreign reference rebound authority: %v", err)
	}
}

func TestTaskDeliveryGeneratedAndHistoricalReservationsKeepTheirRequest(t *testing.T) {
	t.Parallel()
	for _, historical := range []bool{false, true} {
		t.Run(fmt.Sprint(historical), func(t *testing.T) {
			r, _, _, _ := newThread(t)
			req := threadRequest("producer")
			req.ID, req.TurnID = "", ""
			first := reserveIdentity(t, r, req)
			if first.Request.TurnID != first.Reference.Delivery || first.Request.ID != EventID(first.Reference.Delivery, "request") || first.PinnedIDs {
				t.Fatalf("generated reservation: %+v", first)
			}
			if historical {
				scoped := mustScoped(t, r, streamID)
				doc, err := scoped.latestDocumentByID(streamID, first.Reference.Delivery, "admissions/"+first.Reference.Delivery+".json")
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(first)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "pinned_ids")
				delete(fields, "continuations")
				data, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				doc.Content, doc.Revision = string(data), doc.Revision+1
				if err := r.RecordDocuments(context.Background(), []Document{doc}); err != nil {
					t.Fatal(err)
				}
			}
			replay := reserveIdentity(t, r, threadRequest("producer"))
			if !reflect.DeepEqual(first, replay) {
				t.Fatalf("generated reservation changed on replay: %+v", replay)
			}
		})
	}
}

func TestTaskDeliveryContinuationReconcilesCapturedParentBeforeReservation(t *testing.T) {
	t.Parallel()
	r, root, p, _ := newThread(t)
	ctx := context.Background()
	first := reserveIdentity(t, r, threadRequest("mason-u1-1"))
	if _, err := r.EnqueueTurn(ctx, first.Request); err != nil {
		t.Fatal(err)
	}
	q := claimTurn(t, r, "claim")
	res := threadResponse(q)
	if err := r.CaptureTurn(ctx, "claim", res); err != nil {
		t.Fatal(err)
	}
	next := first.Request
	next.TurnID, next.ID = "mason-u1-recover-1", "request_mason-u1-recover-1"
	next.Cause, next.At = res.ID, at.Add(2*time.Second)
	task := authorizedTask()
	observed := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
	if _, err := r.ReserveTaskDelivery(ctx, task, observed, next); !errors.Is(err, ErrConflict) {
		t.Fatalf("captured parent was retried before reconciliation: %v", err)
	}
	if err := r.CompleteTurn(ctx, streamID, "mason", q.Request.TurnID, "claim", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	const count = 8
	results := make(chan TaskDelivery, count)
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() {
			d, err := r.ReserveTaskDelivery(ctx, task, observed, next)
			if err != nil {
				t.Errorf("concurrent continuation reservation: %v", err)
			}
			results <- d
		})
	}
	wg.Wait()
	close(results)
	for d := range results {
		if d.Reference != first.Reference || len(d.Continuations) != 1 || d.Continuations[0].ID != next.ID || d.Continuations[0].TurnID != next.TurnID || d.Continuations[0].Cause != res.ID {
			t.Fatalf("continuation lost its delivery or ancestry: %+v", d)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root, p)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	recovered, err := reopened.TaskDeliveries(streamID)
	if err != nil || len(recovered) != 1 || len(recovered[0].Requests()) != 2 || recovered[0].Request.ID != first.Request.ID {
		t.Fatalf("reserve-before-enqueue recovery: %+v %v", recovered, err)
	}
	for _, req := range recovered[0].Requests() {
		for range 2 {
			if _, err := reopened.EnqueueTurn(ctx, req); err != nil {
				t.Fatal(err)
			}
		}
	}
	replay := reserveIdentity(t, reopened, next)
	if len(replay.Continuations) != 1 || replay.Continuations[0].ID != next.ID {
		t.Fatalf("continuation replay collapsed to root: %+v", replay)
	}
	thread := mustThread(t, reopened)
	if len(thread.Turns) != 2 || thread.Turns[0].Response == nil || thread.Turns[0].CompletedAt.IsZero() || thread.Turns[1].Request.Task != first.Reference {
		t.Fatalf("captured parent or successor duplicated: %+v", thread)
	}
	sibling := next
	sibling.ID, sibling.TurnID = "request_sibling", "sibling"
	if _, err := reopened.ReserveTaskDelivery(ctx, task, observed, sibling); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second continuation reset the same occurrence: %v", err)
	}
	unreserved := next
	unreserved.ID, unreserved.TurnID = "request_unreserved", "unreserved"
	if _, err := reopened.EnqueueTurn(ctx, unreserved); !errors.Is(err, ErrConflict) {
		t.Fatalf("unreserved descendant bypassed delivery binding: %v", err)
	}
}

func TestTaskDeliveryContinuationCommitInterruptionRecoversAncestry(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{boundaryBeforeCommit, boundaryCommitted} {
		t.Run(boundary, func(t *testing.T) {
			r, root, p, _ := newThread(t)
			ctx := context.Background()
			first := reserveIdentity(t, r, threadRequest("unit-implementation"))
			if _, err := r.EnqueueTurn(ctx, first.Request); err != nil {
				t.Fatal(err)
			}
			q := claimTurn(t, r, "claim")
			res := threadResponse(q)
			if err := r.CaptureTurn(ctx, "claim", res); err != nil {
				t.Fatal(err)
			}
			if err := r.CompleteTurn(ctx, streamID, "mason", q.Request.TurnID, "claim", at.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			next := first.Request
			next.TurnID, next.ID = "unit-recover-1", "request_unit-recover-1"
			next.Cause, next.At = res.ID, at.Add(2*time.Second)
			scoped := mustScoped(t, r, streamID)
			injected := errors.New("interrupted continuation reservation")
			scoped.failPublication = func(step string) error {
				if step == boundary {
					return injected
				}
				return nil
			}
			task := authorizedTask()
			observed := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
			if _, err := r.ReserveTaskDelivery(ctx, task, observed, next); !errors.Is(err, injected) {
				t.Fatalf("reservation interruption: %v", err)
			}
			scoped.failPublication = nil
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(root, p)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			next.ParentTurn = first.Request.TurnID
			d := reserveIdentity(t, reopened, next)
			if boundary == boundaryCommitted && d.Continuations[0].ParentTurn != "" {
				t.Fatal("historical reservation was overwritten by replay metadata")
			}
			if len(d.Continuations) != 1 || d.Reference != first.Reference || d.Request.ID != first.Request.ID || d.Continuations[0].Cause != res.ID {
				t.Fatalf("partial or rebound continuation: %+v", d)
			}
			for range 2 {
				if _, err := reopened.EnqueueTurn(ctx, d.Continuations[0]); err != nil {
					t.Fatal(err)
				}
			}
			if len(mustThread(t, reopened).Turns) != 2 {
				t.Fatal("continuation replay duplicated a request")
			}
		})
	}
}

func TestTaskDeliveryCompetingBindingsHaveOneWinner(t *testing.T) {
	t.Parallel()
	r, _, _, _ := newThread(t)
	const count = 12
	results := make(chan error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			task := authorizedTask()
			task.Key = fmt.Sprintf("unit/%d", i)
			observed := admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}
			_, err := r.ReserveTaskDelivery(context.Background(), task, observed, threadRequest("unit-implementation"))
			results <- err
		})
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	deliveries, err := r.TaskDeliveries(streamID)
	if err != nil || winners != 1 || len(deliveries) != 1 {
		t.Fatalf("competing request bindings: winners=%d deliveries=%+v err=%v", winners, deliveries, err)
	}
}

func TestGeneratedDeliveryRejectsUnreservedRequests(t *testing.T) {
	t.Parallel()
	r, _, _, _ := newThread(t)
	req := threadRequest("producer")
	req.ID, req.TurnID = "", ""
	delivery := reserveIdentity(t, r, req)
	other := delivery.Request
	other.ID, other.TurnID = "request_unreserved", "unreserved"
	if _, err := r.EnqueueTurn(context.Background(), other); !errors.Is(err, ErrConflict) {
		t.Fatalf("unreserved request acquired authority: %v", err)
	}
	if _, err := r.EnqueueTurn(context.Background(), delivery.Request); err != nil {
		t.Fatalf("generated original could not enqueue: %v", err)
	}
}

func TestTaskDeliveryRejectsCopiedTargetsAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"agent", "thread", "unit"} {
		t.Run(target, func(t *testing.T) {
			ctx := context.Background()
			r, root, project, _ := newThread(t)
			other := threadAgent()
			other.ID, other.ThreadID = "other-mason", "other-thread"
			if err := r.CreateThread(ctx, other); err != nil {
				t.Fatal(err)
			}
			delivery := reserveIdentity(t, r, threadRequest("original"))
			for range 2 {
				for _, copiedIDs := range []bool{false, true} {
					req := delivery.Request
					if copiedIDs {
						req.ID, req.TurnID = "request_copied", "copied"
					}
					switch target {
					case "agent":
						req.AgentID, req.ThreadID = other.ID, other.ThreadID
					case "thread":
						req.ThreadID = other.ThreadID
					case "unit":
						req.Unit = "other-unit"
					}
					if _, err := r.ReserveTaskDelivery(ctx, delivery.Task, delivery.Assessment, req); !errors.Is(err, ErrConflict) {
						t.Fatalf("copied target acquired a reservation: %+v %v", req, err)
					}
					if _, err := r.EnqueueTurn(ctx, req); !errors.Is(err, ErrConflict) {
						t.Fatalf("copied target entered the queue: %+v %v", req, err)
					}
				}
				stored, err := r.TaskDelivery(delivery.Reference)
				if err != nil || !reflect.DeepEqual(stored, delivery) {
					t.Fatalf("copied target changed root authority: %+v %v", stored, err)
				}
				for _, agent := range []string{"mason", other.ID} {
					th, err := r.Thread(streamID, agent)
					if err != nil || len(th.Turns) != 0 {
						t.Fatalf("copied target left queued work: %+v %v", th, err)
					}
				}
				if err := r.Close(); err != nil {
					t.Fatal(err)
				}
				r, err = Open(root, project)
				if err != nil {
					t.Fatal(err)
				}
			}
			defer r.Close()
			for range 2 {
				if _, err := r.EnqueueTurn(ctx, delivery.Request); err != nil {
					t.Fatalf("original request lost authority: %v", err)
				}
			}
			q := claimTurn(t, r, "original-claim")
			if !reflect.DeepEqual(q.Request, delivery.Request) || len(mustThread(t, r).Turns) != 1 {
				t.Fatalf("copy replaced or duplicated original delivery: %+v", q)
			}
		})
	}
}
