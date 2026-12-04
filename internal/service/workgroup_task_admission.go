package service

import (
	"context"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) resolveWorkgroupTask(ctx context.Context, task admission.Task) admission.Assessment {
	var repo *trace.Repository
	var err error
	project := config.ProjectID(task.Target.Project)
	repo, err = s.repository(project)
	if err != nil {
		if group, shared := trace.WorkgroupProjectID(project); shared {
			repo, err = trace.OpenWorkgroupAuthority(s.current().Root, group)
			if repo != nil {
				defer repo.Close()
			}
		}
	}
	if err != nil {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	return s.lifecycle().AssessWorkgroupTask(ctx, repo, task)
}

func (s *Service) assessWorkgroupOrigin(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Assessment, bool) {
	unknown := func(why string) (admission.Assessment, bool) {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: why}, true
	}
	if req.Task != (admission.Reference{}) {
		d, err := repo.TaskDelivery(req.Task)
		if err != nil {
			return unknown(err.Error())
		}
		if d.Task.Family == lifecycle.WorkgroupTaskFamily {
			origin, _, err := repo.TaskOrigin(req)
			if err != nil {
				return unknown(err.Error())
			}
			if origin.Task != req.Task || d.Task.Target.Member != req.AgentID {
				return unknown("shared request differs from its original delivery")
			}
			return s.taskAdmission(repo).Assess(ctx, req.Task), true
		}
		return admission.Assessment{}, false
	}
	if req.AgentID != intake.ArchitectAgent && !strings.HasPrefix(req.AgentID, intake.CommitteeAgentPrefix) {
		return admission.Assessment{}, false
	}
	groups, _, err := trace.Workgroups(repo)
	if err != nil {
		return unknown(err.Error())
	}
	for _, g := range groups {
		if len(g.Members) == 0 || g.Members[0] != req.Workstream {
			continue
		}
		origin, _, err := repo.TaskOrigin(req)
		if err != nil {
			return unknown(err.Error())
		}
		if origin.Task != (admission.Reference{}) {
			d, err := repo.TaskDelivery(origin.Task)
			if err != nil {
				return unknown(err.Error())
			}
			if d.Task.Family == lifecycle.WorkgroupTaskFamily {
				return unknown("shared continuation has no reserved original delivery")
			}
		}
		if origin.Actor == lifecycle.ProjectSpecDraftActor || strings.HasPrefix(origin.Cause, "workgroup-change-") {
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "shared request has no pinned task authority"}, true
		}
	}
	return admission.Assessment{}, false
}
