package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/trace"
)

type watchCondition struct {
	Kind     string        `json:"kind"`
	Agent    string        `json:"agent,omitempty"`
	Turn     string        `json:"turn,omitempty"`
	Blocker  *watchBlocker `json:"blocker,omitempty"`
	Unit     string        `json:"unit,omitempty"`
	Expected string        `json:"expected,omitempty"`
	Deadline time.Time     `json:"deadline,omitzero"`
}

type watchBlocker struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type watchDecision struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const watchSchema = `{"type":"object","properties":{"action":{"type":"string","enum":["watch","cancel"]},"workstream":{"type":"string"},"condition":{"oneOf":[{"type":"object","properties":{"kind":{"const":"task_result"},"agent":{"type":"string"},"turn":{"type":"string"}},"required":["kind","agent","turn"],"additionalProperties":false},{"type":"object","properties":{"kind":{"const":"blocker_removed"},"blocker":{"type":"object","properties":{"kind":{"enum":["unit","question"]},"id":{"type":"string"}},"required":["kind","id"],"additionalProperties":false}},"required":["kind","blocker"],"additionalProperties":false},{"type":"object","properties":{"kind":{"const":"outcome_missing"},"unit":{"type":"string"},"expected":{"const":"merged"},"deadline":{"type":"string","format":"date-time"}},"required":["kind","unit","expected","deadline"],"additionalProperties":false}]},"decision":{"type":"object","properties":{"kind":{"enum":["resolve_contested","answer_question"]},"id":{"type":"string"}},"required":["kind","id"],"additionalProperties":false}},"additionalProperties":false}`

func watchKey(s string) bool {
	return s != "" && len(s) <= 200 && !strings.ContainsAny(s, "/\\\n\r\t ") && s != "." && s != ".."
}

func watchUnit(r *trace.Repository, stream config.WorkstreamID, id string) (trace.WorkflowState, error) {
	if !watchKey(id) {
		return trace.WorkflowState{}, fmt.Errorf("unit must name an existing unit")
	}
	state, err := r.Workflow(stream, trace.UnitSubject(id))
	if err == nil && state.Version == 0 {
		err = fmt.Errorf("unit %s does not exist", id)
	}
	if err == nil && !slices.Contains([]string{UnitPlanned, UnitReady, UnitImplementing, UnitChecking, UnitReviewing, UnitApproved, UnitMerged, UnitWaiting, UnitContested, UnitRemoved}, state.Value) {
		err = fmt.Errorf("unit %s has unknown state %q", id, state.Value)
	}
	return state, err
}

func watchQuestion(r *trace.Repository, stream config.WorkstreamID, id string) (trace.QuestionState, error) {
	if !watchKey(id) {
		return trace.QuestionState{}, fmt.Errorf("question must name an existing question")
	}
	questions, err := r.Questions(stream)
	if err != nil {
		return trace.QuestionState{}, err
	}
	for _, q := range questions {
		if q.Asked.ID == id {
			if !slices.Contains([]string{trace.QuestionOpen, trace.QuestionEscalated, trace.QuestionRuled, trace.QuestionAnswered, trace.QuestionRouted}, q.State) {
				return q, fmt.Errorf("question %s has unknown state %q", id, q.State)
			}
			return q, nil
		}
	}
	return trace.QuestionState{}, fmt.Errorf("question %s does not exist", id)
}

func watchTurn(r *trace.Repository, stream config.WorkstreamID, c watchCondition) (trace.QueuedTurn, error) {
	if !watchKey(c.Agent) || !watchKey(c.Turn) {
		return trace.QueuedTurn{}, fmt.Errorf("agent and turn must identify an existing task")
	}
	th, err := r.Thread(stream, c.Agent)
	if err != nil {
		return trace.QueuedTurn{}, err
	}
	if th.Identity.Role == trace.Manager || th.Identity.Role == "designer" || th.Identity.Role == "session" {
		return trace.QueuedTurn{}, fmt.Errorf("task_result requires a worker task")
	}
	for _, q := range th.Turns {
		if q.Request.TurnID == c.Turn {
			return q, nil
		}
	}
	return trace.QueuedTurn{}, fmt.Errorf("turn %s does not exist in %s", c.Turn, c.Agent)
}

