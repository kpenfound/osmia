package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

// PlanningTaskFamily identifies drafting and committee contributions.
const PlanningTaskFamily = "planning"

type planningInput struct {
	Action string          `json:"action"`
	Input  json.RawMessage `json:"input"`
	Prefix string          `json:"prefix"`
	Agent  string          `json:"agent"`
}

// PlanningTaskForTurn pins a producer's operation and its governing documents.
func (s *Controller) PlanningTaskForTurn(ctx context.Context, repo *trace.Repository, req trace.TurnRequest) (admission.Task, error) {
	ops, err := repo.Operations(req.Workstream)
	if err != nil {
		return admission.Task{}, err
	}
	for _, record := range ops {
		op := record.Operation
		if op.ID != req.Cause {
			continue
		}
		in, err := planningOperation(op, req.AgentID)
		if err != nil {
			return admission.Task{}, planningUnknown(err).Check(s.Now())
		}
		n, err := strconv.Atoi(strings.TrimPrefix(req.TurnID, in.Prefix))
		if err != nil || n < 1 || req.TurnID != in.Prefix+strconv.Itoa(n) {
			return admission.Task{}, planningUnknown(fmt.Errorf("planning request does not match its operation")).Check(s.Now())
		}
		data, err := json.Marshal(in)
		if err != nil {
			return admission.Task{}, err
		}
		task := admission.Task{Family: PlanningTaskFamily, Key: in.Prefix, Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: in.Action, ID: req.AgentID}, Cause: op.ID, Decision: "contribute", Evidence: []admission.Evidence{{Ref: "planning-input", Version: string(data)}}}
		observed := s.ObservePlanningTask(ctx, repo, task)
		if err := observed.Check(s.Now()); err != nil {
			return admission.Task{}, err
		}
		task.Evidence = observed.Evidence
		return task, task.Validate()
	}
	return admission.Task{}, planningUnknown(fmt.Errorf("planning operation is unavailable")).Check(s.Now())
}

func planningOperation(op coreadapter.Operation, agent string) (planningInput, error) {
	in := planningInput{Action: op.Action, Input: op.Input, Agent: agent}
	if op.Boundary != coreadapter.RunnerBoundary {
		return in, fmt.Errorf("planning operation has no runner boundary")
	}
	switch op.Action {
	case DraftAction:
		draft, err := DecodeDraft(op)
		if err != nil {
			return in, err
		}
		in.Prefix = DraftTurnPrefix(draft.Draft)
	case RoundAction, ReplyAction, RedraftAction:
		round, err := DecodeShed(op, op.Action)
		if err != nil {
			return in, err
		}
		round.Redraft = op.Action == RedraftAction
		in.Prefix = round.TurnPrefix()
		if op.Action == RoundAction {
			in.Prefix = round.MemberPrefix(agent)
		}
	case AmendmentDraftAction:
		var draft AmendmentDraftInput
		if err := json.Unmarshal(op.Input, &draft); err != nil {
			return in, err
		}
		if draft.ID == "" || draft.Resume < 0 {
			return in, fmt.Errorf("amendment draft has no request")
		}
		in.Prefix = "amend-" + draft.ID + "-"
	case AmendmentRoundAction, AmendmentReplyAction:
		var round AmendmentOperation
		if err := json.Unmarshal(op.Input, &round); err != nil {
			return in, err
		}
		if round.ID == "" || round.Round < 0 {
			return in, fmt.Errorf("amendment round has no request")
		}
		in.Prefix = AmendmentReplyPrefix(round.ID, round.RoundNumber())
		if op.Action == AmendmentRoundAction {
			in.Prefix = (RoundInput{Amendment: round.ID, Round: round.RoundNumber()}).MemberPrefix(agent)
		}
	default:
		return in, fmt.Errorf("unsupported planning operation %s", op.Action)
	}
	return in, nil
}

func planningUnknown(err error) admission.Assessment {
	return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
}
func planningObsolete(why string) admission.Assessment {
	return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: why}
}

