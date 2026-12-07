package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
	"slices"
)

const decideTool = "decide"

type decisionSubject struct {
	repository *trace.Repository
	stream     config.WorkstreamID
	unit       string
	kind       jev.DecisionKind
	key        string
	options    []jev.DecisionOption
	purpose    string
	state      func() ([]decisioncontext.Section, error)
}

func decisionOptions(pairs ...string) []jev.DecisionOption {
	out := make([]jev.DecisionOption, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, jev.DecisionOption{Name: pairs[i], Description: pairs[i+1]})
	}
	return out
}

func (c *runtimeControls) decide(repository *trace.Repository, scope coreadapter.Scope) coreadapter.Tool {
	tool := coreadapter.Tool{Name: decideTool, Effect: coreadapter.ToolMemory,
		Description: "Ask Jev to decide an engineering subject, after you investigated it. Call it before the subject's outcome tool: answer, escalate, route_amendment, resolve_contested, resolve_objection, decide_amendment, record_discovery and triage_finding each refuse a subject you have not called decide for. " +
			"kind and subject: question-routing (a question's number; Jev picks answer, route_amendment or escalate), contested-ruling (a contested unit's ID; Jev picks review, revise or escalate), objection (a committee objection's ID; Jev picks dismiss or escalate), plan-amendment (the number of a presented amendment that leaves the approved intent unchanged; Jev picks approve or reject), discovery-disposition (a discovery's ID; Jev picks assign, decline or retain), final-review-triage (<review>:<finding> of a blocking finding of the current final review, as its notice gives them; Jev picks code or owner; call it once per finding). " +
			"evidence: what you found and what it shows, in a few sentences. Jev reads it with the subject's records and never reads code, so put in the evidence what the code shows. " +
			"options: leave it out; every kind above has fixed options. workstream: a member workstream ID of your workgroup; omit it for this conversation's own workstream. " +
			"The result says whether Jev's pick is binding, with its confidence. When it is binding, the outcome tool records only that outcome, with your own text. Otherwise the decision is yours. Calling decide again for the same subject returns the same result. " +
			"The call is refused for a subject that is the owner's: a conflict between member charters, the owner's own objection, or an amendment that changes approved intent.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string","enum":["question-routing","contested-ruling","objection","plan-amendment","discovery-disposition","final-review-triage"]},"subject":{"type":"string"},"evidence":{"type":"string"},"options":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"description":{"type":"string"}},"required":["name","description"],"additionalProperties":false}},"workstream":{"type":"string"}},"required":["kind","subject","evidence"],"additionalProperties":false}`)}
	tool.Handle = func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var input struct {
			Kind     jev.DecisionKind `json:"kind"`
			Subject  string           `json:"subject"`
			Evidence string           `json:"evidence"`
			Options  []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"options"`
			Workstream config.WorkstreamID `json:"workstream"`
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&input); err != nil {
			return nil, fmt.Errorf("tool input: %w", err)
		}
		if err := d.Decode(new(any)); err != io.EOF {
			return nil, errors.New("tool input must be one object")
		}
		s := c.service.Load()
		if s == nil {
			return nil, errors.New("decisions are unavailable")
		}
		if err := repository.ActiveTurn(scope); err != nil {
			return nil, err
		}
		refuse := func(reason string) (json.RawMessage, error) { return priorityRefusal(reason) }
		evidence := strings.TrimSpace(input.Evidence)
		if evidence == "" {
			return refuse("evidence is required: a short summary of what you found")
		}
		if len(input.Options) > 0 {
			return refuse(fmt.Sprintf("the options of %s are fixed; omit options", input.Kind))
		}
		subject := strings.TrimSpace(input.Subject)
		if subject == "" {
			return refuse("a subject is required")
		}
		target, stream, refusal, err := repository.ManagerMember(config.WorkstreamID(scope.Workstream), input.Workstream)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			return refuse(refusal)
		}
		var sub decisionSubject
		var why string
		resolve := func(ctx context.Context) (decisionSubject, string, error) {
			switch input.Kind {
			case jev.KindQuestionRouting:
				return s.questionSubject(ctx, repository, config.WorkstreamID(scope.Workstream), subject)
			case jev.KindContestedRuling:
				return s.contestSubject(ctx, target, stream, subject)
			case jev.KindObjection:
				return s.objectionSubject(ctx, target, stream, subject)
			case jev.KindPlanAmendment:
				return s.planAmendmentSubject(ctx, target, stream, subject)
			case jev.KindDiscovery:
				return s.discoverySubject(ctx, target, stream, subject)
			case jev.KindTriage:
				return s.triageSubject(ctx, target, stream, subject)
			default:
				return decisionSubject{}, "", fmt.Errorf("decide covers question-routing, contested-ruling, objection, plan-amendment, discovery-disposition and final-review-triage; %q is not one", input.Kind)
			}
		}
		sub, why, err = resolve(ctx)
		var refused *trace.QuestionRefused
		if errors.As(err, &refused) {
			return refuse(refused.Reason)
		}
		if err != nil {
			return nil, err
		}
		if why != "" {
			return refuse(why)
		}
		res, err := s.jev.Lookup(sub.repository, sub.stream, sub.kind, sub.key)
		if err != nil {
			return nil, err
		}
		if res.Status == jev.Binding || res.Status == jev.Nonbinding {
			return decisionResult(sub, res)
		}
		req := jev.DecisionRequest{
			Scope: coreadapter.Scope{Project: string(sub.repository.Project()), Workstream: string(sub.stream), Unit: sub.unit, Thread: scope.Thread, Turn: scope.Turn, Role: scope.Role},
			Kind:  sub.kind, Occurrence: sub.key, Options: sub.options}
		compose := func(ctx context.Context, sub decisionSubject) (jev.DecisionRequest, error) {
			in, err := s.managerDecisionEvidence(ctx, sub, scope, evidence)
			if err != nil {
				return jev.DecisionRequest{}, err
			}
			composed, _, err := jev.ComposeDecision(s.jev.Config().Model, req, in)
			return composed, err
		}
		composed, err := compose(ctx, sub)
		if err != nil {
			return decisionResult(sub, s.jev.DecisionFallback(ctx, sub.repository, req, err))
		}
		ctx = jev.WithAdmission(ctx, admission.Reference{}, func(ctx context.Context, _ admission.Reference) error {
			if err := repository.ActiveTurn(scope); err != nil {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "requesting manager turn ended"}}
			}
			_, currentStream, refusal, err := repository.ManagerMember(config.WorkstreamID(scope.Workstream), input.Workstream)
			if err != nil {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
			}
			if refusal != "" || currentStream != stream {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "manager membership changed"}}
			}
			current, why, err := resolve(ctx)
			if err != nil {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
			}
			if why != "" || current.key != sub.key {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "decision subject moved on"}}
			}
			fresh, err := compose(ctx, current)
			if err != nil {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}}
			}
			if fresh.State != composed.State || !slices.Equal(fresh.Sources, composed.Sources) {
				return &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "decision evidence changed"}}
			}
			return nil
		})
		res = s.jev.Decide(ctx, sub.repository, composed)
		if res.Blocked != nil {
			return nil, res.Blocked
		}
		return decisionResult(sub, res)
	}
	return tool
}

