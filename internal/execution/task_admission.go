package execution

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

// TaskFamily identifies execution tasks resolved from sealed unit and attempt authority.
const TaskFamily = "execution"

// TaskForTurn pins the current assignment without changing producer request identity.
func (s *Controller) TaskForTurn(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, pins ...admission.Evidence) (admission.Task, error) {
	th, err := repo.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return admission.Task{}, err
	}
	kind := ""
	switch th.Identity.Role {
	case masonRole:
		kind = UnitImplementing
	case reviewerRole:
		kind = UnitReviewing
	default:
		return admission.Task{}, fmt.Errorf("unsupported execution role %s", th.Identity.Role)
	}
	if _, attempt := climb.AttemptNumber(req.Unit); !attempt && kind == UnitReviewing {
		state, err := repo.Workflow(req.Workstream, trace.UnitSubject(req.Unit))
		if err != nil {
			return admission.Task{}, err
		}
		if req.TurnID != ReviewTurnID(req.Unit, state.Version) {
			return admission.Task{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "review request names a superseded phase"}}
		}
	}
	task := admission.Task{Family: TaskFamily, Key: req.TurnID,
		Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Unit: req.Unit, Kind: kind, ID: req.AgentID},
		Cause:  req.Cause, Decision: kind}
	observed := s.ObserveTask(ctx, repo, task)
	if err := observed.Check(s.Now()); err != nil {
		return admission.Task{}, err
	}
	task.Evidence = observed.Evidence
	for i, evidence := range task.Evidence {
		for _, pin := range pins {
			if pin.Ref == evidence.Ref {
				task.Evidence[i] = pin
			}
		}
	}
	return task, task.Validate()
}

