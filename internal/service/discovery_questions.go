package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/trace"
)

const escalateDiscoveryTool = "escalate_discovery"

const discoveryEscalationHint = "When no unit that is not yet approved can take the work and declining it or retaining it as a suggestion would relax approved acceptance, approved intent cannot settle it: raise it to the owner with escalate_discovery instead of recording it open again."

func escalateDiscovery(r *trace.Repository, scope coreadapter.Scope, now func() time.Time) coreadapter.Tool {
	description := "Raise a necessary open discovery to the owner as an owner question, when approved intent cannot settle it: no unit that is not yet approved can take the work, so assigning it would exceed the plan's scope, and declining it or retaining it as a suggestion would relax approved acceptance. " +
		"For a disposition approved intent supports, call decide and record_discovery instead; to revise the plan within approved intent, call route_amendment. It needs no worker question, no decide call and no running unit. " +
		"id: the discovery's ID as factory_context lists it under discoveries. workstream: the member workstream ID of your workgroup that holds the discovery; omit it for this conversation's own workstream. " +
		"question: the decision the owner must make, in one or two plain sentences naming the discovery's work and its criterion. conflict: why approved intent cannot settle it, citing the spec or plan passage in tension. blocked: what waits on the decision, such as assembly of the workstream, in one sentence. " +
		"options: at least two choices, one sentence each saying what happens if chosen and what it costs, for example adding a project through an owner-approved amendment, declining or downgrading the discovery, or revising the spec; presenting an option does not carry it out. recommendation: the option you would choose and its main reason. " +
		"The result carries the question's inbox number. Only the owner's explicit ruling answers the question; Jev does not decide it and you cannot answer it. Calling it again while the question waits returns the same question. The owner's ruling arrives as a service event naming the discovery."
	properties := `"id":{"type":"string"},"question":{"type":"string"},"conflict":{"type":"string"},"blocked":{"type":"string"},"options":{"type":"array","items":{"type":"string"},"minItems":2},"recommendation":{"type":"string"},"workstream":{"type":"string"}`
	schema := json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":["id","question","conflict","blocked","options","recommendation"],"additionalProperties":false}`)
	return coreadapter.Tool{Name: escalateDiscoveryTool, Effect: coreadapter.ToolMemory, Description: description, InputSchema: schema, Handle: func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if scope.Role != trace.Manager {
			return nil, errors.New("only the manager raises a discovery to the owner")
		}
		if err := r.ActiveTurn(scope); err != nil {
			return nil, err
		}
		var in struct {
			ID             string              `json:"id"`
			Question       string              `json:"question"`
			Conflict       string              `json:"conflict"`
			Blocked        string              `json:"blocked"`
			Options        []string            `json:"options"`
			Recommendation string              `json:"recommendation"`
			Workstream     config.WorkstreamID `json:"workstream"`
		}
		if err := decodeToolInput(raw, &in); err != nil {
			return nil, err
		}
		target, stream, refusal, err := managerMember(r, scope, in.Workstream)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			return priorityRefusal(refusal)
		}
		feature, err := target.Workflow(stream, trace.FeatureSubject)
		if err != nil {
			return nil, err
		}
		if intake.Finished(feature.Value) {
			return priorityRefusal("terminal workstreams accept no discovered work")
		}
		discovery, found, err := latestDiscovery(target, stream, in.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			return priorityRefusal(fmt.Sprintf("there is no discovery %s in workstream %s; pass an id exactly as factory_context lists it under discoveries", in.ID, stream))
		}
		if discovery.Disposition != "open" {
			return priorityRefusal(fmt.Sprintf("discovery %s is already %s; only an open necessary discovery is raised to the owner", in.ID, discovery.Disposition))
		}
		prior, recorded, err := intake.LatestDiscoveryQuestion(target, stream, in.ID)
		if err != nil {
			return nil, err
		}
		if recorded {
			switch prior.State {
			case intake.DiscoveryQuestionPending:
				return raisedQuestion(prior.DiscoveryQuestion, true)
			case intake.DiscoveryQuestionRuled:
				return priorityRefusal(fmt.Sprintf("the owner already ruled on inbox entry %d about discovery %s: %s. Carry the ruling out with record_discovery and owner_ruling %d, or with route_amendment when it calls for a revision first", prior.Number, in.ID, prior.Ruling, prior.Number))
			}
		}
		switch {
		case strings.TrimSpace(in.Question) == "":
			return priorityRefusal("question is required: the decision the owner must make")
		case strings.TrimSpace(in.Conflict) == "":
			return priorityRefusal("conflict is required: why approved intent cannot settle the discovery")
		case strings.TrimSpace(in.Blocked) == "":
			return priorityRefusal("blocked is required: what waits on the owner's decision")
		case strings.TrimSpace(in.Recommendation) == "":
			return priorityRefusal("recommendation is required: the option you would choose and why")
		case len(in.Options) < 2 || slices.ContainsFunc(in.Options, func(o string) bool { return strings.TrimSpace(o) == "" }):
			return priorityRefusal("options needs at least two non-empty choices, each saying what happens if chosen")
		}
		project, err := target.ProjectFor(stream)
		if err != nil {
			return nil, err
		}
		number, err := project.ReserveInboxNumber(ctx)
		if err != nil {
			return nil, err
		}
		at := now()
		next := intake.DiscoveryQuestion{Discovery: in.ID, Workstream: stream, Manager: config.WorkstreamID(scope.Workstream), Number: number, Criterion: discovery.Criterion,
			Question: strings.TrimSpace(in.Question), Conflict: strings.TrimSpace(in.Conflict), Blocked: strings.TrimSpace(in.Blocked), Options: slices.Clone(in.Options), Recommendation: strings.TrimSpace(in.Recommendation),
			RaisedBy: scope.Thread, RaisedAt: at, State: intake.DiscoveryQuestionPending}
		doc, tx, err := intake.DiscoveryQuestionRevision(target, prior, next, trace.Actor{Kind: "agent", ID: scope.Thread}, scope.Turn, fmt.Sprintf("The manager raised discovery %s to the owner as inbox entry %d", in.ID, number), at)
		if err != nil {
			return nil, err
		}
		if _, err := target.RecordDocumentsWith(ctx, []trace.Document{doc}, tx); err != nil {
			if !errors.Is(err, trace.ErrConflict) {
				return nil, err
			}
			current, recorded, readErr := intake.LatestDiscoveryQuestion(target, stream, in.ID)
			if readErr != nil || !recorded || current.State != intake.DiscoveryQuestionPending {
				return nil, errors.Join(err, readErr)
			}
			return raisedQuestion(current.DiscoveryQuestion, true)
		}
		return raisedQuestion(next, false)
	}}
}

