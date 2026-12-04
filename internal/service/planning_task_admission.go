package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) enqueuePlanning(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	th, err := repo.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return trace.QueuedTurn{}, err
	}
	for _, q := range th.Turns {
		if q.Request.TurnID == req.TurnID {
			if q.Request.ID != req.ID || q.Request.ThreadID != req.ThreadID || q.Request.Unit != req.Unit || q.Request.Actor != req.Actor || req.Task != (admission.Reference{}) && req.Task != q.Request.Task {
				return trace.QueuedTurn{}, trace.ErrConflict
			}
			return q, nil
		}
	}
	deliveries, err := repo.TaskDeliveries(req.Workstream)
	if err != nil {
		return trace.QueuedTurn{}, err
	}
	for _, d := range deliveries {
		for _, accepted := range d.Requests() {
			if accepted.ID == req.ID && accepted.TurnID == req.TurnID {
				if accepted.ThreadID != req.ThreadID || accepted.Unit != req.Unit || accepted.Actor != req.Actor || req.Task != (admission.Reference{}) && req.Task != d.Reference {
					return trace.QueuedTurn{}, trace.ErrConflict
				}
				return s.taskAdmission(repo).Enqueue(ctx, d.Reference, accepted.TurnID)
			}
		}
	}
	task, err := s.intake().PlanningTaskForTurn(ctx, repo, req)
	if err != nil {
		return trace.QueuedTurn{}, err
	}
	var last *trace.QueuedTurn
	for i, q := range th.Turns {
		base := intake.ContinuedTurn(q.Request.TurnID)
		suffix, prefixed := strings.CutPrefix(base, task.Key)
		attempt, parseErr := strconv.Atoi(suffix)
		matches := prefixed && parseErr == nil && attempt > 0
		if q.Request.Task != (admission.Reference{}) {
			d, err := repo.TaskDelivery(q.Request.Task)
			if err != nil {
				return trace.QueuedTurn{}, err
			}
			matches = d.Task.Family == intake.PlanningTaskFamily && d.Task.Key == task.Key
		}
		if !matches {
			continue
		}
		last = &th.Turns[i]
	}
	if last == nil && req.TurnID != task.Key+"1" {
		return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "planning retry has no original request"}}
	}
	if last != nil {
		if last.CompletedAt.IsZero() || last.Response == nil {
			return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "planning parent effects are not reconciled"}}
		}
		req.Task = last.Request.Task
		if req.Task == (admission.Reference{}) {
			return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "planning recovery has no original task"}}
		}
		req.ParentTurn, req.Cause = last.Request.TurnID, last.Response.ID
	}
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) { return task, nil })
}

func (s *Service) enqueueAnswer(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	origin, continued, err := repo.TaskOrigin(req)
	if err == nil && continued && origin.Task == (admission.Reference{}) {
		if err := s.assessTurn(repo)(ctx, origin).Check(s.now()); err != nil {
			return trace.QueuedTurn{}, err
		}
		return repo.EnqueueTurn(ctx, req)
	}
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) {
		return admission.Task{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "answer has no original task delivery"}}
	})
}

func (s *Service) assessPlanningOrigin(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Assessment, bool) {
	if req.Actor != questions.Actor && req.AgentID != intake.ArchitectAgent && !strings.HasPrefix(req.AgentID, intake.CommitteeAgentPrefix) {
		return admission.Assessment{}, false
	}
	unknown := func(err error) (admission.Assessment, bool) {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}, true
	}
	origin, continued, err := repo.TaskOrigin(req)
	if err != nil {
		return unknown(err)
	}
	if req.Actor == questions.Actor || continued && origin.Task != req.Task {
		return s.assessTaskTurn(repo)(ctx, origin), true
	}
	if origin.Task != (admission.Reference{}) {
		d, err := repo.TaskDelivery(origin.Task)
		if err != nil {
			return unknown(err)
		}
		if d.Task.Family == intake.PlanningTaskFamily {
			return s.taskAdmission(repo).Assess(ctx, origin.Task), true
		}
		return admission.Assessment{}, false
	}
	if origin.Actor != intake.DraftingActor && origin.Actor != intake.ShedActor && !(origin.Actor == intake.ArchitectActor && strings.HasPrefix(origin.TurnID, "amend-")) {
		return admission.Assessment{}, false
	}
	feature, err := repo.Workflow(origin.Workstream, trace.FeatureSubject)
	if err != nil {
		return unknown(err)
	}
	if strings.HasPrefix(origin.TurnID, "draft-") && feature.Value != intake.HandedState || origin.Actor == intake.ShedActor && !strings.HasPrefix(origin.TurnID, "amend-") && feature.Value != intake.InShedState {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "legacy planning phase ended"}, true
	}
	task, err := s.intake().PlanningTaskForTurn(ctx, repo, origin)
	if err != nil {
		if blocked, ok := err.(*admission.Blocked); ok {
			return blocked.Assessment, true
		}
		return unknown(err)
	}
	observed := s.intake().ObservePlanningTask(ctx, repo, task)
	if observed.Disposition == admission.Actionable {
		return unknown(fmt.Errorf("legacy planning task has no original document pins"))
	}
	return observed, true
}
