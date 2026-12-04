package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

// TaskAdmission connects deterministic workflow observers to trace-owned delivery.
// Resolve reads the owning authority and accounts for recorded effects.
type TaskAdmission struct {
	Store   *trace.Repository
	Resolve admission.Resolver
	Now     func() time.Time
}

// Assess refreshes a persisted task, failing closed on absent authority.
func (a TaskAdmission) Assess(ctx context.Context, ref admission.Reference) admission.Assessment {
	now := a.Now()
	delivery, err := a.Store.TaskDelivery(ref)
	if err != nil {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(now)
	}
	if delivery.Assessment.Disposition == admission.Obsolete {
		return delivery.Assessment
	}
	if a.Resolve == nil {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: "task observer is unavailable"}.Normalize(now)
	}
	return a.Resolve(ctx, delivery.Task).ForTask(delivery.Task, now)
}

// Refresh is the final-start callback used by local and remote execution transport.
func (a TaskAdmission) Refresh(ctx context.Context, ref admission.Reference) error {
	observed := a.Assess(ctx, ref)
	if err := a.Store.RecordTaskObservation(ctx, ref, observed, a.Now()); err != nil {
		var blocked *admission.Blocked
		if errors.As(err, &blocked) {
			return blocked
		}
		return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(a.Now())}
	}
	return observed.Check(a.Now())
}

// Reserve observes current authority before recording a logical delivery.
func (a TaskAdmission) Reserve(ctx context.Context, task admission.Task, request trace.TurnRequest) (trace.TaskDelivery, error) {
	if err := task.Validate(); err != nil {
		return trace.TaskDelivery{}, err
	}
	if a.Resolve == nil {
		return trace.TaskDelivery{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "task observer is unavailable"}.Normalize(a.Now())}
	}
	observed := a.Resolve(ctx, task).ForTask(task, a.Now())
	if err := observed.Check(a.Now()); err != nil {
		return trace.TaskDelivery{}, err
	}
	return a.Store.ReserveTaskDelivery(ctx, task, observed, request)
}

// Enqueue refreshes a reservation and reuses its fixed request across crash recovery.
func (a TaskAdmission) Enqueue(ctx context.Context, ref admission.Reference) (trace.QueuedTurn, error) {
	delivery, err := a.Store.TaskDelivery(ref)
	if err != nil {
		return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(a.Now())}
	}
	if err := a.Refresh(ctx, ref); err != nil {
		return trace.QueuedTurn{}, err
	}
	return a.Store.EnqueueTurn(ctx, delivery.Request)
}

// Recover reobserves reserved deliveries after restart or missed enqueue.
// Blocked observations remain represented by their reservation for future scans.
func (a TaskAdmission) Recover(ctx context.Context, stream config.WorkstreamID) error {
	deliveries, err := a.Store.TaskDeliveries(stream)
	if err != nil {
		return err
	}
	for _, delivery := range deliveries {
		if _, err := a.Enqueue(ctx, delivery.Reference); err != nil {
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) {
				return err
			}
		}
	}
	return nil
}

type taskObservers struct{ families sync.Map }

func (o *taskObservers) resolve(ctx context.Context, task admission.Task) admission.Assessment {
	resolver, ok := o.families.Load(task.Family)
	if !ok {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: "no observer for task family " + task.Family}
	}
	return resolver.(admission.Resolver)(ctx, task)
}

// RegisterTaskObserver installs a deterministic service-owned family resolver.
// Family adapters supply authority; execution transports only carry references.
func (s *Service) RegisterTaskObserver(family string, resolver admission.Resolver) error {
	if family == "" || resolver == nil {
		return fmt.Errorf("task family and observer required")
	}
	if _, loaded := s.taskObservers.families.LoadOrStore(family, resolver); loaded {
		return fmt.Errorf("task observer already registered: %s", family)
	}
	return nil
}

func (s *Service) taskAdmission(store *trace.Repository) TaskAdmission {
	return TaskAdmission{Store: store, Now: s.now, Resolve: func(ctx context.Context, task admission.Task) admission.Assessment {
		if task.Family == followUpFamily {
			if task.Target.Project != string(store.Project()) {
				return admission.Assessment{Disposition: admission.Unknown, Explanation: "watch authority belongs to another trace"}
			}
			f := followUps{now: s.now, archived: s.archivedWorkstream}
			return f.resolve(ctx, store, config.WorkstreamID(task.Target.Workstream), task)
		}
		return s.taskObservers.resolve(ctx, task)
	}}
}

func (s *Service) assessTurn(store *trace.Repository) func(context.Context, trace.TurnRequest) admission.Assessment {
	port := s.taskAdmission(store)
	return func(ctx context.Context, req trace.TurnRequest) admission.Assessment {
		if req.Task != (admission.Reference{}) {
			return port.Assess(ctx, req.Task)
		}
		legacy, err := legacyWatchRequest(store, req)
		if err != nil {
			return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
		}
		if legacy {
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "legacy follow-up has no structured decision evidence"}
		}
		return acceptedTurnAssessment(req)
	}
}

func acceptedTurnAssessment(req trace.TurnRequest) admission.Assessment {
	if req.ID == "" || req.Cause == "" || req.Revision < 1 {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: "accepted request has no task evidence"}
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Explanation: "accepted workflow or owner request", Evidence: []admission.Evidence{{Ref: req.ID, Version: fmt.Sprint(req.Revision)}}}
}

func legacyWatchRequest(store *trace.Repository, req trace.TurnRequest) (bool, error) {
	if req.Actor == followUpActor {
		return true, nil
	}
	if req.Actor != recoveryActor {
		return false, nil
	}
	th, err := store.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return false, err
	}
	for range len(th.Turns) {
		if req.Actor == followUpActor {
			return true, nil
		}
		if req.Actor != recoveryActor {
			return false, nil
		}
		found := false
		for _, q := range th.Turns {
			if q.Response != nil && q.Response.ID == req.Cause {
				req = q.Request
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	return req.Actor == followUpActor, nil
}