func validateWatch(r *trace.Repository, stream config.WorkstreamID, c watchCondition, d watchDecision, now time.Time) ([]admission.Evidence, uint64, error) {
	var evidence []admission.Evidence
	var version uint64
	add := func(ref string, v any) {
		evidence = append(evidence, admission.Evidence{Ref: ref, Version: fmt.Sprint(v)})
	}
	switch d.Kind {
	case "resolve_contested":
		state, err := watchUnit(r, stream, d.ID)
		if err != nil {
			return nil, 0, err
		}
		add(trace.UnitSubject(d.ID), state.Version)
		if state.Value == UnitMerged {
			return nil, 0, fmt.Errorf("unit %s is already merged", d.ID)
		}
		if state.Value == UnitRemoved {
			return nil, 0, fmt.Errorf("unit %s was removed from the plan", d.ID)
		}
		if state.Value == UnitContested {
			version = state.Version
		}
	case "answer_question":
		q, err := watchQuestion(r, stream, d.ID)
		if err != nil {
			return nil, 0, err
		}
		if q.State != trace.QuestionOpen || q.Ruling != nil {
			return nil, 0, fmt.Errorf("question %s has no outstanding manager answer", d.ID)
		}
		add(trace.QuestionSubject(d.ID), q.Latest.Revision)
	default:
		return nil, 0, fmt.Errorf("unsupported decision kind %q", d.Kind)
	}
	switch c.Kind {
	case "task_result":
		if c.Blocker != nil || c.Unit != "" || c.Expected != "" || !c.Deadline.IsZero() {
			return nil, 0, fmt.Errorf("task_result accepts only agent and turn")
		}
		q, err := watchTurn(r, stream, c)
		if err != nil {
			return nil, 0, err
		}
		if d.Kind == "resolve_contested" && q.Request.Unit != d.ID {
			return nil, 0, fmt.Errorf("task must belong to decision unit %s", d.ID)
		}
		if d.Kind == "answer_question" {
			question, err := watchQuestion(r, stream, d.ID)
			if err != nil {
				return nil, 0, err
			}
			if question.Asked.Thread != q.Request.ThreadID || question.Asked.Turn != c.Turn {
				return nil, 0, fmt.Errorf("question must originate in the named task")
			}
		}
		add(q.Request.ID, q.Request.Revision)
	case "blocker_removed":
		if c.Agent != "" || c.Turn != "" || c.Unit != "" || c.Expected != "" || !c.Deadline.IsZero() || c.Blocker == nil {
			return nil, 0, fmt.Errorf("blocker_removed accepts only an identified blocker")
		}
		switch c.Blocker.Kind {
		case "unit":
			state, err := watchUnit(r, stream, c.Blocker.ID)
			if err != nil {
				return nil, 0, err
			}
			add(trace.UnitSubject(c.Blocker.ID), state.Version)
		case "question":
			q, err := watchQuestion(r, stream, c.Blocker.ID)
			if err != nil {
				return nil, 0, err
			}
			add(trace.QuestionSubject(q.Asked.ID), q.Latest.Revision)
		default:
			return nil, 0, fmt.Errorf("blocker kind must be unit or question")
		}
		if (d.Kind == "resolve_contested" && c.Blocker.Kind == "unit" || d.Kind == "answer_question" && c.Blocker.Kind == "question") && d.ID == c.Blocker.ID {
			return nil, 0, fmt.Errorf("blocker must be distinct from the outstanding decision")
		}
	case "outcome_missing":
		if c.Agent != "" || c.Turn != "" || c.Blocker != nil || c.Expected != UnitMerged || !c.Deadline.After(now) || c.Deadline.After(now.Add(24*time.Hour)) {
			return nil, 0, fmt.Errorf("outcome_missing requires expected merged and a future deadline within 24h")
		}
		if d.Kind != "resolve_contested" || d.ID != c.Unit {
			return nil, 0, fmt.Errorf("outcome_missing requires resolve_contested for its unit; ongoing work and known waits remain pending")
		}
		state, err := watchUnit(r, stream, c.Unit)
		if err != nil {
			return nil, 0, err
		}
		add(trace.UnitSubject(c.Unit), state.Version)
	default:
		return nil, 0, fmt.Errorf("unsupported condition kind %q", c.Kind)
	}
	return evidence, version, nil
}

