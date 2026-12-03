package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func documentEvidence(label, kind string, d trace.Document) decisioncontext.Section {
	return decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: d.ID, Revision: d.Revision},
		Required: true, Availability: decisioncontext.Available, Content: d.Content}
}

func recordEvidence(label, kind, id string, revision int, value any) decisioncontext.Section {
	body, err := json.Marshal(value)
	section := decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: id, Revision: revision},
		Required: true, Availability: decisioncontext.Available, Content: string(body)}
	if err != nil {
		section.Availability, section.Detail = decisioncontext.Unreadable, err.Error()
	}
	return section
}

func selectedDocument(label, kind string, docs []trace.Document, id string, revision int) decisioncontext.Section {
	var selected trace.Document
	for _, d := range docs {
		if d.ID == id && (revision == 0 && d.Revision > selected.Revision || revision > 0 && d.Revision == revision) {
			selected = d
		}
	}
	if selected.Revision > 0 {
		return documentEvidence(label, kind, selected)
	}
	return decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: id, Revision: revision},
		Required: true, Availability: decisioncontext.Missing, Detail: "The applicable record is required; a different draft cannot replace it."}
}

func (s *Service) managerDecisionEvidence(ctx context.Context, sub decisionSubject, scope coreadapter.Scope, evidence string) (decisioncontext.Input, error) {
	kind, err := intake.StreamKind(sub.repository, sub.stream)
	if err != nil {
		return decisioncontext.Input{}, err
	}
	in := decisioncontext.Input{Purpose: sub.purpose, Authority: decisioncontext.DecisionAuthority(kind.Documents.Planned()),
		Criteria: []string{
			"Use the governing documents, subject records and current dispositions to assess the offered outcomes. The handed brief takes precedence over its attached transcript.",
			"Respect applicable charter constraints, current rulings and explicit owner holds. An engineering decision does not lift an owner control, waive a binding constraint or authorize publication.",
			"The manager's investigation is attributed evidence, not independent owner authorization. Resolve engineering choices within recorded intent; leave substantive uncertainty and owner-reserved tradeoffs to the existing owner path.",
		}}
	sections, err := sub.state()
	if err != nil {
		return in, fmt.Errorf("decision evidence collection failed: %w", err)
	}
	in.Sections = sections
	intent, err := intake.OwnerIntentEvidence(sub.repository, sub.stream)
	if err != nil {
		return in, fmt.Errorf("owner intent collection failed: %w", err)
	}
	in.Sections = append(in.Sections, intent...)
	authority, err := s.intake().AuthorityEvidence(ctx, sub.repository, sub.stream)
	if err != nil {
		return in, fmt.Errorf("authority collection failed: %w", err)
	}
	in.Sections = append(in.Sections, authority...)
	manager := decisioncontext.Section{Label: "Manager's investigation (assertions, not owner authority)",
		Source:   decisioncontext.Source{Kind: "manager-evidence", ID: scope.Thread + "/" + scope.Turn},
		Required: true, Availability: decisioncontext.Available, Content: evidence,
		Detail: "Supplied by the manager in this decide call; not an authoritative owner ruling or a verified code review."}
	in.Sections = append(in.Sections, manager)
	return in, nil
}

func pinnedDecisionEvidence(repository *trace.Repository, stream config.WorkstreamID, pin shed.Pin) ([]decisioncontext.Section, error) {
	docs, err := trace.DocumentsByID(repository, stream, plan.SpecDocument, plan.PlanDocument)
	if err != nil {
		return nil, err
	}
	spec := selectedDocument("Governing spec", "spec", docs, plan.SpecDocument, pin.Spec)
	graph := selectedDocument("Governing plan and unit assignments", "plan", docs, plan.PlanDocument, pin.Plan)
	if pin.Spec == 0 {
		spec.Availability, spec.Content, spec.Detail = decisioncontext.Missing, "", "The governing spec revision is not recorded."
	}
	if pin.Plan == 0 {
		kind, err := intake.StreamKind(repository, stream)
		if err != nil {
			return nil, err
		}
		graph.Availability, graph.Content = decisioncontext.Missing, ""
		graph.Detail = "The governing plan revision is not recorded."
		if !kind.Documents.Planned() {
			graph.Availability, graph.Detail = decisioncontext.Inapplicable, "This workstream kind has no plan."
		}
	}
	return []decisioncontext.Section{spec, graph}, nil
}

