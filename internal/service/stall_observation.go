package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/reconcile"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/trace"
)

const stallFamily = "confirmed-stall"

type stallScan struct {
	at      time.Time
	running bool
}

type stallConfirmation struct {
	project  config.ProjectID
	identity string
	count    int
	at       time.Time
}

type stallObservation struct {
	task       admission.Task
	assessment admission.Assessment
	deliver    func(context.Context) error
}

func (c *stallClocks) begin(project config.ProjectID, at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.scans == nil {
		c.scans = map[config.ProjectID]stallScan{}
	}
	previous := c.scans[project]
	if previous.running || previous.at.Equal(at) {
		return false
	}
	c.scans[project] = stallScan{at: at, running: true}
	return true
}

func (c *stallClocks) finish(project config.ProjectID, at time.Time, observations map[string]stallObservation) []stallObservation {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scans[project] = stallScan{at: at}
	if c.confirmed == nil {
		c.confirmed = map[string]stallConfirmation{}
	}
	var ready []stallObservation
	next := map[string]stallConfirmation{}
	for key, observation := range observations {
		if observation.assessment.Disposition != admission.Actionable || !observation.assessment.Complete {
			continue
		}
		identity := observation.task.Identity()
		old := c.confirmed[key]
		count := 1
		if old.identity == identity && old.project == project && at.After(old.at) {
			count = 2
		}
		next[key] = stallConfirmation{project: project, identity: identity, count: count, at: at}
		if count == 2 {
			ready = append(ready, observation)
		}
	}
	for key, old := range c.confirmed {
		if old.project == project {
			delete(c.confirmed, key)
		}
	}
	for key, confirmation := range next {
		c.confirmed[key] = confirmation
	}
	return ready
}

func (c *stallClocks) reset(project config.ProjectID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, old := range c.confirmed {
		if old.project == project {
			delete(c.confirmed, key)
		}
	}
}

func (c *stallClocks) invalidate(task admission.Task) {
	c.mu.Lock()
	defer c.mu.Unlock()
	identity := task.Identity()
	for key, confirmation := range c.confirmed {
		if confirmation.identity == identity {
			delete(c.confirmed, key)
		}
	}
}

func (c *stallClocks) contains(task admission.Task) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, confirmation := range c.confirmed {
		if confirmation.identity == task.Identity() && confirmation.count == 2 {
			return true
		}
	}
	return false
}

func stallTask(repo *trace.Repository, stream config.WorkstreamID, unit, state string, version uint64, progress time.Time) admission.Task {
	kind, id, subject := "workstream", string(stream), trace.FeatureSubject
	if unit != "" {
		kind, id, subject = "unit", unit, trace.UnitSubject(unit)
	}
	return admission.Task{
		Family: stallFamily, Key: kind + "/" + id,
		Target:   admission.Target{Project: string(repo.Project()), Workstream: string(stream), Unit: unit, Kind: kind, ID: id},
		Cause:    string(repo.Project()) + "/" + string(stream),
		Decision: "resolve-unexplained-stall",
		Evidence: []admission.Evidence{
			{Ref: "workflow/" + subject, Version: fmt.Sprintf("%s/%d", state, version)},
			{Ref: "progress", Version: progress.UTC().Format(time.RFC3339Nano)},
		},
	}
}

func stallAssessment(work scheduler.WorkObservation, progress, now time.Time, after time.Duration, evidence []admission.Evidence) admission.Assessment {
	observed := scheduler.AssessWork(work, now)
	if !observed.Unexplained {
		return observed.Assessment
	}
	if after <= 0 || progress.IsZero() || now.Sub(progress) < after {
		return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "observation window", NextObservation: progress.Add(after)}.Normalize(now)
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: evidence, Explanation: "complete unexplained stall"}
}

func (w stallWatch) observedOperation(record trace.OperationRecord, held scheduler.HoldCause) scheduler.ObservedOperation {
	bounded := false
	_, projects := w.s.runtimes()
	for _, project := range projects {
		if project.id != w.repository.Project() || project.pipeline == nil {
			continue
		}
		stages := project.pipeline.current.Load()
		if stages == nil {
			continue
		}
		var adapter coreadapter.Reconciler = stages.repository
		if record.Operation.Boundary == coreadapter.RunnerBoundary {
			adapter = stages.runner
		}
		if policy, ok := adapter.(reconcile.Bounded); ok {
			bounded = policy.Bound(record.Operation)
		}
	}
	return scheduler.ObservedOperation{Record: record, Bounded: bounded, Limit: w.s.GiveUpLimit(), Held: held}
}

func (s *Service) resolveTask(ctx context.Context, task admission.Task) admission.Assessment {
	if task.Family == lifecycle.WorkgroupTaskFamily {
		return s.resolveWorkgroupTask(ctx, task)
	}
	if task.Family == notificationFamily {
		return s.resolveNotification(ctx, task)
	}
	if task.Family == stallFamily {
		return s.resolveStall(ctx, task)
	}
	return s.taskObservers.resolve(ctx, task)
}

func (s *Service) resolveStall(ctx context.Context, task admission.Task) (result admission.Assessment) {
	defer func() {
		if !result.Complete || result.Disposition == admission.Obsolete {
			s.stalls.invalidate(task)
		}
	}()
	project, _, ok := strings.Cut(task.Cause, "/")
	if !ok {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: "stall source is unavailable"}
	}
	if task.Target.Kind == "workgroup-change" && task.Target.Project != project {
		if group, cross := trace.WorkgroupProjectID(config.ProjectID(task.Target.Project)); cross {
			authority, err := trace.OpenWorkgroupAuthority(s.current().Root, group)
			if err != nil {
				if authority != nil {
					authority.Close()
				}
				s.stalls.reset(config.ProjectID(project))
				return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
			}
			groups, _, err := trace.Workgroups(authority)
			if err == nil {
				if g, found := trace.WorkgroupOf(groups, config.WorkstreamID(task.Target.Workstream)); found {
					leader := s.lifecycle().ChangeLeader(g.Members[1:])
					if leader != "" {
						var member *trace.Repository
						member, err = s.lifecycle().ChangeMemberRepository(authority, leader)
						if err == nil {
							project = string(member.Project())
						}
					}
				}
			}
			authority.Close()
			if err != nil {
				return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
			}
		}
	}

	_, projects := s.runtimes()
	for _, active := range projects {
		if string(active.id) != project {
			continue
		}
		w := stallWatch{s: s, cfg: s.about(active.repository), repository: active.repository}
		p, err := w.snapshot(ctx)
		if err != nil {
			s.stalls.reset(active.id)
			return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
		}
		if p == nil {
			s.stalls.reset(active.id)
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "stall observation is disabled"}
		}
		for _, observation := range p.observations {
			if observation.task.Key != task.Key || observation.task.Target != task.Target {
				continue
			}
			if !observation.assessment.Complete {
				s.stalls.reset(active.id)
				return observation.assessment
			}
			if observation.task.Identity() != task.Identity() || observation.assessment.Disposition != admission.Actionable {
				return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "stall progressed or has an explanation"}
			}
			if !s.stalls.contains(task) {
				return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "stall awaits two complete scans"}
			}
			return observation.assessment
		}
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "stall target is terminal or retired"}
	}
	return admission.Assessment{Disposition: admission.Unknown, Explanation: "stall source project is unavailable"}
}
