package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/events"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/trace"
)

const notificationFamily = "manager-notification"

func notificationObservation(disposition admission.Disposition, explanation string) admission.Assessment {
	return admission.Assessment{Disposition: disposition, Complete: disposition != admission.Unknown, Explanation: explanation}
}

func (s *Service) notificationTask(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, entry trace.OutboxEntry) (admission.Task, admission.Assessment) {
	task, observed := s.notificationSource(ctx, repo, stream, entry)
	if task.Family == notificationFamily && observed.Disposition == admission.Actionable && len(task.Evidence) > 1 {
		if delegated, handled := s.watchedNotification(ctx, repo, stream, task); handled {
			return task, delegated
		}
	}
	return task, observed
}

func (s *Service) notificationSource(ctx context.Context, repo *trace.Repository, stream config.WorkstreamID, entry trace.OutboxEntry) (admission.Task, admission.Assessment) {
	unknown := func(err error) (admission.Task, admission.Assessment) {
		if errors.Is(err, trace.ErrMemberRetired) {
			return admission.Task{}, notificationObservation(admission.Obsolete, "notification member is retired")
		}
		return admission.Task{}, notificationObservation(admission.Unknown, err.Error())
	}
	if entry.Event.Kind == trace.ProgressKind || entry.Event.Kind == trace.UpstreamMovedKind {
		return admission.Task{}, notificationObservation(admission.Obsolete, "routine progress requires no manager decision")
	}
	transitions, err := trace.Read[trace.Transition](repo, stream)
	if err != nil {
		return unknown(err)
	}
	var source trace.Transition
	for _, tr := range transitions {
		if tr.ID == entry.TransitionID {
			source = tr
			break
		}
	}
	if source.ID == "" {
		return unknown(fmt.Errorf("notification source transition is unavailable"))
	}
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return unknown(err)
	}
	if feature.Value == "abandoned" {
		return admission.Task{}, notificationObservation(admission.Obsolete, "notification target is abandoned")
	}
	routes, err := router.Records(repo, stream)
	if err != nil {
		return unknown(err)
	}
	for _, route := range routes {
		name := router.Name(route.Occurrence)
		if route.Transition != source.ID && source.Subject != "route-"+name && (route.Task == nil || source.Cause != route.Task.Identity()) {
			continue
		}
		if route.Task != nil {
			return *route.Task, s.resolveTask(ctx, *route.Task)
		}
		if route.State == router.StateOwner {
			return admission.Task{}, notificationObservation(admission.Obsolete, "the existing owner gate holds the routed decision")
		}
		if route.State == router.StateHeld || route.State == router.StateRefused {
			state, err := repo.Workflow(stream, route.Subject)
			if err != nil {
				return unknown(err)
			}
			if state.Value != route.From || state.Version != route.Version {
				return admission.Task{}, notificationObservation(admission.Obsolete, "routed subject has progressed")
			}
			return notificationReason(repo, stream, entry, source, "resolve held route "+route.Occurrence)
		}
	}
	if source.Actor == stallActor || router.IsJournal(source.Subject) {
		return unknown(fmt.Errorf("notification route authority is unavailable"))
	}
	state, err := repo.Workflow(stream, source.Subject)
	if err != nil {
		return unknown(err)
	}
	if state.Value != source.To {
		return admission.Task{}, notificationObservation(admission.Obsolete, "notification source has progressed")
	}
	current := trace.Transition{}
	for _, tr := range transitions {
		if tr.Subject == source.Subject {
			current = tr
		}
	}
	occurrence := source.ID
	if openDiscovery(source) {
		if occurrence, err = discoveryOccurrence(repo, stream, transitions, source); err != nil {
			return unknown(err)
		}
	} else if current.ID != source.ID {
		occurrence = ""
	}
	if occurrence == "" {
		return admission.Task{}, notificationObservation(admission.Obsolete, "notification occurrence has been superseded")
	}
	if decision, observed, handled := s.notificationDecision(ctx, repo, stream, source, feature.Value); handled {
		if decision != "" {
			return notificationReason(repo, stream, entry, source, decision)
		}
		return admission.Task{}, observed
	}
	switch {
	case strings.HasPrefix(source.Subject, "owner-question-discovery-"):
		q, found, err := intake.LatestDiscoveryQuestion(repo, stream, strings.TrimPrefix(source.Subject, "owner-question-"))
		if err != nil {
			return unknown(err)
		}
		if !found {
			return unknown(fmt.Errorf("discovery owner question is unavailable"))
		}
		if q.State != intake.DiscoveryQuestionRuled {
			return admission.Task{}, notificationObservation(admission.Obsolete, "discovery question awaits the owner or its ruling is settled")
		}
		return notificationReason(repo, stream, entry, source, "carry out owner ruling for discovery "+q.Discovery, decisionEvidence(repo, stream, q.Document.ID, q.Document.Revision))
	case strings.HasPrefix(source.Subject, "question_"):
		questions, err := repo.Questions(stream)
		if err != nil {
			return unknown(err)
		}
		for _, q := range questions {
			if source.Subject == trace.QuestionSubject(q.Asked.ID) && q.State == trace.QuestionRuled && q.Ruling != nil && q.Ruling.ReturnedAnswer == "" {
				return notificationReason(repo, stream, entry, source, "relay owner ruling "+q.Asked.ID, decisionEvidence(repo, stream, "ruling/"+q.Asked.ID, q.Ruling.Revision))
			}
			if source.Subject == trace.QuestionSubject(q.Asked.ID) && q.State == trace.QuestionOpen && q.Ruling == nil {
				if q.Asked.Unit != "" {
					unit, err := repo.Workflow(stream, trace.UnitSubject(q.Asked.Unit))
					if err != nil {
						return unknown(err)
					}
					if unit.Value == UnitMerged {
						return admission.Task{}, notificationObservation(admission.Obsolete, "question target is merged")
					}
				}
				return notificationReason(repo, stream, entry, source, "answer question "+q.Asked.ID, decisionEvidence(repo, stream, source.Subject, q.Latest.Revision))
			}
		}
		return admission.Task{}, notificationObservation(admission.Obsolete, "question is answered or awaits the owner")
	case source.Subject == delivery.FinalReviewSubject:
		report, found, err := delivery.LatestFinalReport(repo, stream)
		if err != nil {
			return unknown(err)
		}
		if !found {
			return unknown(fmt.Errorf("final report is unavailable"))
		}
		if feature.Value != AssembledState && feature.Value != DeliveredState {
			return admission.Task{}, notificationObservation(admission.Obsolete, "final review target has returned to another workflow stage")
		}
		if source.To != fmt.Sprintf("%s-%d", report.Outcome, report.Review) || feature.Value == DeliveredState && !report.Maintenance {
			return admission.Task{}, notificationObservation(admission.Obsolete, "final review outcome has been superseded")
		}
		if report.Outcome != delivery.FinalReviewed {
			return notificationReason(repo, stream, entry, source, "resolve failed final review")
		}
		needed, err := s.delivery().ManagerBriefNeeded(ctx, repo, stream)
		if err != nil {
			return unknown(err)
		}
		if !needed {
			return admission.Task{}, notificationObservation(admission.Obsolete, "delivery brief is recorded or the current delivery gate requires no brief")
		}
		return notificationReason(repo, stream, entry, source, "record delivery brief")
	case source.Subject == intake.DesignHandoffTitleSubject:
		statuses, err := trace.Read[trace.Status](repo, stream)
		if err != nil {
			return unknown(err)
		}
		if len(statuses) > 0 {
			return admission.Task{}, notificationObservation(admission.Obsolete, "owner-started work already has a title")
		}
		return notificationReason(repo, stream, entry, source, "title owner-started work")
	case source.To == "contested" && source.Unit != "" && source.Subject == trace.UnitSubject(source.Unit):
		contest, found, err := execution.UnitContest(repo, stream, source.Unit)
		if err != nil {
			return unknown(err)
		}
		if !found {
			return unknown(fmt.Errorf("contested unit has no current contest"))
		}
		raised, _, err := execution.ContestRaised(repo, stream, source.Unit, contest)
		if err != nil {
			return unknown(err)
		}
		if raised {
			return admission.Task{}, notificationObservation(admission.Obsolete, "contest is already ruled on or reserved for the owner")
		}
		return notificationReason(repo, stream, entry, source, "resolve contested unit "+source.Unit, decisionEvidence(repo, stream, contest.ID, contest.Revision))
	case openDiscovery(source):
		return notificationOccurrence(repo, stream, entry, source, occurrence, discoveryDecision)
	case source.Subject == "memory-watch" || source.Subject == intake.FactoryPolicySubject || source.Subject == trace.FeatureSubject ||
		strings.HasPrefix(source.Subject, "unit-") || strings.HasPrefix(source.Subject, "amendment_") ||
		source.Subject == "base-wait" || source.Subject == "edge-wait" || source.Subject == trace.OperationNoticeSubject:
		return admission.Task{}, notificationObservation(admission.Obsolete, "existing workflow handles this observation")
	default:
		return admission.Task{}, notificationObservation(admission.Obsolete, "notification carries no supported concrete task or decision")
	}
}