func sealedDecisionEvidence(repository *trace.Repository, stream config.WorkstreamID) ([]decisioncontext.Section, error) {
	current, doc, found, err := seal.Latest(repository, stream)
	if err != nil {
		return nil, err
	}
	if !found {
		return []decisioncontext.Section{{Label: "Governing seal", Source: decisioncontext.Source{Kind: "seal", ID: seal.DocumentID},
			Required: true, Availability: decisioncontext.Missing, Detail: "No governing seal is available; an unsealed draft cannot substitute for approved intent."}}, nil
	}
	sections, err := pinnedDecisionEvidence(repository, stream, current.Revision)
	return append(sections, documentEvidence("Governing seal", "seal", doc)), err
}

func unitDecisionEvidence(repository *trace.Repository, stream config.WorkstreamID, unit string) ([]decisioncontext.Section, error) {
	if unit == "" {
		return []decisioncontext.Section{{Label: "Subject unit assignment", Required: true, Availability: decisioncontext.Inapplicable,
			Detail: "This question has no unit assignment; governing workstream documents apply."}}, nil
	}
	current, _, found, err := seal.Latest(repository, stream)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: unit %s has no governing seal", decisioncontext.ErrIncomplete, unit)
	}
	u, err := sealedUnit(repository, coreadapter.Scope{Workstream: string(stream), Unit: unit})
	if err != nil {
		return nil, fmt.Errorf("%w: governing assignment for unit %s is unavailable: %v", decisioncontext.ErrIncomplete, unit, err)
	}
	section := recordEvidence("Subject unit assignment", "plan", plan.PlanDocument, current.Revision.Plan, u)
	section.Detail = "The exact unit selected from the governing sealed plan, including task, acceptance, constraints and boundaries."
	return []decisioncontext.Section{section}, nil
}

func contestDecisionEvidence(repository *trace.Repository, stream config.WorkstreamID, unit string, contest trace.Transition) ([]decisioncontext.Section, error) {
	sections := []decisioncontext.Section{recordEvidence("Current contest", "contest", contest.ID, contest.Revision, contest)}
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	var throughContest []trace.Document
	for _, d := range docs {
		if d.At.After(contest.At) {
			continue
		}
		throughContest = append(throughContest, d)
		if d.ID == execution.ReportDocument(unit) || d.ID == execution.ReviewDocument(unit) || execution.CheckPathPattern.MatchString(d.Path) && d.Unit == unit {
			section := documentEvidence(fmt.Sprintf("Candidate, review or check %s revision %d", d.ID, d.Revision), "unit-evidence", d)
			if !json.Valid([]byte(d.Content)) {
				section.Availability, section.Detail = decisioncontext.Unreadable, "Unit evidence is not readable JSON."
			}
			section.Detail += " Candidate/report, review identity or result, and check records through the current contest. Raw check output and repository files are not supplied."
			sections = append(sections, section)
		}
	}
	if contest.From == UnitReviewing || contest.From == UnitChecking {
		sections = append(sections, selectedDocument("Candidate report required by contested state", "unit-report", throughContest, execution.ReportDocument(unit), 0))
	}
	if contest.From == UnitReviewing {
		sections = append(sections, selectedDocument("Review record required by contested state", "unit-review", throughContest, execution.ReviewDocument(unit), 0))
	}
	threads, err := repository.Threads(stream)
	if err != nil {
		return nil, err
	}
	found := false
	for _, thread := range threads {
		if thread.Identity.Unit != unit || thread.Identity.Role != masonRole && thread.Identity.Role != reviewerRole {
			continue
		}
		for _, turn := range thread.Turns {
			if turn.Request.At.After(contest.At) {
				continue
			}
			found = true
			attempts := slices.Clone(turn.Attempts)
			for i := range attempts {
				attempts[i].SystemPrompt = nil
			}
			value := struct {
				Request  trace.Header
				Turn     string
				Status   string
				Attempts []trace.TurnAttempt
				Response *trace.TurnResponse
			}{turn.Request.Header, turn.Request.TurnID, turn.Status(), attempts, turn.Response}
			revision := turn.Request.Revision
			id := turn.Request.ID
			if turn.Response != nil {
				id, revision = turn.Response.ID, turn.Response.Revision
			}
			section := recordEvidence("Unit turn "+turn.Request.TurnID, "unit-turn", id, revision, value)
			section.Detail = "Durable unit turn outcome and all recorded execution attempts. Prompts, conversation history and attempt system prompts are intentionally omitted; failure, refusal and outcome evidence is retained."
			sections = append(sections, section)
		}
	}
	if !found {
		sections = append(sections, decisioncontext.Section{Label: "Unit attempt records",
			Source: decisioncontext.Source{Kind: "unit", ID: unit}, Required: true, Availability: decisioncontext.Missing,
			Detail: "No mason or reviewer turn evidence is available for this contest."})
	}
	return sections, nil
}