func raisedQuestion(q intake.DiscoveryQuestion, reused bool) (json.RawMessage, error) {
	next := fmt.Sprintf("The question is inbox entry %d, waiting for the owner. Only the owner's explicit ruling answers it, so do not decide the discovery yourself or record it open again while it waits. The ruling arrives as a service event naming discovery %s; until then the discovery stays open and blocks assembly. Tell the owner what you raised and what you recommend.", q.Number, q.Discovery)
	if reused {
		next = fmt.Sprintf("This discovery is already inbox entry %d, waiting for the owner; no second question was raised. ", q.Number) + next
	}
	return json.Marshal(map[string]any{"recorded": true, "number": q.Number, "discovery": q.Discovery, "workstream": q.Workstream, "reused": reused, "next": next})
}

func latestDiscovery(r *trace.Repository, stream config.WorkstreamID, id string) (workDiscovery, bool, error) {
	if !strings.HasPrefix(id, "discovery-") || len(id) != 74 {
		return workDiscovery{}, false, nil
	}
	docs, err := trace.DocumentsByID(r, stream, id)
	if err != nil {
		return workDiscovery{}, false, err
	}
	var latest trace.Document
	for _, d := range docs {
		if d.Path == "discoveries/"+id+".json" && d.Revision > latest.Revision {
			latest = d
		}
	}
	if latest.Revision == 0 {
		return workDiscovery{}, false, nil
	}
	var x workDiscovery
	if err := json.Unmarshal([]byte(latest.Content), &x); err != nil {
		return workDiscovery{}, false, err
	}
	return x, true, nil
}

func discoveryQuestionEntry(stream config.WorkstreamID, q intake.RecordedDiscoveryQuestion) intake.InboxEntry {
	e := intake.Decision(intake.InboxDiscoveryQuestion, stream, q.RaisedAt, "/inbox/"+strconv.Itoa(q.Number), map[string]any{})
	e.Number, e.Revision = q.Number, q.Document.Revision
	e.Discovery, e.Criterion, e.Conflict = q.Discovery, q.Criterion, q.Conflict
	e.Question, e.Blocked, e.Recommendation = q.Question, q.Blocked, q.Recommendation
	e.Options = slices.Clone(q.Options)
	return e
}

func pendingDiscoveryQuestion(r *trace.Repository, stream config.WorkstreamID, id string) (intake.RecordedDiscoveryQuestion, bool, error) {
	q, recorded, err := intake.LatestDiscoveryQuestion(r, stream, id)
	if err != nil || !recorded || q.State != intake.DiscoveryQuestionPending {
		return intake.RecordedDiscoveryQuestion{}, false, err
	}
	return q, true, nil
}
