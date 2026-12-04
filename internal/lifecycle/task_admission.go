package lifecycle

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

// DriftTaskFamily names resolution tasks owned by the current drift rebase.
const DriftTaskFamily = "drift-resolution"

// DriftTaskForTurn pins the outstanding resolution round and exact review candidate.
func (s *Controller) DriftTaskForTurn(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Task, error) {
	task := admission.Task{Family: DriftTaskFamily, Key: req.TurnID, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: "drift", ID: req.AgentID}, Cause: req.Cause, Decision: "resolve"}
	observed := s.ObserveDriftTask(ctx, repo, task)
	if err := observed.Check(s.Now()); err != nil {
		return admission.Task{}, err
	}
	task.Evidence = observed.Evidence
	return task, task.Validate()
}

// ObserveDriftTask refreshes the drift operation, phase, candidate and sealed inputs.
func (s *Controller) ObserveDriftTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	unknown := func(err error) admission.Assessment {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	obsolete := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	if task.Family != DriftTaskFamily || task.Target.Project != string(repo.Project()) {
		return unknown(fmt.Errorf("drift task has no matching authority"))
	}
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return unknown(err)
	}
	if feature.Value == "abandoned" || feature.Value == "concluded" {
		return obsolete("workstream ended")
	}
	rebase, found, err := LatestDriftRecord(repo, stream)
	if err != nil {
		return unknown(err)
	}
	if !found {
		return unknown(fmt.Errorf("drift record is unavailable"))
	}
	if !Resolving(rebase.Outcome) {
		return obsolete("drift resolution is no longer outstanding")
	}
	phase := rebase.Outcome
	switch task.Target.ID {
	case driftMasonAgent:
		if phase != DriftConflicted && phase != driftRejected {
			return obsolete("drift mason phase moved on")
		}
	case driftReviewerAgent:
		if phase != driftResolved || rebase.Verdict != nil {
			return obsolete("drift review phase moved on")
		}
	default:
		return unknown(fmt.Errorf("unknown drift agent"))
	}
	latest, _, found, err := seal.Latest(repo, stream)
	if err != nil {
		return unknown(err)
	}
	if !found {
		return unknown(fmt.Errorf("drift sealed inputs are unavailable"))
	}
	operations, err := repo.Operations(stream)
	if err != nil {
		return unknown(err)
	}
	outstanding := false
	for _, op := range operations {
		if op.Operation.ID == rebase.Operation {
			outstanding = op.Result == nil
		}
	}
	if !outstanding {
		return obsolete("drift operation is settled")
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Explanation: "drift resolution remains outstanding",
		Evidence: []admission.Evidence{{Ref: DriftDocument, Version: fmt.Sprintf("%d/%s/%d/%d/%s/%s/%s", rebase.Drift, phase, rebase.Round, rebase.Review, rebase.Stop, rebase.Candidate, rebase.Upstream.Commit)},
			{Ref: "seal", Version: fmt.Sprintf("%d/%d/%d", latest.Seal, latest.Revision.Spec, latest.Revision.Plan)}}}
}

func (s *Controller) enqueueDrift(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	if s.EnqueueDrift != nil {
		return s.EnqueueDrift(ctx, repo, req)
	}
	return repo.EnqueueTurn(ctx, req)
}