func decisionResult(sub decisionSubject, res jev.Result) (json.RawMessage, error) {
	type result struct {
		Decision   string  `json:"decision"`
		Kind       string  `json:"kind"`
		Pick       string  `json:"pick,omitempty"`
		Confidence float64 `json:"confidence,omitempty"`
		Next       string  `json:"next"`
	}
	switch {
	case res.Status == jev.Binding && res.Refused == "":
		return json.Marshal(result{"binding", string(sub.kind), res.Pick, res.Confidence,
			fmt.Sprintf("Jev decided %s with confidence %.2f. The outcome tool now records only %s, and you write the text it needs.", res.Pick, res.Confidence, res.Pick)})
	case res.Status == jev.Binding:
		return json.Marshal(result{Decision: "manager", Kind: string(sub.kind), Next: "Jev's decision could not be carried out and the subject is with the owner."})
	case res.Status == jev.None || res.Status == jev.FallbackOnly && res.Judgment == "":
		return json.Marshal(result{Decision: "unavailable", Kind: string(sub.kind), Next: "Jev's decision could not be recorded now. Call decide again; the outcome tool refuses this subject until a result exists."})
	}
	next := "Jev's decision is not binding here. The decision is yours: record any outcome the record supports."
	if sub.kind == jev.KindDiscovery {
		next = "Jev's decision is not binding here, so the discovery is still open and undecided: this result disposes of nothing. The decision is yours. Record the disposition approved intent supports with record_discovery. " + discoveryEscalationHint
	}
	if res.Status == jev.FallbackOnly {
		next += fmt.Sprintf(" Fallback: %s: %s", res.Reason, res.Detail)
	} else if res.Deferred {
		next += " Jev deferred this decision."
	} else {
		next += fmt.Sprintf(" Confidence %.2f is below threshold %.2f.", res.Confidence, res.Threshold)
	}
	return json.Marshal(result{Decision: "manager", Kind: string(sub.kind), Next: next})
}