// ObservePlanningTask reads current phase, pins and missing contribution without advancing workflow.
func (s *Controller) ObservePlanningTask(ctx context.Context, repo *trace.Repository, task admission.Task) admission.Assessment {
	if task.Family != PlanningTaskFamily || task.Target.Project != string(repo.Project()) {
		return planningUnknown(fmt.Errorf("planning task belongs to another authority"))
	}
	var in planningInput
	var inputEvidence admission.Evidence
	for _, e := range task.Evidence {
		if e.Ref == "planning-input" {
			inputEvidence = e
			if err := json.Unmarshal([]byte(e.Version), &in); err != nil {
				return planningUnknown(err)
			}
		}
	}
	if in.Prefix == "" || in.Prefix != task.Key || in.Agent != task.Target.ID || in.Action != task.Target.Kind {
		return planningUnknown(fmt.Errorf("planning input is unavailable or mismatched"))
	}
	stream := config.WorkstreamID(task.Target.Workstream)
	feature, err := repo.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return planningUnknown(err)
	}
	if feature.Value == "abandoned" || feature.Value == "concluded" || feature.Value == "delivered" {
		return planningObsolete("workstream ended")
	}
	if in.Action == DraftAction || in.Action == RoundAction || in.Action == ReplyAction || in.Action == RedraftAction {
		status, err := repo.MemberGroupApprovalStatus(stream)
		if err != nil {
			return planningUnknown(err)
		}
		if status.Found {
			return planningObsolete("owner approved the planning packet")
		}
	}
	ops, err := repo.Operations(stream)
	if err != nil {
		return planningUnknown(err)
	}
	found := false
	for _, record := range ops {
		if record.Operation.ID != task.Cause {
			continue
		}
		original, err := planningOperation(record.Operation, in.Agent)
		if err != nil {
			return planningUnknown(err)
		}
		data, _ := json.Marshal(original)
		expected, _ := json.Marshal(in)
		if string(data) != string(expected) {
			return planningUnknown(fmt.Errorf("planning operation differs from its recorded input"))
		}
		found = true
	}
	if !found {
		return planningUnknown(fmt.Errorf("planning operation is unavailable"))
	}
	th, err := repo.Thread(stream, in.Agent)
	if err != nil {
		return planningUnknown(err)
	}
	committee := in.Action == RoundAction || in.Action == AmendmentRoundAction
	if committee && th.Identity.Role != CommitteeRole || !committee && (in.Agent != ArchitectAgent || th.Identity.Role != ArchitectRole) {
		return planningUnknown(fmt.Errorf("planning contributor does not match its task"))
	}
	evidence := []admission.Evidence{inputEvidence}
	switch in.Action {
	case DraftAction:
		var draft DraftInput
		if err := json.Unmarshal(in.Input, &draft); err != nil {
			return planningUnknown(err)
		}
		if feature.Value != HandedState {
			return planningObsolete("initial drafting phase ended")
		}
		state, err := repo.Workflow(stream, DraftSubject)
		if err != nil {
			return planningUnknown(err)
		}
		kind, n, ok := DraftState(state.Value)
		if !ok || n != draft.Draft || kind != "drafting" && kind != "waiting" {
			return planningObsolete("draft run moved on")
		}
		d := &Drafter{Repository: repo}
		handed, err := d.Handed(stream)
		if err != nil {
			return planningUnknown(err)
		}
		evidence = append(evidence, admission.Evidence{Ref: handed.ID, Version: fmt.Sprint(handed.Revision)})
	case RoundAction, ReplyAction, RedraftAction:
		var round RoundInput
		if err := json.Unmarshal(in.Input, &round); err != nil {
			return planningUnknown(err)
		}
		round.Redraft = in.Action == RedraftAction
		if feature.Value != InShedState {
			return planningObsolete("shed ended")
		}
		state, err := repo.Workflow(stream, ShedSubject)
		if err != nil {
			return planningUnknown(err)
		}
		phase, n, ok := ShedState(state.Value)
		allowed := []string{round.Answering(), "asked"}
		if committee {
			allowed = []string{"round", "waiting"}
		}
		if !ok || n != round.Round || !slices.Contains(allowed, phase) {
			return planningObsolete("shed task moved on")
		}
		pin := round.Pin()
		kind, err := StreamKind(repo, stream)
		if err != nil {
			return planningUnknown(err)
		}
		documents, err := trace.Read[trace.Document](repo, stream)
		if err != nil {
			return planningUnknown(err)
		}
		specFound, planFound := false, !kind.Documents.Planned()
		for _, doc := range documents {
			if doc.ID == kind.Documents.Drafted[0] && doc.Revision == pin.Spec {
				specFound = true
			}
			if doc.ID == "plan" && doc.Revision == pin.Plan {
				planFound = true
			}
		}
		if !specFound || !planFound {
			return planningUnknown(fmt.Errorf("shed's pinned documents are unavailable"))
		}
		evidence = append(evidence, admission.Evidence{Ref: "planning-documents", Version: fmt.Sprintf("%d/%d", pin.Spec, pin.Plan)})
		docs, err := trace.Read[trace.Document](repo, stream)
		if err != nil {
			return planningUnknown(err)
		}
		path := round.Path()
		if committee {
			path = shed.Path(round.Round, in.Agent)
		}
		for _, doc := range docs {
			if doc.Path == path {
				member := ""
				if committee {
					member = in.Agent
				}
				if err := planningContribution(doc.Content, round.Round, member); err != nil {
					return planningUnknown(err)
				}
				return planningObsolete("planning contribution is recorded")
			}
		}
	default:
		if feature.Value != BuildingState && feature.Value != AssembledState {
			return planningObsolete("workstream no longer authorizes amendment planning")
		}
		observed := s.observeAmendmentPlanning(repo, stream, in, evidence)
		if observed.Disposition != admission.Actionable {
			return observed
		}
		evidence = observed.Evidence
	}
	asked, err := repo.Questions(stream)
	if err != nil {
		return planningUnknown(err)
	}
	chain := AskChain(th, in.Prefix, asked)
	for _, question := range asked {
		if question.Asked.AskedBy.ID != in.Agent || chain[question.Asked.Turn] == "" {
			continue
		}
		if question.State == trace.QuestionAnswered {
			if question.Ruling == nil {
				return planningUnknown(fmt.Errorf("planning question's ruling is unavailable"))
			}
			continue
		}
		for _, turn := range th.Turns {
			if turn.Request.TurnID != question.Asked.Turn {
				continue
			}
			origin, _, err := repo.TaskOrigin(turn.Request)
			if err != nil {
				return planningUnknown(err)
			}
			if strings.HasPrefix(origin.TurnID, in.Prefix) {
				return admission.Assessment{Disposition: admission.Pending, Complete: true, Explanation: "planning task waits for its question's answer"}
			}
		}
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: evidence, Explanation: "current planning contribution remains outstanding"}
}