func (f followUps) assess(ctx context.Context, r *trace.Repository, host config.WorkstreamID, x *followUp) admission.Assessment {
	now := f.now()
	result := func(state admission.Disposition, why string, evidence ...admission.Evidence) admission.Assessment {
		return admission.Assessment{Disposition: state, Complete: state != admission.Unknown, Explanation: why, Evidence: evidence}.Normalize(now)
	}
	unknown := func(err error) admission.Assessment { return result(admission.Unknown, err.Error()) }
	if err := ctx.Err(); err != nil {
		return unknown(err)
	}
	if x.Condition == nil {
		return result(admission.Obsolete, "legacy record has no structured condition")
	}
	if f.archived != nil {
		if _, ok := f.archived(string(x.Workstream)); ok {
			return result(admission.Obsolete, "watched member is archived")
		}
	}
	retired, err := r.MemberRetired(x.Workstream)
	if err != nil {
		return unknown(err)
	}
	if retired {
		return result(admission.Obsolete, "watched member is retired")
	}
	target, stream, refusal, err := r.ManagerMember(host, x.Workstream)
	if errors.Is(err, trace.ErrMemberRetired) {
		return result(admission.Obsolete, "watched member is retired")
	}
	if err != nil {
		return unknown(err)
	}
	if refusal != "" {
		return result(admission.Obsolete, refusal)
	}
	feature, err := target.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return unknown(err)
	}
	if feature.Version == 0 {
		return unknown(errors.New("watched member has no feature authority"))
	}
	if feature.Value == AbandonedState || feature.Value == DeliveredState {
		return result(admission.Obsolete, "watched workstream is resolved")
	}
	decision := watchDecisionAssessment(target, stream, x, now)
	if decision.Disposition == admission.Obsolete || decision.Disposition == admission.Unknown {
		return decision
	}
	c := *x.Condition
	var evidence []admission.Evidence
	add := func(ref string, v any) {
		evidence = append(evidence, admission.Evidence{Ref: fmt.Sprintf("%s/%s/%s", target.Project(), stream, ref), Version: fmt.Sprint(v)})
	}
	satisfied := false
	proof := ""
	switch c.Kind {
	case "task_result":
		q, err := watchTurn(target, stream, c)
		if err != nil {
			return unknown(err)
		}
		if q.CompletedAt.IsZero() {
			return result(admission.Pending, "named task has no settled result")
		}
		if q.Admission != nil && q.Admission.Assessment.Disposition == admission.Obsolete {
			return result(admission.Obsolete, "named task was retired")
		}
		if q.Response == nil {
			return unknown(errors.New("settled task has no captured result"))
		}
		if q.Status() == "idle" && x.Decision.Kind != "answer_question" {
			return result(admission.Obsolete, "successful result advances through ordinary workflow")
		}
		add(q.Response.ID, q.Response.Revision)
		proof = fmt.Sprintf("task %s/%s settled %s", c.Agent, c.Turn, q.Status())
		satisfied = true
	case "blocker_removed":
		if c.Blocker == nil {
			return unknown(errors.New("watch has no blocker parameters"))
		}
		switch c.Blocker.Kind {
		case "unit":
			state, err := watchUnit(target, stream, c.Blocker.ID)
			if err != nil {
				return unknown(err)
			}
			satisfied = state.Value == UnitMerged || state.Value == UnitRemoved
			proof = fmt.Sprintf("blocker unit %s is %s", c.Blocker.ID, state.Value)
			add(trace.UnitSubject(c.Blocker.ID), state.Version)
		case "question":
			q, err := watchQuestion(target, stream, c.Blocker.ID)
			if err != nil {
				return unknown(err)
			}
			satisfied = q.Ruling != nil && (q.State == trace.QuestionAnswered || q.State == trace.QuestionRuled)
			proof = fmt.Sprintf("blocker question %s is %s with a recorded ruling", c.Blocker.ID, q.State)
			add(trace.QuestionSubject(q.Asked.ID), q.Latest.Revision)
			if q.Ruling != nil {
				add(q.Ruling.ID, q.Ruling.Revision)
			}
		default:
			return unknown(errors.New("unsupported blocker kind"))
		}
	case "outcome_missing":
		state, err := watchUnit(target, stream, c.Unit)
		if err != nil {
			return unknown(err)
		}
		if state.Value == c.Expected {
			return result(admission.Obsolete, "expected outcome is present; ordinary workflow continues")
		}
		satisfied = !now.Before(c.Deadline)
		proof = fmt.Sprintf("expected %s outcome for unit %s is absent beyond %s; current state is %s", c.Expected, c.Unit, c.Deadline.UTC().Format(time.RFC3339), state.Value)
		add(trace.UnitSubject(c.Unit), state.Version)
	default:
		return unknown(errors.New("unsupported persisted condition kind"))
	}
	if decision.Disposition == admission.Pending {
		return decision
	}
	evidence = append(evidence, decision.Evidence...)

	if !satisfied {
		a := result(admission.Pending, "condition remains false; no manager turn is needed")
		if c.Kind == "outcome_missing" {
			a.NextObservation = c.Deadline
		}
		return a
	}
	evidence = slices.Compact(evidence)
	return result(admission.Actionable, proof+"; the identified manager decision remains outstanding", evidence...)
}