func notificationReason(repo *trace.Repository, stream config.WorkstreamID, entry trace.OutboxEntry, source trace.Transition, decision string, proof ...admission.Evidence) (admission.Task, admission.Assessment) {
	return notificationOccurrence(repo, stream, entry, source, source.ID, decision, proof...)
}

func notificationOccurrence(repo *trace.Repository, stream config.WorkstreamID, entry trace.OutboxEntry, source trace.Transition, occurrence, decision string, proof ...admission.Evidence) (admission.Task, admission.Assessment) {
	evidence := append([]admission.Evidence{{Ref: source.Subject, Version: occurrence}}, proof...)
	task := admission.Task{Family: notificationFamily, Key: source.Subject, Target: admission.Target{Project: string(repo.Project()), Workstream: string(stream), Kind: "notification", ID: source.Subject}, Cause: source.ID + "/" + entry.Event.ID, Decision: decision, Evidence: evidence}
	return task, admission.Assessment{Disposition: admission.Actionable, Complete: true, Explanation: decision, Evidence: evidence}
}

func (s *Service) resolveNotification(ctx context.Context, task admission.Task) admission.Assessment {
	if s.store != nil {
		if _, archived := s.archivedWorkstream(task.Target.Workstream); archived {
			return notificationObservation(admission.Obsolete, "notification member is archived")
		}
	}
	_, projects := s.runtimes()
	for _, project := range projects {
		if string(project.id) != task.Target.Project {
			continue
		}
		return s.observeNotification(ctx, project.repository, task)
	}
	return notificationObservation(admission.Unknown, "notification source project is unavailable")
}