func (s *Controller) observeAmendmentPlanning(repo *trace.Repository, stream config.WorkstreamID, in planningInput, evidence []admission.Evidence) admission.Assessment {
	id, round := "", 0
	phase := "drafting"
	if in.Action == AmendmentDraftAction {
		var draft AmendmentDraftInput
		if err := json.Unmarshal(in.Input, &draft); err != nil {
			return planningUnknown(err)
		}
		id = draft.ID
	} else {
		var op AmendmentOperation
		if err := json.Unmarshal(in.Input, &op); err != nil {
			return planningUnknown(err)
		}
		id, round = op.ID, op.RoundNumber()
		phase = "answering"
		if in.Action == AmendmentRoundAction {
			phase = "debating"
		}
	}
	c, found, err := ReadAmendment(repo, stream, id)
	if err != nil {
		return planningUnknown(err)
	}
	if !found {
		return planningUnknown(fmt.Errorf("amendment request is unavailable"))
	}
	if c.State.Value != phase && !(phase == "drafting" && c.State.Value == AmendmentWaiting) {
		return planningObsolete("amendment planning phase ended")
	}
	if round > 0 && round != c.Round {
		return planningObsolete("amendment round ended")
	}
	latest, _, sealed, err := seal.Latest(repo, stream)
	if err != nil {
		return planningUnknown(err)
	}
	if !sealed {
		return planningUnknown(fmt.Errorf("amendment seal is unavailable"))
	}
	matches, err := AmendmentSealMatches(repo, stream, c.Request.SealRevision, latest)
	if err != nil {
		return planningUnknown(err)
	}
	if !matches || c.Request.Seal != latest.Seal || c.Request.SpecHash != latest.SpecHash {
		return planningObsolete("amendment filing seal was replaced")
	}
	evidence = append(evidence, admission.Evidence{Ref: c.Request.ID, Version: fmt.Sprintf("%d/%d/%s", c.Request.Revision, c.Request.SealRevision, c.Request.SpecHash)})
	docs, err := trace.Read[trace.Document](repo, stream)
	if err != nil {
		return planningUnknown(err)
	}
	path := AmendmentReplyPath(id, round)
	if in.Action == AmendmentRoundAction {
		path = AmendmentRoundPath(id, round, in.Agent)
	}
	for _, doc := range docs {
		if in.Action != AmendmentDraftAction && doc.Path == path {
			member := ""
			if in.Action == AmendmentRoundAction {
				member = in.Agent
			}
			if err := planningContribution(doc.Content, round, member); err != nil {
				return planningUnknown(err)
			}
			return planningObsolete("amendment contribution is recorded")
		}
		if strings.HasPrefix(doc.Path, "amendments/"+id+"/") && (strings.HasSuffix(doc.Path, "/spec.md") || strings.HasSuffix(doc.Path, "/plan.json") || strings.HasSuffix(doc.Path, "/climb-spec.json") || strings.HasSuffix(doc.Path, "/affected.json")) {
			evidence = append(evidence, admission.Evidence{Ref: doc.ID, Version: fmt.Sprint(doc.Revision)})
		}
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: evidence, Explanation: "current amendment contribution remains outstanding"}
}