func (s *Service) questionSubject(ctx context.Context, repository *trace.Repository, host config.WorkstreamID, id string) (decisionSubject, string, error) {
	q, why, err := questions.RoutingSubjectOf(repository, host, id)
	if err != nil || why != "" {
		return decisionSubject{}, why, err
	}
	asked := q.Question.Asked
	return decisionSubject{repository: q.Repository, stream: q.Stream, unit: asked.Unit, kind: jev.KindQuestionRouting, key: q.Key(),
		options: decisionOptions(
			questions.OutcomeAnswer, "Answer the question within the approved intent: it is an engineering decision the spec, the plan and the owner's rulings leave to the manager.",
			questions.OutcomeRouteAmendment, "Route the question as an amendment: it needs revised assignments, dependencies, newly discovered work, or a change to the plan, which the amendment flow decides.",
			questions.OutcomeEscalate, "Escalate the question to the owner: answering it would contradict or extend the agreed design, relax a constraint, contradict an owner ruling, or needs an owner-reserved tradeoff."),
		purpose: fmt.Sprintf("Route question %s from %s in workstream %s, unit %s, within recorded intent and authority.", asked.ID, q.Role, q.Stream, asked.Unit),
		state: func() ([]decisioncontext.Section, error) {
			sections, err := sealedDecisionEvidence(q.Repository, q.Stream)
			if err != nil {
				return nil, err
			}
			units, err := unitDecisionEvidence(q.Repository, q.Stream, asked.Unit)
			if err != nil {
				return nil, err
			}
			sections = append(sections, units...)
			section := recordEvidence("Worker question", "question", asked.ID, q.Question.Latest.Revision, q.Question)
			section.Detail = "The current question record, including its asking unit. The governing plan supplies that unit's full assignment."
			return append(sections, section), nil
		}}, "", nil
}

func (s *Service) contestSubject(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, unit string) (decisionSubject, string, error) {
	contest, contested, err := unitContest(repository, stream, unit)
	if err != nil {
		return decisionSubject{}, "", err
	}
	if !contested {
		return decisionSubject{}, fmt.Sprintf("unit %s is not contested; move_unit moves a unit that is not", unit), nil
	}
	if moveContest(contest, unit) {
		return decisionSubject{}, fmt.Sprintf("unit %s was moved to contested for the owner; the owner rules on it", unit), nil
	}
	raised, _, err := contestRaised(repository, stream, unit, contest)
	if err != nil {
		return decisionSubject{}, "", err
	}
	if raised {
		return decisionSubject{}, fmt.Sprintf("you already decided contest %s of unit %s; the owner rules on it", contest.ID, unit), nil
	}
	return decisionSubject{repository: repository, stream: stream, unit: unit, kind: jev.KindContestedRuling, key: jev.ContestKey(contest.ID),
		options: decisionOptions(
			"review", "Have the unit's candidate reviewed again; the unit continues from that review.",
			"revise", "Send the unit back to its mason to revise it, with the manager's note on what to change.",
			"escalate", "Put the contest to the owner: the fix changes approved intent, needs an owner-reserved tradeoff, or the contest cannot be resolved by engineering."),
		purpose: fmt.Sprintf("Rule on contest %s of unit %s in workstream %s using its attempts, candidate, checks and reviews.", contest.ID, unit, stream),
		state: func() ([]decisioncontext.Section, error) {
			sections, err := sealedDecisionEvidence(repository, stream)
			if err != nil {
				return nil, err
			}
			units, err := unitDecisionEvidence(repository, stream, unit)
			if err != nil {
				return nil, err
			}
			sections = append(sections, units...)
			attempts, err := contestDecisionEvidence(repository, stream, unit, contest)
			return append(sections, attempts...), err
		}}, "", nil
}

