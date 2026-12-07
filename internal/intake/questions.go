package intake

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/trace"
)

// ManagerEvents opens the system prompt of every event turn; the question
// guidance and the workstream's rendered bundle follow it.
const ManagerEvents = "You are the manager for workstream %s. This turn delivers service events, which the prompt lists. The project context in the turn context was assembled when the events were delivered."

// ManagerEventsOtherMember notes, for a workgroup of more than one member,
// that this delivery's events are about a member other than the manager's own
// host workstream, and that the manager must qualify that member's questions.
const ManagerEventsOtherMember = " These events are about workstream %s, a member of your workgroup; answer or escalate one of its questions as \"%s:<number>\"."

// FollowUpGuidance describes conditional observation and deterministic reassessment.
const FollowUpGuidance = "## Keeping work moving\n" +
	"Every action tool reports queued work or why nothing will run. Tell the owner work is under way only when the result shows it queued. " +
	"You may finish without arranging another turn. Go reassesses work and waits deterministically. " +
	"Use follow_up to observe task_result (agent and turn), blocker_removed (an identified unit or question), or outcome_missing (unit, expected merged and an explicit deadline within 24h). " +
	"Name the required decision: resolve_contested with its unit id, or answer_question with its question id. outcome_missing requires resolve_contested for that same unit; healthy ongoing work and known waits stay quiet. " +
	"A newer watch for the member replaces it; action cancel settles it. Pending watches appear in context. False or unknown conditions and automatically handled results create no manager turn. A deadline permits observation, and only live evidence of an outstanding decision authorizes another turn."

func (s *Controller) ManagerEventsSkip(repository *trace.Repository) func(config.WorkstreamID) (bool, error) {
	skip := ManagerSkip(repository)
	return func(stream config.WorkstreamID) (bool, error) {
		if skipped, err := skip(stream); err != nil || skipped {
			return skipped, err
		}
		id, err := repository.CrossRepoWorkgroupOf(stream)
		if err != nil || id == "" {
			return false, err
		}
		g, _, err := repository.CrossRepoWorkgroup(id)
		if err != nil {
			return false, err
		}
		if g.ID != id || len(g.Members) < 2 {
			return false, nil
		}
		return s.WorkgroupFullyRetired(context.Background(), g)
	}
}

// ManagerEventsPrompt returns the system prompt of a workstream's event turns,
// and the context they are delivered with: the project context and the note
// about a member workstream, which change between turns.
// The bundle is assembled from the project's files and the given trace only.
// stream is the member whose events this delivery carries; the manager
// is identified by its workgroup's host, which may be a different
// workstream when stream shares a manager with others.
func (s *Controller) ManagerEventsPrompt(project config.ProjectID, repository *trace.Repository) func(context.Context, config.WorkstreamID) (string, string, error) {
	return func(ctx context.Context, stream config.WorkstreamID) (string, string, error) {
		target, host, bundleStream, closeTarget, err := s.ManagerRepository(ctx, repository, stream)
		if errors.Is(err, ErrWorkgroupJoining) {
			return "", "", fmt.Errorf("%w: %v", events.ErrManagerUnavailable, err)
		}
		if err != nil {
			return "", "", err
		}
		bundleRepo, err := target.ProjectFor(bundleStream)
		if err != nil {
			closeTarget()
			return "", "", err
		}
		context, err := s.ManagerContext(ctx, s.ContextFor(bundleRepo), target, closeTarget, bundleRepo.Project(), bundleStream)
		if err != nil {
			return "", "", err
		}
		note := ""
		if host != stream {
			note = fmt.Sprintf(ManagerEventsOtherMember, stream, stream)
		}
		return fmt.Sprintf(ManagerEvents, host) + "\n\n" + ManagerRolePrompt + "\n\n" + FollowUpGuidance + "\n\n" + ManagerDocumentsGuidance + "\n\n" + DiscoveryGuidance + "\n\n" + questions.Guidance + "\n\n" + AmendmentGuidance + "\n\n" + ContestGuidance + "\n\n" + ObjectionGuidance + "\n\n" + DriftHandbackGuidance + "\n\n" + OwnerWritingGuidance, strings.TrimSpace(note) + "\n\n" + context, nil
	}
}

// Answers returns the pass that queues recorded answers on their askers'
// threads, with the profile each asker would start a new turn with when the
// answer is delivered. Abandoned workstreams keep their answers undelivered,
// and so does a question whose unit merged before its answer arrived: the
// unit's workspace is gone and a merged unit changes only through a
// follow-up.
func (s *Controller) Answers(cfg *config.Config, repository *trace.Repository) *questions.Deliverer {
	return &questions.Deliverer{Enqueue: func(ctx context.Context, req trace.TurnRequest) (trace.QueuedTurn, error) {
		if s.EnqueueAnswer != nil {
			return s.EnqueueAnswer(ctx, repository, req)
		}
		return repository.EnqueueTurn(ctx, req)
	}, Repository: repository, Now: s.Now, Workstreams: func() ([]config.WorkstreamID, error) { return NonSessionWorkstreams(repository) },
		Profile: func(role, agent string) (coreadapter.Profile, error) {
			return s.AgentProfile(cfg, role, agent)
		},
		Skip: func(stream config.WorkstreamID) (bool, error) { return Abandoned(repository, stream) },
		Settled: func(q trace.Question) (bool, error) {
			if q.Unit == "" {
				th, err := repository.Thread(q.Workstream, q.AskedBy.ID)
				if errors.Is(err, os.ErrNotExist) {
					return false, nil
				}
				if err != nil {
					return false, err
				}
				for _, turn := range th.Turns {
					if turn.Request.TurnID != q.Turn {
						continue
					}
					origin, _, err := repository.TaskOrigin(turn.Request)
					if err != nil {
						return false, err
					}
					if th.Identity.Role == CommitteeRole {
						over, _, err := committeeRoundOver(repository, q.Workstream, origin.TurnID)
						if err != nil || over {
							return over, err
						}
					}
					var task admission.Task
					if origin.Task != (admission.Reference{}) {
						delivery, err := repository.TaskDelivery(origin.Task)
						if err != nil {
							return false, err
						}
						if delivery.Task.Family != PlanningTaskFamily {
							return false, nil
						}
						task = delivery.Task
					} else if origin.Actor == DraftingActor || origin.Actor == ShedActor || origin.Actor == ArchitectActor {
						task, err = s.PlanningTaskForTurn(context.Background(), repository, origin)
						if err != nil {
							var blocked *admission.Blocked
							if errors.As(err, &blocked) && blocked.Assessment.Disposition == admission.Obsolete {
								return true, nil
							}
							return false, err
						}
					} else {
						return false, nil
					}
					observed := s.ObservePlanningTask(context.Background(), repository, task).ForTask(task, s.Now())
					if observed.Disposition == admission.Obsolete {
						return true, nil
					}
					if observed.Disposition == admission.Unknown {
						return false, observed.Check(s.Now())
					}
				}
				return false, nil
			}
			state, err := repository.Workflow(q.Workstream, trace.UnitSubject(q.Unit))
			return state.Value == UnitMerged, err
		}}
}
