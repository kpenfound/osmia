package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

const rulingTaskFamily = "amendment-ruling"

func (s *Service) enqueueRuling(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	return s.enqueueAuthorizedTask(ctx, repo, req, func() (admission.Task, error) {
		th, err := repo.Thread(req.Workstream, req.AgentID)
		if err != nil {
			return admission.Task{}, err
		}
		task := admission.Task{Family: rulingTaskFamily, Key: req.TurnID, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Unit: req.Unit, Kind: th.Identity.Role, ID: req.AgentID}, Cause: req.Cause, Decision: "receive-ruling"}
		observed := s.observeRulingTask(ctx, repo, task)
		if err := observed.Check(s.now()); err != nil {
			return admission.Task{}, err
		}
		task.Evidence = observed.Evidence
		return task, task.Validate()
	})
}

func (s *Service) observeRulingTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	unknown := func(err error) admission.Assessment {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	obsolete := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	if task.Target.Project != string(repo.Project()) {
		return unknown(fmt.Errorf("ruling belongs to another trace"))
	}
	requests, err := trace.Read[trace.Amendment](repo, stream)
	if err != nil {
		return unknown(err)
	}
	var request *trace.Amendment
	for _, r := range requests {
		if intake.AmendmentRulingTurn(r.ID) == task.Key {
			request = &r
		}
	}
	if request == nil {
		return s.observeChangeRulingTask(ctx, repo, task)
	}
	if request.Requester.ID != task.Target.ID || request.Unit != task.Target.Unit || task.Target.ID == intake.DriftMasonAgent {
		return obsolete("requester no longer receives this ruling")
	}
	docs, err := trace.Read[trace.Document](repo, stream)
	if err != nil {
		return unknown(err)
	}
	var decision trace.Document
	var app amendment.Application
	for _, d := range docs {
		if d.ID == intake.AmendmentDecisionID(request.ID) && d.Revision > decision.Revision {
			decision = d
		}
		if d.Path == "amendments/"+request.ID+"/application.json" {
			if err := json.Unmarshal([]byte(d.Content), &app); err != nil {
				return unknown(err)
			}
		}
	}
	if decision.ID == "" {
		return unknown(fmt.Errorf("ruling decision is unavailable"))
	}
	if task.Target.Kind == reviewerRole && slices.Contains(app.Rework, request.Unit) {
		return obsolete("ruling replaced the reviewed candidate")
	}
	state, err := repo.Workflow(stream, intake.AmendmentSubject(request.ID))
	if err != nil {
		return unknown(err)
	}
	switch state.Value {
	case intake.AmendmentRejected, intake.AmendmentApplied, intake.AmendmentUnapplied, intake.AmendmentRuled:
	default:
		return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "ruling application is outstanding"}
	}
	th, err := repo.Thread(stream, task.Target.ID)
	if err != nil {
		return unknown(err)
	}
	asking := request.Turn
	if request.QuestionID != "" {
		questions, err := repo.Questions(stream)
		if err != nil {
			return unknown(err)
		}
		for _, q := range questions {
			if q.Asked.ID == request.QuestionID {
				asking = q.Asked.Turn
			}
		}
	}
	var original *trace.QueuedTurn
	for _, q := range th.Turns {
		if q.Request.TurnID == asking {
			original = &q
			break
		}
	}
	if original == nil {
		return unknown(fmt.Errorf("ruling asking turn is unavailable"))
	}
	if th.Epoch > 0 && original.Sequence < th.Epoch {
		return obsolete("requester conversation was retired")
	}
	evidence := []admission.Evidence{{Ref: decision.ID, Version: fmt.Sprint(decision.Revision)}, {Ref: original.Request.ID, Version: fmt.Sprint(original.Request.Revision)}, {Ref: "requester-epoch", Version: fmt.Sprint(th.Epoch)}}
	if task.Target.Kind == masonRole || task.Target.Kind == reviewerRole {
		kind := UnitImplementing
		if task.Target.Kind == reviewerRole {
			kind = UnitReviewing
		}
		authority := task
		authority.Family = execution.TaskFamily
		authority.Target.Kind = kind
		observed := s.execution().ObserveTask(ctx, repo, authority)
		if observed.Disposition != admission.Actionable {
			return observed
		}
		evidence = append(evidence, observed.Evidence...)
	} else {
		if th.Identity.Role != task.Target.Kind {
			return obsolete("requester role changed")
		}
		for _, q := range th.Turns {
			if (q.Request.TurnID == task.Key || q.Request.Task.Delivery == task.Identity()) && !q.CompletedAt.IsZero() && q.Status() == "idle" {
				return obsolete("requester has received the ruling")
			}
		}
		feature, err := repo.Workflow(stream, trace.FeatureSubject)
		if err != nil {
			return unknown(err)
		}
		if slices.Contains([]string{"cancelled", "delivered", "failed"}, feature.Value) {
			return obsolete("requesting workflow ended")
		}
		latest, _, found, err := seal.Latest(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if !found {
			return unknown(fmt.Errorf("ruling seal is unavailable"))
		}
		evidence = append(evidence, admission.Evidence{Ref: "seal", Version: fmt.Sprint(latest.Seal)})
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: evidence, Explanation: "recorded ruling is outstanding for the current requester"}
}