// ObserveTask reads current family authority for original tasks and their descendants.
func (s *Controller) ObserveTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	unknown := func(err error) admission.Assessment {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	obsolete := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
	}
	pending := func(why string) admission.Assessment {
		return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: why}
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	if task.Family != TaskFamily || task.Target.Project != string(repo.Project()) || task.Target.Unit == "" ||
		(task.Target.Kind != UnitImplementing && task.Target.Kind != UnitReviewing) {
		return unknown(fmt.Errorf("execution task has no matching authority"))
	}
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return unknown(err)
	}
	if (feature.Value == AssembledState || feature.Value == DeliveredState) && s.MaintenanceFinished != nil {
		if finished, err := s.MaintenanceFinished(repo, stream); err != nil {
			return unknown(err)
		} else if finished {
			return obsolete("maintenance is obsolete: the current pull request is finished")
		}
	}
	maintenance := false
	if feature.Value == DeliveredState {
		maintenance, err = s.WorkgroupEdgePending(repo, stream)
		if err != nil {
			return unknown(err)
		}
	}
	if feature.Value != BuildingState && feature.Value != AssembledState && !maintenance {
		return obsolete("feature no longer authorizes execution")
	}
	if held, err := s.ChangeHeld(repo, stream); err != nil {
		return unknown(err)
	} else if held {
		return pending("workgroup change holds execution")
	}
	if held, err := s.EdgeWaiting(repo, stream); err != nil {
		return unknown(err)
	} else if held {
		return pending("upstream dependency holds execution")
	}
	if approved, err := repo.GroupApproved(stream); err != nil {
		return unknown(err)
	} else if !approved {
		return pending("workgroup approval holds execution")
	}
	latest, _, found, err := seal.Latest(repo, stream)
	if err != nil {
		return unknown(err)
	}
	if !found {
		return unknown(fmt.Errorf("sealed assignment is unavailable"))
	}
	evidence := []admission.Evidence{{Ref: "seal", Version: fmt.Sprint(latest.Seal)},
		{Ref: "spec", Version: fmt.Sprint(latest.Revision.Spec)}, {Ref: "plan", Version: fmt.Sprint(latest.Revision.Plan)}}
	m := NewMasons(s, s.About(repo), repo)
	if n, attempt := climb.AttemptNumber(task.Target.Unit); attempt {
		inner, err := climb.ReadInner(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if inner.Value != climb.InnerClimbing {
			return obsolete("climb no longer authorizes attempts")
		}
		approval, approved, err := climb.ReadApproval(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if !approved {
			return unknown(fmt.Errorf("attempt approval is unavailable"))
		}

		j, found, err := climb.ReadJournal(repo, stream, n)
		if err != nil {
			return unknown(err)
		}
		if !found {
			return unknown(fmt.Errorf("attempt journal is unavailable"))
		}
		if j.Epoch != 0 && j.Epoch != approval.EpochNumber() {
			return obsolete("attempt approval epoch changed")
		}
		if stale, err := climbTaskRecalibrates(repo, m.cfg, stream, approval.SpecRevision, latest.Revision.Spec); err != nil {
			return unknown(err)
		} else if stale {
			return obsolete("attempt approval belongs to another calibration")
		}

		state, err := repo.Workflow(stream, trace.ClimbAttemptSubject(n))
		if err != nil {
			return unknown(err)
		}
		phase := climb.PhaseStarted
		if task.Target.Kind == UnitReviewing {
			phase = climb.PhaseMeasured
		}
		if state.Value != string(phase) {
			return obsolete("attempt phase moved on")
		}
		if task.Target.Kind == UnitReviewing {
			if j.Review != nil {
				return obsolete("attempt verdict is already recorded")
			}
			if j.Decision == nil {
				return unknown(fmt.Errorf("attempt measurement decision is unavailable"))
			}
			if !j.Decision.Keep {
				return obsolete("attempt was discarded by measurement")
			}
		}
		if stale, err := climbTaskRecalibrates(repo, m.cfg, stream, j.SpecRevision, latest.Revision.Spec); err != nil {
			return unknown(err)
		} else if stale {
			return obsolete("attempt calibration was superseded")
		}
		evidence = append(evidence, admission.Evidence{Ref: trace.ClimbJournalID(n), Version: fmt.Sprintf("%s/%s/%s/%d/%d", state.Value, j.Parent, j.Candidate, j.SpecRevision, j.Epoch)})
	} else {
		b, found, err := m.ReadSealed(stream)
		if err != nil {
			return unknown(err)
		}
		if !found {
			return unknown(fmt.Errorf("sealed plan is unavailable"))
		}
		member := false
		for _, unit := range b.plan.Units {
			if unit.ID == task.Target.Unit {
				member = true
			}
		}
		if !member {
			return obsolete("unit is no longer assigned")
		}
		state := b.states[trace.UnitSubject(task.Target.Unit)]
		if state.Value == UnitWaiting {
			th, err := repo.Thread(stream, task.Target.ID)
			if err != nil {
				return unknown(err)
			}
			asked, err := repo.Questions(stream)
			if err != nil {
				return unknown(err)
			}
			waited, delivered, problem, err := waitedQuestion(repo, stream, task.Target.Unit, th, asked)
			if err != nil {
				return unknown(err)
			}
			if problem != "" {
				return unknown(fmt.Errorf("%s", problem))
			}
			if !delivered && !answerReady(waited, th) {
				return pending("unit is waiting for its question or amendment")
			}
			wait, err := LatestUnitTransition(repo, stream, task.Target.Unit)
			if err != nil {
				return unknown(err)
			}
			if wait.From != task.Target.Kind {
				return pending("unit is waiting for another execution phase")
			}
			state.Value = task.Target.Kind
		}
		if state.Value != task.Target.Kind {
			return obsolete("unit phase moved on")
		}
		transitions, err := trace.Read[trace.Transition](repo, stream)
		if err != nil {
			return unknown(err)
		}
		anchor := ""
		for _, tr := range transitions {
			if tr.Subject == trace.UnitSubject(task.Target.Unit) && tr.To == task.Target.Kind &&
				tr.From != UnitWaiting && !strings.HasPrefix(tr.Cause, "question-") {
				anchor = tr.ID
			}
		}
		if anchor == "" {
			return unknown(fmt.Errorf("assignment transition is unavailable"))
		}
		evidence = append(evidence, admission.Evidence{Ref: "assignment", Version: anchor})
		if task.Target.Kind == UnitImplementing && strings.HasPrefix(task.Key, masonAgent(task.Target.Unit)+"-rebase-") {
			paths, rebase, err := m.Conflicts(stream, task.Target.Unit)
			if err != nil {
				return unknown(err)
			}
			if len(paths) == 0 || task.Key != ResolveTurnID(task.Target.Unit, rebase.Rebase) {
				return obsolete("unit conflict resolution was superseded")
			}
			pin, err := json.Marshal(rebase)
			if err != nil {
				return unknown(err)
			}
			evidence = append(evidence, admission.Evidence{Ref: RebaseDocument(task.Target.Unit), Version: string(pin)})
		}
		if task.Target.Kind == UnitReviewing {
			_, identity, err := m.CandidateEvidence(ctx, stream, task.Target.Unit)
			if err != nil {
				return unknown(err)
			}
			evidence = append(evidence, admission.Evidence{Ref: "candidate", Version: fmt.Sprintf("%s/%s/%s/%d", identity.Candidate.Revision, identity.Candidate.BaseRevision, identity.DiffSHA256, identity.Seal)})
		}
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: evidence, Explanation: "sealed execution task remains outstanding"}
}

func climbTaskRecalibrates(repo *trace.Repository, cfg *config.Config, stream config.WorkstreamID, pinned, current int) (bool, error) {
	if pinned == 0 || pinned == current {
		return false, nil
	}
	defaults := climb.DefaultsOf(cfg.HillClimb())
	spec, _, err := climb.SealedSpec(repo, stream, current, defaults)
	if err != nil {
		return false, err
	}
	change, err := climb.Drift(func(stream config.WorkstreamID, revision int) (climb.Spec, error) {
		spec, _, err := climb.SealedSpec(repo, stream, revision, defaults)
		return spec, err
	}, stream, pinned, spec, current)
	return change.Recalibrates(), err
}

func (s *Controller) enqueueTurn(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, pins ...admission.Evidence) (trace.QueuedTurn, error) {
	if s.EnqueueExecution != nil {
		return s.EnqueueExecution(ctx, repo, req, pins...)
	}
	return repo.EnqueueTurn(ctx, req)
}
