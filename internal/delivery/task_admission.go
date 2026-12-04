package delivery

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

// FinalTaskFamily identifies the exact requested final or delivery-maintenance read.
const FinalTaskFamily = "final-read"

func finalTask(repo *trace.Repository, req trace.TurnRequest, in FinalReviewInput, report FinalReport) admission.Task {
	pins := ReportInput(report)
	pins.Review = in.Review
	content, _ := json.Marshal(pins)
	return admission.Task{Family: FinalTaskFamily, Key: req.TurnID,
		Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: "final", ID: req.AgentID},
		Cause:  req.Cause, Decision: "final-report", Evidence: []admission.Evidence{{Ref: "final-input", Version: string(content)}}}
}

// ObserveFinalTask revalidates the pinned read and its outstanding report after waits.
func (s *Controller) ObserveFinalTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	unknown := func(err error) admission.Assessment {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	obsolete := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
	}
	if task.Family != FinalTaskFamily || task.Target.Project != string(repo.Project()) || len(task.Evidence) != 1 || task.Evidence[0].Ref != "final-input" {
		return unknown(fmt.Errorf("final read has no pinned input"))
	}
	var pins FinalReviewInput
	if err := json.Unmarshal([]byte(task.Evidence[0].Version), &pins); err != nil {
		return unknown(err)
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	a := &FinalReviewer{S: s, Repository: repo}
	if result, err := a.Outcome(stream, pins.Review); err != nil {
		return unknown(err)
	} else if result != nil {
		return obsolete("final report is already recorded")
	}
	state, err := repo.Workflow(stream, FinalReviewSubject)
	if err != nil {
		return unknown(err)
	}
	if state.Value != fmt.Sprintf("requested-%d", pins.Review) {
		return obsolete("requested final read moved on")
	}
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return unknown(err)
	}
	if feature.Value != AssembledState && !(feature.Value == DeliveredState && pins.Maintenance) {
		return obsolete("feature no longer authorizes this final read")
	}
	if held, err := s.ChangeHeld(repo, stream); err != nil {
		return unknown(err)
	} else if held {
		return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "workgroup change holds the final read"}
	}
	now, _, err := a.Governing(ctx, stream)
	if err != nil {
		return unknown(err)
	}
	if !pins.Reads(now) {
		return obsolete("final candidate or governing inputs changed")
	}
	if pins.Maintenance {
		pending, err := s.UpstreamDeliveryPending(repo, s.About(repo), stream)
		if err != nil {
			return unknown(err)
		}
		if !pending {
			return obsolete("delivery maintenance is no longer pending")
		}
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence, Explanation: "exact final read remains outstanding"}
}
