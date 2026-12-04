package service

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) assessLegacyConversation(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Assessment, bool) {
	unknown := func(why string) (admission.Assessment, bool) {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: why}, true
	}
	th, err := repo.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return unknown(err.Error())
	}
	switch th.Identity.Role {
	case trace.Manager, trace.Designer, sessionRole:
	default:
		return admission.Assessment{}, false
	}
	for range len(th.Turns) + 1 {
		if req.Task != (admission.Reference{}) {
			return s.taskAdmission(repo).Assess(ctx, req.Task), true
		}
		var original *trace.QueuedTurn
		for _, q := range th.Turns {
			if q.Request.ID == req.ID {
				original = &q
				break
			}
		}
		if original == nil {
			return unknown("continuation has no original durable request")
		}
		if th.Epoch > 0 && original.Sequence < th.Epoch {
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "request belongs to a retired conversation"}, true
		}
		found := false
		for _, q := range th.Turns {
			if q.Response != nil && q.Response.ID == req.Cause && q.Sequence < original.Sequence {
				req = q.Request
				found = true
				break
			}
		}
		if found {
			continue
		}
		if req.Actor.Kind == "owner" {
			task := admission.Task{Family: ownerTaskFamily, Key: req.TurnID, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: th.Identity.Role, ID: req.AgentID}, Cause: req.Cause, Decision: "answer-owner", Evidence: []admission.Evidence{{Ref: req.ID, Version: fmt.Sprint(req.Revision)}, {Ref: "conversation-epoch", Version: fmt.Sprint(th.Epoch)}}}
			return s.observeOwnerTask(ctx, repo, task), true
		}
		if !found {
			if req.Actor == recoveryActor || req.Actor.Kind == "service" && req.Actor.ID == "paused-turn" {
				return unknown("continuation ancestry is unavailable")
			}
			return admission.Assessment{}, false
		}
	}
	return unknown("continuation ancestry does not reach its original task")
}
