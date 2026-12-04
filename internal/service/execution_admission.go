package service

import (
	"context"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) enqueueWorkflowTask(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, task admission.Task) (trace.QueuedTurn, error) {
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) { return task, nil })
}

func (s *Service) enqueueDrift(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) {
		return s.lifecycle().DriftTaskForTurn(ctx, repo, req)
	})
}

func (s *Service) enqueueExecution(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, pins ...admission.Evidence) (trace.QueuedTurn, error) {
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) {
		return s.execution().TaskForTurn(ctx, repo, req, pins...)
	})
}

func (s *Service) enqueueAuthorizedTask(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, build func() (admission.Task, error)) (trace.QueuedTurn, error) {
	port := s.taskAdmission(repo)
	th, err := repo.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return trace.QueuedTurn{}, err
	}
	for _, q := range th.Turns {
		if q.Request.TurnID == req.TurnID {
			if q.Request.ID != req.ID || q.Request.Cause != req.Cause || q.Request.Depth != req.Depth || q.Request.ParentTurn != "" && req.ParentTurn != "" && q.Request.ParentTurn != req.ParentTurn || q.Request.Unit != req.Unit || q.Request.ThreadID != req.ThreadID || req.Task != (admission.Reference{}) && req.Task != q.Request.Task {
				return trace.QueuedTurn{}, trace.ErrConflict
			}
			return q, nil
		}
	}
	origin, continued, err := repo.TaskOrigin(req)
	if err != nil {
		return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(s.now())}
	}
	if continued {
		if origin.Task == (admission.Reference{}) {
			observed := s.assessTurn(repo)(ctx, origin)
			if observed.Disposition == admission.Actionable {
				observed = admission.Assessment{Disposition: admission.Unknown, Explanation: "execution continuation origin has no pinned task"}
			}
			return trace.QueuedTurn{}, observed.Check(s.now())
		}
		req.Task = origin.Task
	}
	var delivery trace.TaskDelivery
	if req.Task != (admission.Reference{}) {
		delivery, err = repo.TaskDelivery(req.Task)
		if err != nil {
			return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}.Normalize(s.now())}
		}
		delivery, err = port.Reserve(ctx, delivery.Task, req)
	} else {
		task, taskErr := build()
		if taskErr != nil {
			return trace.QueuedTurn{}, taskErr
		}
		delivery, err = port.Reserve(ctx, task, req)
	}
	if err != nil {
		return trace.QueuedTurn{}, err
	}
	turn := delivery.Request.TurnID
	for _, accepted := range delivery.Requests() {
		if accepted.TurnID == req.TurnID {
			turn = accepted.TurnID
			break
		}
	}
	return port.Enqueue(ctx, delivery.Reference, turn)
}