func (s *Service) observeNotification(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	if task.Target.Kind == "creation-refusal" {
		return s.creationRefusal(repo, task)
	}
	entries, err := repo.Outbox(config.WorkstreamID(task.Target.Workstream))
	if err != nil {
		if errors.Is(err, trace.ErrMemberRetired) {
			return notificationObservation(admission.Obsolete, "notification member is retired")
		}
		return notificationObservation(admission.Unknown, err.Error())
	}
	for _, entry := range entries {
		transition, event, _ := strings.Cut(task.Cause, "/")
		if entry.TransitionID == transition && entry.Event.ID == event {
			_, observed := s.notificationTask(ctx, repo, config.WorkstreamID(task.Target.Workstream), entry)
			return observed
		}
	}
	return notificationObservation(admission.Unknown, "notification source event is unavailable")
}

func (s *Service) enqueueNotification(ctx context.Context, target *trace.Repository, task admission.Task, req trace.TurnRequest) error {
	evidence, err := json.Marshal(task.Evidence)
	if err != nil {
		return err
	}
	req.Prompt = fmt.Sprintf("Required decision: %s.\nSource member: %s/%s.\nCurrent evidence: %s.\n\n%s", task.Decision, task.Target.Project, task.Target.Workstream, evidence, req.Prompt)
	port := s.taskAdmission(target)
	if task.Family == notificationFamily {
		host, err := target.ManagerHost(req.Workstream)
		if err != nil {
			return err
		}
		deliveries, err := target.TaskDeliveries(host)
		if err != nil {
			return err
		}
		for _, delivery := range deliveries {
			if !sameManagerDecision(delivery.Task, task) || port.Assess(ctx, delivery.Reference).Disposition != admission.Actionable {
				continue
			}
			if _, err := port.Enqueue(ctx, delivery.Reference); err != nil {
				return err
			}
			return &admission.Blocked{Assessment: notificationObservation(admission.Obsolete, "a conditional watch owns this decision delivery")}
		}
	}
	root := req
	root.ID, root.TurnID = "", ""
	reservation, err := port.Reserve(ctx, task, root)
	if err != nil {
		return err
	}
	thread, err := target.Thread(reservation.Request.Workstream, reservation.Request.AgentID)
	if err != nil {
		return err
	}
	var last *trace.QueuedTurn
	for i := range thread.Turns {
		q := &thread.Turns[i]
		if q.Request.Task == reservation.Reference {
			last = q
		}
	}
	if last == nil {
		_, err = port.Enqueue(ctx, reservation.Reference)
		return err
	}
	if last.CompletedAt.IsZero() || last.Status() != "failed" && last.Status() != "interrupted" {
		return nil
	}
	req.Task, req.Cause, req.ParentTurn = reservation.Reference, last.Response.ID, last.Request.TurnID
	for _, accepted := range reservation.Continuations {
		if accepted.Cause == req.Cause {
			req = accepted
			break
		}
	}
	_, err = s.enqueueContinuation(ctx, target, req)
	return err
}

