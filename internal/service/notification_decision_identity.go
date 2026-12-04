package service

import (
	"context"
	"fmt"
	"slices"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

func decisionEvidence(repo *trace.Repository, stream config.WorkstreamID, ref string, version int) admission.Evidence {
	return admission.Evidence{Ref: fmt.Sprintf("%s/%s/%s", repo.Project(), stream, ref), Version: fmt.Sprint(version)}
}

func sameManagerDecision(watch, notification admission.Task) bool {
	if watch.Family != followUpFamily || notification.Family != notificationFamily || watch.Target.Member != notification.Target.Workstream {
		return false
	}
	switch watch.Target.Kind {
	case "answer_question":
		if notification.Key != trace.QuestionSubject(watch.Target.ID) {
			return false
		}
	case "resolve_contested":
		if notification.Key != trace.UnitSubject(watch.Target.ID) {
			return false
		}
	default:
		return false
	}
	for _, evidence := range notification.Evidence[1:] {
		if slices.Contains(watch.Evidence, evidence) {
			return true
		}
	}
	return false
}

func (s *Service) watchedNotification(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, task admission.Task) (admission.Assessment, bool) {
	target, host, _, close, err := s.managerRepositoryForRead(ctx, repo, stream)
	if err != nil {
		return notificationObservation(admission.Unknown, err.Error()), true
	}
	defer close()
	watches, err := readFollowUps(target, host)
	if err != nil {
		return notificationObservation(admission.Unknown, err.Error()), true
	}
	f := followUps{now: s.now, archived: s.archivedWorkstream}
	for _, watch := range watches.latest {
		if watch.Workstream != stream || watch.State != followUpPending && watch.State != followUpFired {
			continue
		}
		var subject string
		switch watch.Decision.Kind {
		case "answer_question":
			subject = trace.QuestionSubject(watch.Decision.ID)
		case "resolve_contested":
			subject = trace.UnitSubject(watch.Decision.ID)
		default:
			continue
		}
		if task.Key != subject {
			continue
		}
		observed := f.assess(ctx, target, host, &watch).Normalize(s.now())
		if observed.Disposition == admission.Obsolete {
			continue
		}
		if observed.Disposition == admission.Unknown {
			return observed, true
		}
		if watch.Delivery != (admission.Reference{}) {
			th, err := target.Thread(host, trace.Manager)
			if err != nil {
				return notificationObservation(admission.Unknown, err.Error()), true
			}
			for _, turn := range th.Turns {
				if turn.Request.Task == watch.Delivery && (turn.Response != nil || slices.ContainsFunc(turn.Attempts, func(a trace.TurnAttempt) bool { return a.Admission == nil })) {
					return notificationObservation(admission.Obsolete, "the conditional watch delivered this decision"), true
				}
			}
		}
		return notificationObservation(admission.Pending, "a structured watch controls observation of this decision"), true
	}
	return admission.Assessment{}, false
}