func obsoletePlanning(err error) (string, bool) {
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
		return "", false
	}
	return blocked.Assessment.Explanation, true
}

func runningClaim(q trace.QueuedTurn) bool {
	return q.Claim != nil && q.Response == nil && q.Admission == nil
}

func suppressedPlanning(q *trace.QueuedTurn) error {
	if q == nil || q.Admission == nil || q.Status() != admission.SuppressedOutcome {
		return nil
	}
	return &admission.Blocked{Assessment: q.Admission.Assessment}
}

func joinPlanningFailures(failures []error) error {
	var obsolete error
	var others []error
	for _, err := range failures {
		if _, ok := obsoletePlanning(err); ok {
			obsolete = err
		} else if err != nil {
			others = append(others, err)
		}
	}
	if len(others) > 0 {
		return errors.Join(others...)
	}
	return obsolete
}

func settleObsoletePlanning(repository *trace.Repository, stream config.WorkstreamID, subject, running string, fail func(reason string) (coreadapter.OperationResult, error), result *coreadapter.OperationResult, err *error) {
	reason, obsolete := obsoletePlanning(*err)
	if !obsolete {
		return
	}
	feature, readErr := repository.Workflow(stream, trace.FeatureSubject)
	if readErr != nil {
		*err = readErr
		return
	}
	phase, readErr := repository.Workflow(stream, subject)
	if readErr != nil {
		*err = readErr
		return
	}
	if Finished(feature.Value) && phase.Value == running {
		*result, *err = fail(reason)
		return
	}
	*result, *err = coreadapter.OperationResult{Outcome: "failed", Evidence: reason}, nil
}

func settleFinishedAmendment(repository *trace.Repository, stream config.WorkstreamID, result *coreadapter.OperationResult, err *error) {
	reason, obsolete := obsoletePlanning(*err)
	if !obsolete {
		return
	}
	feature, readErr := repository.Workflow(stream, trace.FeatureSubject)
	if readErr != nil {
		*err = readErr
	} else if Finished(feature.Value) {
		*result, *err = coreadapter.OperationResult{Outcome: "failed", Evidence: reason}, nil
	}
}

func enqueuePlanning(ctx context.Context, enqueue func(context.Context, *trace.Repository, trace.TurnRequest) (trace.QueuedTurn, error), repo *trace.Repository, req trace.TurnRequest) (trace.QueuedTurn, error) {
	if enqueue != nil {
		return enqueue(ctx, repo, req)
	}
	return repo.EnqueueTurn(ctx, req)
}

func planningContribution(content string, round int, member string) error {
	if member == "" {
		reply, err := shed.ParseReply([]byte(content))
		if err != nil {
			return err
		}
		if reply.Round != round {
			return fmt.Errorf("recorded reply belongs to another round")
		}
		return nil
	}
	record, err := shed.Parse([]byte(content))
	if err != nil {
		return err
	}
	if record.Round != round || record.Member != member {
		return fmt.Errorf("recorded contribution belongs to another member or round")
	}
	return nil
}