func watchDecisionAssessment(target *trace.Repository, stream config.WorkstreamID, x *followUp, now time.Time) admission.Assessment {
	result := func(state admission.Disposition, why string) admission.Assessment {
		return admission.Assessment{Disposition: state, Complete: state != admission.Unknown, Explanation: why}.Normalize(now)
	}
	unknown := func(err error) admission.Assessment { return result(admission.Unknown, err.Error()) }
	var evidence []admission.Evidence
	add := func(ref string, v any) {
		evidence = append(evidence, admission.Evidence{Ref: fmt.Sprintf("%s/%s/%s", target.Project(), stream, ref), Version: fmt.Sprint(v)})
	}
	switch x.Decision.Kind {
	case "answer_question":
		q, err := watchQuestion(target, stream, x.Decision.ID)
		if err != nil {
			return unknown(err)
		}
		if q.State != trace.QuestionOpen || q.Ruling != nil {
			return result(admission.Obsolete, "question no longer requires a manager answer")
		}
		if q.Asked.Unit != "" {
			unit, err := watchUnit(target, stream, q.Asked.Unit)
			if err != nil {
				return unknown(err)
			}
			if unit.Value == UnitMerged {
				return result(admission.Obsolete, "question target is already merged")
			}
			if unit.Value == UnitRemoved {
				return result(admission.Obsolete, "question target was removed from the plan")
			}
		}
		add(trace.QuestionSubject(q.Asked.ID), q.Latest.Revision)
	case "resolve_contested":
		state, err := watchUnit(target, stream, x.Decision.ID)
		if err != nil {
			return unknown(err)
		}
		if state.Value == UnitMerged {
			return result(admission.Obsolete, "watched unit decision has been resolved or superseded")
		}
		if state.Value == UnitRemoved {
			return result(admission.Obsolete, "watched unit was removed from the plan")
		}
		if err := bindWatchContest(target, stream, x, state); err != nil {
			return unknown(err)
		}
		if x.DecisionVersion != 0 && state.Version != x.DecisionVersion {
			return result(admission.Obsolete, "watched unit decision has been resolved or superseded")
		}
		if state.Value != UnitContested {
			return result(admission.Pending, "unit has ongoing work or a workflow wait; no manager contest decision is outstanding")
		}
		contest, exists, err := execution.UnitContest(target, stream, x.Decision.ID)
		if err != nil {
			return unknown(err)
		}
		if !exists {
			return unknown(errors.New("contested unit has no authoritative contest"))
		}
		raised, _, err := execution.ContestRaised(target, stream, x.Decision.ID, contest)
		if err != nil {
			return unknown(err)
		}
		if raised {
			return result(admission.Obsolete, "contest is already ruled on or reserved for the owner")
		}
		add(contest.ID, contest.Revision)
	default:
		return unknown(errors.New("unsupported persisted decision kind"))
	}
	return admission.Assessment{Disposition: admission.Actionable, Complete: true, Explanation: "manager decision remains outstanding", Evidence: evidence}
}

func bindWatchContest(target *trace.Repository, stream config.WorkstreamID, x *followUp, state trace.WorkflowState) error {
	if x.DecisionVersion != 0 {
		return nil
	}
	subject := trace.UnitSubject(x.Decision.ID)
	var baseline uint64
	for _, e := range x.Baseline {
		if e.Ref != subject {
			continue
		}
		v, err := strconv.ParseUint(e.Version, 10, 64)
		if err != nil {
			return fmt.Errorf("watch decision baseline: %w", err)
		}
		baseline = v
		break
	}
	if baseline == 0 || baseline > state.Version {
		return errors.New("watch has no valid unit decision baseline")
	}
	transitions, err := trace.Read[trace.Transition](target, stream)
	if err != nil {
		return err
	}
	var version, contest uint64
	for _, t := range transitions {
		if t.Subject != subject {
			continue
		}
		version++
		if version > baseline && t.To == UnitContested && contest == 0 {
			contest = version
		}
	}
	if version != state.Version {
		return errors.New("unit decision history and current authority differ; observe again")
	}
	x.DecisionVersion = contest
	return nil
}
