package service

import (
	"context"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) assessExecutionOrigin(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Assessment, bool) {
	unknown := func(err error) (admission.Assessment, bool) {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}, true
	}
	th, err := repo.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return unknown(err)
	}
	if th.Identity.Role != masonRole && th.Identity.Role != reviewerRole {
		return admission.Assessment{}, false
	}
	origin, continued, err := repo.TaskOrigin(req)
	if err != nil {
		return unknown(err)
	}
	if origin.Task == (admission.Reference{}) {
		if continued {
			return s.assessTaskTurn(repo)(ctx, origin), true
		}
		return admission.Assessment{}, false
	}
	d, err := repo.TaskDelivery(origin.Task)
	if err != nil {
		return unknown(err)
	}
	switch d.Task.Family {
	case execution.TaskFamily, lifecycle.DriftTaskFamily, delivery.FinalTaskFamily, rulingTaskFamily:
		return s.taskAdmission(repo).Assess(ctx, origin.Task), true
	default:
		return admission.Assessment{}, false
	}
}
