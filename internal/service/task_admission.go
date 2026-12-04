package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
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
// An optional turn selects a reserved continuation; omission selects the original.
func (a TaskAdmission) Enqueue(ctx context.Context, ref admission.Reference, turn ...string) (trace.QueuedTurn, error) {
	delivery, err := a.Store.TaskDelivery(ref)
	if err != nil {
		return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(a.Now())}
	}
	if err := a.Refresh(ctx, ref); err != nil {
		return trace.QueuedTurn{}, err
	}
	request := delivery.Request
	if len(turn) > 0 {
		found := false
		for _, req := range delivery.Requests() {
			if req.TurnID == turn[0] {
				request, found = req, true
				break
			}
		}
		if !found {
			return trace.QueuedTurn{}, trace.ErrConflict
		}
	}
	return a.Store.EnqueueTurn(ctx, request)
}

// Recover reobserves reserved deliveries after restart or missed enqueue.
// Blocked observations remain represented by their reservation for future scans.
func (a TaskAdmission) Recover(ctx context.Context, stream config.WorkstreamID) error {
	deliveries, err := a.Store.TaskDeliveries(stream)
	if err != nil {
		return err
	}
	for _, delivery := range deliveries {
		for _, request := range delivery.Requests() {
			if _, err := a.Enqueue(ctx, delivery.Reference, request.TurnID); err != nil {
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) {
					return err
				}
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
	return TaskAdmission{Store: store, Resolve: func(ctx context.Context, task admission.Task) admission.Assessment {
		if task.Family == intake.PlanningTaskFamily {
			return s.intake().ObservePlanningTask(ctx, store, task)
		}
		if task.Family == lifecycle.WorkgroupTaskFamily {
			return s.lifecycle().AssessWorkgroupTask(ctx, store, task)
		}
		if task.Family == followUpFamily {
			if task.Target.Project != string(store.Project()) {
				return admission.Assessment{Disposition: admission.Unknown, Explanation: "watch authority belongs to another trace"}
			}
			f := followUps{now: s.now, archived: s.archivedWorkstream}
			return f.resolve(ctx, store, config.WorkstreamID(task.Target.Workstream), task)
		}
		if task.Family == rulingTaskFamily {
			return s.observeRulingTask(ctx, store, task)
		}
		if task.Family == ownerTaskFamily {
			return s.observeOwnerTask(ctx, store, task)
		}
		if task.Family == execution.TaskFamily {
			return s.execution().ObserveTask(ctx, store, task)
		}
		if task.Family == lifecycle.DriftTaskFamily {
			return s.lifecycle().ObserveDriftTask(ctx, store, task)
		}
		if task.Family == delivery.FinalTaskFamily {
			return s.delivery().ObserveFinalTask(ctx, store, task)
		}
		return s.resolveTask(ctx, task)
	}, Now: s.now}
}

func (s *Service) assessTurn(store *trace.Repository) func(context.Context, trace.TurnRequest) admission.Assessment {
	assess := s.assessTaskTurn(store)
	return func(ctx context.Context, req trace.TurnRequest) admission.Assessment {
		observed := assess(ctx, req)
		if observed.Disposition != admission.Actionable || req.Unit == "" {
			return observed
		}
		th, err := store.Thread(req.Workstream, req.AgentID)
		if err != nil {
			return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
		}
		if th.Identity.Role == masonRole || th.Identity.Role == reviewerRole {
			if held, err := assignmentHeld(store, req.Workstream, req.Unit, th.Identity.Role); err != nil {
				return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
			} else if held {
				return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "current assignment holds execution"}
			}
		}
		return observed
	}
}

func (s *Service) assessTaskTurn(store *trace.Repository) func(context.Context, trace.TurnRequest) admission.Assessment {
	port := s.taskAdmission(store)
	return func(ctx context.Context, req trace.TurnRequest) admission.Assessment {
		if observed, handled := s.assessPlanningOrigin(ctx, store, req); handled {
			return observed
		}
		if observed, handled := s.assessWorkgroupOrigin(ctx, store, req); handled {
			return observed
		}
		if observed, handled := s.assessExecutionOrigin(ctx, store, req); handled {
			return observed
		}
		if req.Task != (admission.Reference{}) {
			return port.Assess(ctx, req.Task)
		}
		if observed, handled := s.legacyNotification(ctx, store, req); handled {
			return observed
		}
		legacy, err := legacyWatchRequest(store, req)
		if err != nil {
			return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
		}
		if legacy {
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "legacy follow-up has no structured decision evidence"}
		}
		if observed, handled := s.assessLegacySpecialized(ctx, store, req); handled {
			return observed
		}
		if observed, handled := s.assessLegacyConversation(ctx, store, req); handled {
			return observed
		}
		if req.Unit != "" {
			th, err := store.Thread(req.Workstream, req.AgentID)
			if err != nil {
				return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
			}
			kind := ""
			switch th.Identity.Role {
			case masonRole:
				kind = UnitImplementing
			case reviewerRole:
				kind = UnitReviewing
			}
			if kind != "" {
				task := admission.Task{Family: execution.TaskFamily, Key: req.TurnID, Target: admission.Target{Project: string(store.Project()), Workstream: string(req.Workstream), Unit: req.Unit, ID: req.AgentID, Kind: kind}, Cause: req.Cause, Decision: kind}
				observed := s.execution().ObserveTask(ctx, store, task)
				if observed.Disposition == admission.Actionable {
					return admission.Assessment{Disposition: admission.Unknown, Explanation: "legacy execution request has no pinned assignment evidence"}
				}
				return observed
			}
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

func (s *Service) enqueueContinuation(ctx context.Context, store *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	if req.Task == (admission.Reference{}) {
		th, err := store.Thread(req.Workstream, req.AgentID)
		if err != nil {
			return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(s.now())}
		}
		for _, q := range th.Turns {
			if q.Request.TurnID == req.TurnID {
				return store.EnqueueTurn(ctx, req)
			}
		}
		for _, q := range th.Turns {
			if q.Response == nil || q.Response.ID != req.Cause || q.CompletedAt.IsZero() || q.Request.ThreadID != req.ThreadID || q.Request.Unit != req.Unit {
				continue
			}
			if err := s.assessTurn(store)(ctx, q.Request).Check(s.now()); err != nil {
				return trace.QueuedTurn{}, err
			}
			return store.EnqueueTurn(ctx, req)
		}
		return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "continuation has no reconciled parent response"}.Normalize(s.now())}
	}
	port := s.taskAdmission(store)
	delivery, err := store.TaskDelivery(req.Task)
	if err != nil {
		return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(s.now())}
	}
	if _, err := port.Reserve(ctx, delivery.Task, req); err != nil {
		return trace.QueuedTurn{}, err
	}
	return port.Enqueue(ctx, req.Task, req.TurnID)
}