func (s *Service) objectionSubject(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, id string) (decisionSubject, string, error) {
	entry, round, api := s.intake().ObjectionSubject(repository, stream, id)
	if api != nil {
		if api.Code == intake.Internal {
			return decisionSubject{}, "", errors.New(api.Message)
		}
		return decisionSubject{}, api.Message, nil
	}
	return decisionSubject{repository: repository, stream: stream, kind: jev.KindObjection, key: jev.ObjectionKey(entry.ID),
		options: decisionOptions(
			string(shed.Dismiss), "Dismiss the objection on the owner's behalf: the record answers it, so it blocks no longer and is not put to the owner.",
			string(shed.Escalate), "Escalate the objection: the owner rules on it at the ratification gate."),
		purpose: fmt.Sprintf("Decide whether the record answers committee objection %s in round %d of workstream %s, or it needs an owner ruling.", entry.ID, round, stream),
		state: func() ([]decisioncontext.Section, error) {
			packet, doc, found, err := shed.LatestPacket(repository, stream)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fmt.Errorf("%w: ratification packet is missing", decisioncontext.ErrIncomplete)
			}
			sections, err := pinnedDecisionEvidence(repository, stream, packet.Revision)
			if err != nil {
				return nil, err
			}
			sections = append(sections, documentEvidence("Ratification packet", "packet", doc))
			dissent, err := intake.DissentEvidence(repository, stream)
			if err != nil {
				return nil, err
			}
			sections = append(sections, dissent...)
			replyRounds := []int{entry.Round}
			if packet.Round != entry.Round {
				replyRounds = append(replyRounds, packet.Round)
			}
			ids := []string{shed.DocumentID(entry.Round, entry.Member)}
			for _, replyRound := range replyRounds {
				ids = append(ids, shed.ReplyDocumentID(replyRound))
			}
			docs, err := trace.DocumentsByID(repository, stream, ids...)
			if err != nil {
				return nil, err
			}
			selected := selectedDocument("Selected objection with current disposition", "dissent-record", docs, shed.DocumentID(entry.Round, entry.Member), 0)
			if selected.Availability == decisioncontext.Available {
				body, err := json.Marshal(entry)
				if err != nil {
					return nil, err
				}
				selected.Content = string(body)
				selected.Detail = "Current disposition derived from the supplied committee, owner and manager records. Original objection authority comes from its kind and member."
			}
			sections = append(sections, selected)
			for _, replyRound := range replyRounds {
				reply := selectedDocument(fmt.Sprintf("Architect reply for round %d", replyRound), "architect-reply", docs, shed.ReplyDocumentID(replyRound), 0)
				if reply.Availability == decisioncontext.Missing {
					reply.Source = decisioncontext.Source{Kind: "workstream", ID: string(stream)}
					reply.Availability, reply.Required, reply.Detail = decisioncontext.Empty, false, "No architect reply is recorded for this round. Its absence does not establish resolution; assess the governing proposal and current dissent."
				}
				sections = append(sections, reply)
			}
			return sections, nil
		}}, "", nil
}

func (s *Service) planAmendmentSubject(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, id string) (decisionSubject, string, error) {
	why, err := s.intake().PlanAmendmentSubject(repository, stream, id)
	if err != nil || why != "" {
		return decisionSubject{}, why, err
	}
	c, found, err := intake.ReadAmendment(repository, stream, id)
	if err != nil || !found {
		if err == nil {
			err = fmt.Errorf("amendment %s is missing", id)
		}
		return decisionSubject{}, "", err
	}
	return decisionSubject{repository: repository, stream: stream, unit: c.Request.Unit, kind: jev.KindPlanAmendment, key: jev.AmendmentKey(id),
		options: decisionOptions(
			intake.AmendmentApprove, "Approve the amendment: the plan is revised and resealed with the approved intent unchanged, and the unit that asked resumes.",
			intake.AmendmentReject, "Decline the amendment: the sealed spec and plan stay in force and the requester is told."),
		purpose: fmt.Sprintf("Compare amendment %s of workstream %s with its requested sealed baseline. Decide a plan revision within approved intent.", id, stream),
		state: func() ([]decisioncontext.Section, error) {
			return amendmentDecisionEvidence(repository, stream, c)
		}}, "", nil
}

