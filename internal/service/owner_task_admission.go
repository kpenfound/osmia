package service

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/trace"
)

const ownerTaskFamily = "owner-input"

func (s *Service) enqueueOwnerTask(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	if req.Actor.Kind != "owner" {
		return trace.QueuedTurn{}, fmt.Errorf("owner input requires owner attribution")
	}
	if req.AgentID == trace.Manager {
		host, err := repo.ManagerHost(req.Workstream)
		if err != nil {
			return trace.QueuedTurn{}, err
		}
		req.Workstream = host
	}
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) {
		th, err := repo.Thread(req.Workstream, req.AgentID)
		if err != nil {
			return admission.Task{}, err
		}
		return admission.Task{Family: ownerTaskFamily, Key: req.TurnID,
			Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: th.Identity.Role, ID: req.AgentID},
			Cause:  req.Cause, Decision: "answer-owner",
			Evidence: []admission.Evidence{{Ref: req.ID, Version: fmt.Sprint(req.Revision)}, {Ref: "conversation-epoch", Version: fmt.Sprint(th.Epoch)}}}, nil
	})
}

func (s *Service) observeOwnerTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	unknown := func(err error) admission.Assessment {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	obsolete := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	if task.Target.Project != string(repo.Project()) || task.Family != ownerTaskFamily {
		return unknown(fmt.Errorf("owner request has no matching conversation authority"))
	}
	if task.Target.ID == trace.Manager {
		host, err := repo.ManagerHost(stream)
		if err != nil {
			return unknown(err)
		}
		if host != stream {
			return obsolete("manager authority moved to another host")
		}
	}
	th, err := repo.Thread(stream, task.Target.ID)
	if err != nil {
		return unknown(err)
	}
	if th.Identity.Role != task.Target.Kind {
		return obsolete("conversation role changed")
	}
	epoch := ""
	for _, pin := range task.Evidence {
		if pin.Ref == "conversation-epoch" {
			epoch = pin.Version
		}
	}
	if epoch != fmt.Sprint(th.Epoch) {
		return obsolete("conversation epoch changed")
	}
	if th.Identity.Role == sessionRole {
		ended, err := sessionEnded(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if ended {
			return obsolete("session ended")
		}
	}
	if th.Identity.Role == trace.Designer {
		feature, err := repo.Workflow(stream, intake.DesignSessionSubject)
		if err != nil {
			return unknown(err)
		}
		if feature.Value != intake.DesignOpenValue {
			return obsolete("design conversation has ended")
		}
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence, Explanation: "explicit owner request in the current conversation"}
}