func (s *Service) legacyNotification(ctx context.Context, store *trace.Repository, req trace.TurnRequest) (admission.Assessment, bool) {
	if req.AgentID != trace.Manager {
		return admission.Assessment{}, false
	}
	if req.Actor == recoveryActor {
		th, err := store.Thread(req.Workstream, req.AgentID)
		if err != nil {
			return notificationObservation(admission.Unknown, err.Error()), true
		}
		for range len(th.Turns) {
			if req.Actor != recoveryActor {
				break
			}
			found := false
			for _, q := range th.Turns {
				if q.Response != nil && q.Response.ID == req.Cause {
					req, found = q.Request, true
					break
				}
			}
			if !found {
				return notificationObservation(admission.Unknown, "notification continuation ancestry is unavailable"), true
			}
		}
	}
	if req.Actor == intake.ServiceActor && strings.HasPrefix(req.TurnID, "design-project-refused-") {
		task := creationRefusalTask(store, req)
		return s.creationRefusal(store, task), true
	}
	if req.Actor == intake.AmendmentActor && strings.HasPrefix(req.TurnID, "change-") && strings.HasSuffix(req.TurnID, "-impact") {
		return notificationObservation(admission.Obsolete, "impact approval is already presented in the owner's conversation"), true
	}
	if req.Actor != events.Actor {
		return admission.Assessment{}, false
	}
	_, projects := s.runtimes()
	unknown := notificationObservation(admission.Unknown, "legacy notification source is unavailable")
	var observations []admission.Assessment
	for _, project := range projects {
		streams, err := project.repository.Workstreams()
		if err != nil {
			return notificationObservation(admission.Unknown, err.Error()), true
		}
		for _, stream := range streams {
			entries, err := project.repository.Outbox(stream)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return notificationObservation(admission.Unknown, err.Error()), true
			}
			for _, entry := range entries {
				if !slices.ContainsFunc(entry.History, func(a trace.DeliveryAction) bool { return a.Kind == "claim" && events.TurnID(a.Token) == req.TurnID }) {
					continue
				}
				_, observed := s.notificationTask(ctx, project.repository, stream, entry)
				observations = append(observations, observed)
			}
		}
	}
	for _, observed := range observations {
		if observed.Disposition == admission.Actionable {
			return observed, true
		}
		if observed.Disposition == admission.Unknown {
			return unknown, true
		}
	}
	if len(observations) > 0 {
		return notificationObservation(admission.Obsolete, "legacy notification no longer requires a decision"), true
	}
	return unknown, true
}

func creationRefusalTask(repo *trace.Repository, req trace.TurnRequest) admission.Task {
	return admission.Task{Family: notificationFamily, Key: intake.DesignCreationRefusalSubject, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: "creation-refusal", ID: req.Cause}, Cause: req.Cause, Decision: "explain unresolved project creation refusal", Evidence: []admission.Evidence{{Ref: intake.DesignCreationRefusalSubject, Version: req.Cause}}}
}

func (s *Service) enqueueCreationRefusal(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) error {
	err := s.enqueueNotification(ctx, repo, creationRefusalTask(repo, req), req)
	var blocked *admission.Blocked
	if errors.As(err, &blocked) {
		return nil
	}
	return err
}

func (s *Service) creationRefusal(repo *trace.Repository, task admission.Task) admission.Assessment {
	stream := config.WorkstreamID(task.Target.Workstream)
	intent, found, err := intake.DesignStartIntentOf(repo, stream)
	if err != nil || !found || intent.NewProject == nil {
		if err != nil {
			return notificationObservation(admission.Unknown, err.Error())
		}
		return notificationObservation(admission.Obsolete, "design creation intent is no longer outstanding")
	}
	refusal, found, err := intake.DesignCreationRefusal(repo, stream)
	if err != nil {
		return notificationObservation(admission.Unknown, err.Error())
	}
	if !found || refusal.ID != task.Cause {
		return notificationObservation(admission.Obsolete, "project creation refusal is superseded")
	}
	state, readError := s.ProjectCreation(intent.Creation)
	if readError != nil {
		return notificationObservation(admission.Unknown, readError.Message)
	}
	if state.State != api.CreationNotStarted {
		return notificationObservation(admission.Obsolete, "project creation is progressing or complete")
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence, Explanation: task.Decision}
}