func amendmentDecisionEvidence(repository *trace.Repository, stream config.WorkstreamID, c intake.AmendmentCase) ([]decisioncontext.Section, error) {
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	baseline := selectedDocument("Requested amendment baseline seal", "seal", docs, seal.DocumentID, c.Request.SealRevision)
	if baseline.Availability != decisioncontext.Available || c.Request.SealRevision == 0 {
		return nil, fmt.Errorf("%w: amendment %s baseline seal revision %d is missing", decisioncontext.ErrIncomplete, c.Request.ID, c.Request.SealRevision)
	}
	current, err := seal.Parse([]byte(baseline.Content))
	if err != nil {
		return nil, fmt.Errorf("unreadable amendment baseline seal: %w", err)
	}
	sections, err := pinnedDecisionEvidence(repository, stream, current.Revision)
	if err != nil {
		return nil, err
	}
	sections = append(sections, baseline, recordEvidence("Amendment request", "amendment", c.Request.ID, c.Request.Revision, c.Request),
		documentEvidence("Presented amendment packet", "amendment-packet", c.Packet),
		documentEvidence("Proposed spec", "amendment-spec", c.Spec), documentEvidence("Proposed plan", "amendment-plan", c.Plan))
	var packet struct {
		Spec string
		Plan string
	}
	if err := json.Unmarshal([]byte(c.Packet.Content), &packet); err != nil {
		return nil, fmt.Errorf("unreadable amendment packet: %w", err)
	}
	if packet.Spec != c.Spec.Content || packet.Plan != c.Plan.Content {
		return nil, fmt.Errorf("%w: amendment packet and current proposal differ; recover a presentation matching the revisions the service would apply", decisioncontext.ErrIncomplete)
	}
	records, err := intake.AmendmentRecords(repository, stream, c.Request.ID)
	if err != nil {
		return nil, err
	}
	dissent := recordEvidence("Current amendment dissent dispositions", "amendment-packet", c.Packet.ID, c.Packet.Revision, intake.AmendmentDissent(records))
	dissent.Detail = "Current dispositions derived by the amendment debate reducer. The supplied debate records retain concession reasons and successful later revision acceptance."
	sections = append(sections, dissent)
	latest := map[string]trace.Document{}
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "amendments/"+c.Request.ID+"/round-") && d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var ids []string
	for id := range latest {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		sections = append(sections, documentEvidence("Amendment debate "+id, "amendment-debate", latest[id]))
	}
	units, err := discoveryUnitEvidence(repository, stream)
	return append(sections, units...), err
}

func discoveryUnitEvidence(repository *trace.Repository, stream config.WorkstreamID) ([]decisioncontext.Section, error) {
	current, _, found, err := seal.Latest(repository, stream)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: current unit assignments have no governing seal", decisioncontext.ErrIncomplete)
	}
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	if current.Revision.Plan == 0 {
		kind, err := intake.StreamKind(repository, stream)
		if err != nil {
			return nil, err
		}
		if !kind.Documents.Planned() {
			return []decisioncontext.Section{{Label: "Current unit assignments", Required: true,
				Availability: decisioncontext.Inapplicable, Detail: "This workstream kind has no plan units to receive an assignment."}}, nil
		}
	}
	graph := selectedDocument("Unit assignments", "plan", docs, plan.PlanDocument, current.Revision.Plan)
	if graph.Availability != decisioncontext.Available {
		return nil, fmt.Errorf("%w: governing unit assignments are missing", decisioncontext.ErrIncomplete)
	}
	p, err := plan.Parse([]byte(graph.Content))
	if err != nil {
		return nil, fmt.Errorf("unreadable governing unit assignments: %w", err)
	}
	var sections []decisioncontext.Section
	for _, u := range p.Units {
		state, err := repository.Workflow(stream, trace.UnitSubject(u.ID))
		if err != nil {
			return nil, err
		}
		section := recordEvidence("Current unit state "+u.ID, "unit-state", trace.UnitSubject(u.ID), int(state.Version), state)
		if state.Version == 0 {
			section.Availability, section.Detail = decisioncontext.Missing, "No workflow state is recorded for this governing plan unit."
		}
		section.Detail += " The governing plan supplies the assignment and acceptance. Assignment of discovered work requires a unit not yet approved; the outcome tool validates the manager's exact unit choice. Started and merged unit constraints also apply to amendments."
		sections = append(sections, section)
	}
	return sections, nil
}