func (s *Service) discoverySubject(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, id string) (decisionSubject, string, error) {
	all, err := discoveries(repository, stream)
	if err != nil {
		return decisionSubject{}, "", err
	}
	d, ok := all[id]
	if !ok {
		return decisionSubject{}, fmt.Sprintf("there is no discovery %s in workstream %s", id, stream), nil
	}
	feature, err := repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return decisionSubject{}, "", err
	}
	switch {
	case intake.Finished(feature.Value):
		return decisionSubject{}, "terminal workstreams accept no discovered work", nil
	case d.HandedToOwner != "":
		return decisionSubject{}, fmt.Sprintf("Jev's decision on discovery %s could not be carried out; the owner decides it", id), nil
	case d.Disposition != "open":
		return decisionSubject{}, fmt.Sprintf("discovery %s is already %s; its disposition is decided once", id, d.Disposition), nil
	}
	if q, waiting, err := pendingDiscoveryQuestion(repository, stream, id); err != nil {
		return decisionSubject{}, "", err
	} else if waiting {
		return decisionSubject{}, fmt.Sprintf("discovery %s is with the owner as inbox entry %d, and only the owner's ruling settles it; the ruling arrives as a service event naming the discovery", id, q.Number), nil
	}
	return decisionSubject{repository: repository, stream: stream, kind: jev.KindDiscovery, key: jev.DiscoveryKey(id),
		options: decisionOptions(
			"assign", "Assign it to an existing unit that is not yet approved: the work is necessary for the approved intent, that unit's mason builds it and its reviewer accounts for it, and the workstream cannot complete until it lands.",
			"decline", "Decline it with reasoning against the approved intent: it is out of scope, already covered or mistaken, and blocks nothing.",
			"retain", "Retain it as an optional suggestion: worth keeping, but not necessary for the approved intent, and it blocks nothing."),
		purpose: fmt.Sprintf("Dispose of discovery %s in workstream %s against approved intent and current unit assignments.", id, stream),
		state: func() ([]decisioncontext.Section, error) {
			sections, err := sealedDecisionEvidence(repository, stream)
			if err != nil {
				return nil, err
			}
			docs, err := trace.Read[trace.Document](repository, stream)
			if err != nil {
				return nil, err
			}
			sections = append(sections, selectedDocument("Discovery record", "discovery", docs, id, 0))
			units, err := discoveryUnitEvidence(repository, stream)
			return append(sections, units...), err
		}}, "", nil
}

func (s *Service) triageSubject(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, subject string) (decisionSubject, string, error) {
	number, finding, cut := strings.Cut(subject, ":")
	review, convErr := strconv.Atoi(strings.TrimSpace(number))
	if !cut || convErr != nil || review < 1 || strings.TrimSpace(finding) == "" {
		return decisionSubject{}, "name the finding as <review>:<finding>, for example 1:finding-2, exactly as the final review notice gives it", nil
	}
	sub, why, err := s.delivery().TriageSubject(ctx, repository, stream, review, finding)
	if err != nil || why != "" {
		return decisionSubject{}, why, err
	}
	return decisionSubject{repository: repository, stream: stream, kind: jev.KindTriage, key: sub.Key,
		options: decisionOptions(
			followup.TriageCode, "The finding needs code: it goes into the one plan revision the manager files, which a mason builds before a fresh final review.",
			followup.TriageOwner, "Leave it to the owner: the finding is mistaken or not worth building, so the owner reads it at delivery approval and can accept it as it is."),
		purpose: fmt.Sprintf("Triage blocking finding %s of final review %d in workstream %s: code in a plan revision or explicit owner consideration at delivery.", sub.Finding.ID, review, stream),
		state: func() ([]decisioncontext.Section, error) {
			sections, err := sealedDecisionEvidence(repository, stream)
			if err != nil {
				return nil, err
			}
			docs, err := trace.Read[trace.Document](repository, stream)
			if err != nil {
				return nil, err
			}
			sections = append(sections, selectedDocument("Exact final review and all findings", "final-review", docs, delivery.FinalReportDocument, sub.Revision))
			selected := recordEvidence("Selected blocking finding", "final-review", delivery.FinalReportDocument, sub.Revision, sub.Finding)
			selected.Detail = "Selected from the exact current final review. The reviewer verdict remains authoritative."
			sections = append(sections, selected)
			triages, revision, err := followup.ReadTriage(repository, stream)
			if err != nil {
				return nil, err
			}
			var current []followup.Triage
			for _, triage := range triages {
				if triage.Review == review {
					current = append(current, triage)
				}
			}
			section := recordEvidence("Current finding dispositions and reasons", "final-triage", followup.TriageDocumentID, revision, current)
			if len(current) == 0 {
				section.Source = decisioncontext.Source{Kind: "workstream", ID: string(stream)}
				section.Availability, section.Content, section.Detail = decisioncontext.Empty, "", "No findings in this final review have a recorded triage."
			}
			return append(sections, section), nil
		}}, "", nil
}
