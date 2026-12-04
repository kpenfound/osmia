package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) assessLegacySpecialized(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Assessment, bool) {
	unknown := func(why string) (admission.Assessment, bool) {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: why}, true
	}
	if req.AgentID == intake.DriftMasonAgent || req.AgentID == intake.DriftReviewerAgent {
		task := admission.Task{Family: lifecycle.DriftTaskFamily, Key: req.TurnID, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: "drift", ID: req.AgentID}, Cause: req.Cause, Decision: "resolve"}
		observed := s.lifecycle().ObserveDriftTask(ctx, repo, task)
		if observed.Disposition == admission.Actionable {
			return unknown("legacy drift request has no pinned resolution evidence")
		}
		return observed, true
	}
	if !strings.HasPrefix(req.TurnID, "final-") {
		return admission.Assessment{}, false
	}
	var review int
	if _, err := fmt.Sscanf(req.TurnID, "final-%d-", &review); err != nil || review < 1 || !strings.HasPrefix(req.TurnID, delivery.FinalTurnPrefix(review, req.AgentID)) {
		return admission.Assessment{}, false
	}
	ops, err := repo.Operations(req.Workstream)
	if err != nil {
		return unknown(err.Error())
	}
	for _, op := range ops {
		if op.Operation.Action != FinalReviewAction && op.Operation.Action != deliveryReviewAction {
			continue
		}
		var in delivery.FinalReviewInput
		if err := json.Unmarshal(op.Operation.Input, &in); err != nil {
			return unknown(err.Error())
		}
		if in.Review != review {
			continue
		}
		if in.Commit == "" || in.Seal < 1 || in.Spec < 1 {
			return unknown("legacy final read has incomplete operation pins")
		}
		content, err := json.Marshal(in)
		if err != nil {
			return unknown(err.Error())
		}
		task := admission.Task{Family: delivery.FinalTaskFamily, Key: req.TurnID, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: "final", ID: req.AgentID}, Cause: req.Cause, Decision: "final-report", Evidence: []admission.Evidence{{Ref: "final-input", Version: string(content)}}}
		return s.delivery().ObserveFinalTask(ctx, repo, task).ForTask(task, s.now()), true
	}
	return unknown("legacy final read has no authoritative operation")
}
