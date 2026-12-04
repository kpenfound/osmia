package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) observeChangeRulingTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	unknown := func(err error) admission.Assessment {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	obsolete := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	authority, group, _, close, err := s.lifecycle().ChangeContext(ctx, string(stream))
	if err != nil {
		return unknown(err)
	}
	defer close()
	changes, err := lifecycle.ReadChanges(authority, group.Members[0])
	if err != nil {
		return unknown(err)
	}
	for _, change := range changes {
		if lifecycle.WorkgroupChangeDocument(change.ID) != task.Cause {
			continue
		}
		ruling := "group-" + change.ID
		if change.State == "failed" {
			ruling = fmt.Sprintf("group-%s-failed-%d", change.ID, change.Attempt)
		}
		if intake.AmendmentRulingTurn(ruling) != task.Key {
			return obsolete("workgroup ruling was superseded")
		}
		request := change.Requester
		if request == nil || request.Origin != stream || request.Requester.ID != task.Target.ID ||
			request.Workgroup != group.ID || slices.Contains(change.Retired, stream) {
			return obsolete("workgroup requester no longer receives this ruling")
		}
		if change.State != "failed" && change.State != "rejected" && change.State != "releasing" && change.State != "applied" {
			return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "workgroup ruling is not settled"}
		}
		if change.State != "failed" && change.Decision == nil {
			return unknown(fmt.Errorf("workgroup ruling decision is unavailable"))
		}
		th, err := repo.Thread(stream, task.Target.ID)
		if err != nil {
			return unknown(err)
		}
		if th.Identity.Role != task.Target.Kind || th.Identity.Unit != task.Target.Unit {
			return obsolete("workgroup requester assignment changed")
		}
		pin, err := json.Marshal(struct {
			Request  *trace.ProjectAmendment
			Decision *lifecycle.ChangeDecision
			Attempt  int
			Failure  string
			Reply    string
		}{request, change.Decision, change.Attempt, change.Failure, change.Reply})
		if err != nil {
			return unknown(err)
		}
		evidence := []admission.Evidence{{Ref: string(authority.Project()) + "/" + string(group.Members[0]) + "/" + task.Cause, Version: string(pin)}}
		if task.Target.Kind != masonRole && task.Target.Kind != reviewerRole {
			return unknown(fmt.Errorf("workgroup requester has no pinned asking turn"))
		}
		transitions, err := trace.Read[trace.Transition](repo, stream)
		if err != nil {
			return unknown(err)
		}
		wait := trace.UnitSubject(task.Target.Unit) + "_waiting_project_amendment_" + string(request.Workgroup) + "_" + request.ID
		parked := false
		for _, transition := range transitions {
			if transition.ID == wait && transition.To == UnitWaiting && transition.Actor.ID == task.Target.Kind {
				evidence = append(evidence, admission.Evidence{Ref: wait, Version: fmt.Sprint(transition.Revision)})
				parked = true
			}
		}
		if !parked {
			return unknown(fmt.Errorf("workgroup requester wait is unavailable"))
		}
		kind := UnitImplementing
		if task.Target.Kind == reviewerRole {
			kind = UnitReviewing
		}
		resumeRoot := trace.UnitSubject(task.Target.Unit) + "_resumed_amendment_group-" + change.ID
		resume := ""
		for _, transition := range transitions {
			if transition.Subject != trace.UnitSubject(task.Target.Unit) {
				continue
			}
			if transition.Cause == task.Cause && transition.From == UnitWaiting && transition.To == kind &&
				(transition.ID == resumeRoot || strings.HasPrefix(transition.ID, resumeRoot+"-failed-")) {
				resume = transition.ID
			} else if resume != "" {
				return obsolete("workgroup requester advanced beyond its restored phase")
			}
		}
		if resume == "" {
			return unknown(fmt.Errorf("workgroup requester phase restoration is unavailable"))
		}
		evidence = append(evidence, admission.Evidence{Ref: resume, Version: "1"})
		original := task
		original.Family, original.Target.Kind = execution.TaskFamily, kind
		observed := s.execution().ObserveTask(ctx, repo, original)
		if observed.Disposition != admission.Actionable {
			return observed
		}
		evidence = append(evidence, observed.Evidence...)
		return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: evidence, Explanation: "recorded workgroup ruling remains outstanding"}
	}
	return unknown(fmt.Errorf("ruling request is unavailable"))
}
