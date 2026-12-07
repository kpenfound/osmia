package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/flakes"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) notificationDecision(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, source trace.Transition, feature string) (string, admission.Assessment, bool) {
	unknown := func(err error) (string, admission.Assessment, bool) {
		return "", notificationObservation(admission.Unknown, err.Error()), true
	}
	quiet := func(why string) (string, admission.Assessment, bool) {
		return "", notificationObservation(admission.Obsolete, why), true
	}
	if source.Subject == assemblyWaitSubject {
		blockers, err := s.assemblyBlockers(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if !blockers.blocked() || blockers.identity() != source.To {
			return quiet("assembly blockers have resolved or changed")
		}
		return "settle necessary work holding assembly: " + blockers.reason(), admission.Assessment{}, true
	}
	if source.Subject == intake.KindUnrecognisedSubject {
		_, _, registered, err := intake.WorkstreamKind(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if registered || feature == DeliveredState {
			return quiet("the workstream kind requires no manager intervention")
		}
		return "explain the unavailable workstream kind to the owner", admission.Assessment{}, true
	}
	if source.Subject == climb.InnerSubject {
		if feature == BuildingState && climb.Held(source.To) {
			return "resolve held climb calibration", admission.Assessment{}, true
		}
		return quiet("climb progression is handled by its controller or owner gate")
	}
	if source.Subject == intake.DraftSubject {
		if feature == HandedState && source.To == intake.DraftExhausted {
			return "resolve exhausted planning draft", admission.Assessment{}, true
		}
		return quiet("planning draft has progressed or is handled automatically")
	}
	if source.Subject == intake.ShedSubject || source.Subject == intake.OwnerSubject && source.To == intake.SkippedValue || source.Subject == trace.FeatureSubject && source.To == InShedState && source.Cause == intake.SkipTransition {
		if feature != InShedState {
			return quiet("workstream is outside the shed decision")
		}
		owner, err := repo.Workflow(stream, intake.OwnerSubject)
		if err != nil {
			return unknown(err)
		}
		if strings.HasPrefix(owner.Value, "ratified-") {
			return quiet("owner ratification already handles the packet")
		}
		if source.Subject != intake.ShedSubject || strings.HasPrefix(source.To, "concluded-") {
			return "present ratification packet", admission.Assessment{}, true
		}
		if strings.HasPrefix(source.To, "failed-") {
			return "resolve failed shed debate", admission.Assessment{}, true
		}
		return quiet("debate continues through its existing controller")
	}
	if strings.HasPrefix(source.Subject, "amendment_") {
		if feature != BuildingState && feature != AssembledState {
			return quiet("workstream is outside the amendment decision")
		}
		if source.To == intake.AmendmentPresented || source.To == "failed" || strings.HasPrefix(source.To, "failed-") {
			return "resolve " + source.Subject + " " + source.To, admission.Assessment{}, true
		}
		return quiet("amendment progresses through its existing controller")
	}
	if source.Subject == intake.SealSubject {
		if feature == InShedState && strings.HasPrefix(source.To, "failed-") {
			return "resolve failed sealing", admission.Assessment{}, true
		}
		return quiet("sealing has progressed or is handled automatically")
	}
	if source.Subject == lifecycle.ProjectSpecDraftSubject || source.Subject == lifecycle.ChangeNoticeSubject {
		target, host, _, close, err := s.managerRepository(ctx, repo, stream)
		if err != nil {
			return unknown(err)
		}
		defer close()
		if source.Subject == lifecycle.ProjectSpecDraftSubject {
			state, err := target.Workflow(host, lifecycle.ProjectSpecDraftSubject)
			if err != nil {
				return unknown(err)
			}
			transitions, err := trace.Read[trace.Transition](target, host)
			if err != nil {
				return unknown(err)
			}
			var latest trace.Transition
			for _, transition := range transitions {
				if transition.Subject == lifecycle.ProjectSpecDraftSubject {
					latest = transition
				}
			}
			if state.Value == "failed" && latest.ID == source.Cause {
				return "resolve exhausted shared spec draft", admission.Assessment{}, true
			}
			return quiet("shared spec drafting has progressed or is handled automatically")
		}
		changes, err := lifecycle.ReadChanges(target, host)
		if err != nil {
			return unknown(err)
		}
		for _, change := range changes {
			if lifecycle.WorkgroupChangeDocument(change.ID) == source.Cause && change.State == "failed" && change.Decision == nil {
				return "resolve failed workgroup change", admission.Assessment{}, true
			}
		}
		return quiet("workgroup change failure has been resolved or superseded")
	}
	if strings.HasPrefix(source.Subject, "flake-notice-") {
		groups, err := s.flakeStore(repo).Groups()
		if err != nil {
			return unknown(err)
		}
		for _, group := range groups {
			for _, occurrence := range group.Occurrences {
				if occurrence.Source.Workstream == stream && flakeNoticeSubject(occurrence.Run) == source.Subject && occurrence.Decision.State == flakes.Pending {
					return "decide pending flaky check occurrence", admission.Assessment{}, true
				}
			}
		}
		return quiet("flaky check occurrences already have decisions")
	}
	if source.Subject == execution.CheckBlockedSubject(source.Unit) || source.Subject == execution.ReviewBlockedSubject(source.Unit) {
		state, err := repo.Workflow(stream, trace.UnitSubject(source.Unit))
		if err != nil {
			return unknown(err)
		}
		expected := UnitChecking
		if source.Subject == execution.ReviewBlockedSubject(source.Unit) {
			expected = UnitReviewing
		}
		if state.Value != expected {
			return quiet("unit no longer waits for blocked evidence")
		}
		threads, err := repo.Threads(stream)
		if err != nil {
			return unknown(err)
		}
		for _, th := range threads {
			if th.Identity.Role == trace.Manager {
				continue
			}
			for _, q := range th.Turns {
				if q.Request.Unit == source.Unit && q.CompletedAt.IsZero() {
					return quiet("authorized worker work already handles this evidence")
				}
			}
		}
		return "resolve blocked unit evidence", admission.Assessment{}, true
	}
	if source.Subject == delivery.PublicationSubject || source.Subject == delivery.LandingSubject {
		if strings.HasPrefix(source.To, "failed-") || strings.HasPrefix(source.To, "refused-") || strings.HasPrefix(source.To, "held-") {
			feature, err := repo.Workflow(stream, trace.FeatureSubject)
			if err != nil {
				return unknown(err)
			}
			if feature.Value == "assembled" {
				return "resolve failed delivery", admission.Assessment{}, true
			}
		}
		return quiet("ordinary delivery progression requires no manager decision")
	}
	var review, push int
	if n, err := fmt.Sscanf(source.Subject, "final-review-%d-credential", &review); n == 1 && err == nil && source.Subject == fmt.Sprintf("final-review-%d-credential", review) {
		wait, err := delivery.CredentialWait(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if wait == "" {
			return quiet("delivery no longer waits for credentials")
		}
		return "explain missing delivery credentials to the owner", admission.Assessment{}, true
	}
	if n, err := fmt.Sscanf(source.Subject, "final-checks-%d-push-%d-load", &review, &push); n == 2 && err == nil && source.Subject == fmt.Sprintf("final-checks-%d-push-%d-load", review, push) {
		current, found, err := delivery.CurrentPush(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if !found || current.Review != review || current.Number != push {
			return quiet("missing-check notice concerns a superseded push")
		}
		runs, err := finalCheckRuns(repo, stream)
		if err != nil {
			return unknown(err)
		}
		for _, run := range runs {
			if run.Source == api.CheckSourcePullRequest && run.Push == push && run.PushedCommit == current.Commit && (run.Status == "passed" || run.Status == "failed" || run.Status == delivery.ChecksContinued) {
				return quiet("the pushed commit has a settled check outcome")
			}
		}
		choice, found, err := delivery.ReadChecksChoice(repo, stream, push)
		if err != nil {
			return unknown(err)
		}
		if found && choice.Concerns(current) && choice.State != delivery.ChecksChoiceObsolete {
			return quiet("the existing owner choice handles missing check results")
		}
		return "investigate missing results for the current push", admission.Assessment{}, true
	}
	if strings.HasPrefix(source.Subject, "flake-evidence-") || source.Subject == loopGuardSubject || source.Subject == lifecycle.BaseRefreshAction || source.Subject == lifecycle.BaseWaitSubject || source.Subject == lifecycle.EdgeWaitSubject {
		return quiet("current workflow or owner gate handles the observation")
	}
	return "", admission.Assessment{}, false
}
