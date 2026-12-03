package intake

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

// GoverningEvidence collects independent intent, current authority and dissent,
// and the sealed governing documents when present. A gate about built work
// requires a seal; intake questions can precede one.
func (s *Controller) GoverningEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, requireSeal bool) ([]decisioncontext.Section, error) {
	project, err := repository.ProjectFor(stream)
	if err != nil {
		return nil, err
	}
	repository = project
	out, err := OwnerIntentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	authority, err := s.AuthorityEvidence(ctx, repository, stream)
	if err != nil {
		return nil, err
	}
	out = append(out, authority...)
	dissent, err := DissentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	out = append(out, dissent...)
	current, doc, found, err := seal.Latest(repository, stream)
	if err != nil {
		return nil, err
	}
	if !found {
		section := decisioncontext.Section{Label: "Governing seal", Required: true, Availability: decisioncontext.Inapplicable, Detail: "This intake decision precedes a governing seal; drafts do not supply approved intent."}
		if requireSeal {
			section.Availability, section.Detail = decisioncontext.Missing, "Built work requires its governing seal and exact approved document revisions."
		}
		return workstreamEvidence(append(out, section), repository.Project(), stream), nil
	}
	out = append(out, evidence("Governing seal", "seal", doc))
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	for _, pin := range []struct {
		id       string
		revision int
	}{{plan.SpecDocument, current.Revision.Spec}, {plan.PlanDocument, current.Revision.Plan}} {
		section := decisioncontext.Section{Label: "Sealed governing " + pin.id, Source: decisioncontext.Source{Kind: pin.id, ID: pin.id, Revision: pin.revision}, Required: true, Availability: decisioncontext.Missing, Detail: "Recover the exact sealed document; a later draft cannot substitute."}
		if pin.id == plan.PlanDocument && pin.revision == 0 {
			kind, err := StreamKind(repository, stream)
			if err != nil {
				return nil, err
			}
			if !kind.Documents.Planned() {
				section.Availability, section.Detail = decisioncontext.Inapplicable, "This workstream kind has no governing plan."
			}
		}
		for _, d := range docs {
			if d.ID == pin.id && d.Revision == pin.revision {
				section = evidence(section.Label, pin.id, d)
				break
			}
		}
		out = append(out, section)
	}
	return workstreamEvidence(out, repository.Project(), stream), nil
}

func workstreamEvidence(sections []decisioncontext.Section, project config.ProjectID, stream config.WorkstreamID) []decisioncontext.Section {
	for i := range sections {
		if sections[i].Source.ID == "" {
			continue
		}
		switch sections[i].Source.Kind {
		case "runtime":
		case "charter":
			sections[i].Source.ID = string(project) + "/" + sections[i].Source.ID
		default:
			sections[i].Source.ID = string(stream) + "/" + sections[i].Source.ID
		}
		sections[i].Detail += fmt.Sprintf(" Collected for project %s, workstream %s.", project, stream)
	}
	return sections
}

func collectedRecord(label, kind string, h trace.Header, record any) (decisioncontext.Section, error) {
	body, err := json.Marshal(record)
	if err != nil {
		return decisioncontext.Section{}, err
	}
	return decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: string(h.Workstream) + "/" + h.ID, Revision: h.Revision}, Required: true, Availability: decisioncontext.Available, Content: string(body)}, nil
}

func (s *Controller) escalationEvidence(ctx context.Context, repository *trace.Repository, e trace.InboxEntry) ([]decisioncontext.Section, error) {
	var out []decisioncontext.Section
	seen := map[config.WorkstreamID]bool{}
	for _, q := range e.Questions {
		if !seen[q.Asked.Workstream] {
			governing, err := s.GoverningEvidence(ctx, repository, q.Asked.Workstream, false)
			if err != nil {
				return nil, err
			}
			for i := range governing {
				governing[i].Label = string(q.Asked.Workstream) + ": " + governing[i].Label
			}
			out = append(out, governing...)
			seen[q.Asked.Workstream] = true
		}
		for _, record := range []struct {
			label string
			q     trace.Question
		}{{"Original question", q.Asked}, {"Manager escalation and authorized options", q.Latest}} {
			section, err := collectedRecord(record.label+" "+string(q.Asked.Workstream)+":"+q.Asked.ID, "question", record.q.Header, record.q)
			if err != nil {
				return nil, err
			}
			section.Detail = "Original question and latest escalation have distinct revisions. Manager recommendations are advice, not independent owner authorization."
			out = append(out, section)
		}
		for _, citation := range q.Asked.CharterConflict {
			out = append(out, citedCharterEvidence(ctx, repository, q.Asked.Workstream, citation, "Conflicting charter "+string(q.Asked.Workstream)+":"+q.Asked.ID+" "+citation))
		}
	}
	return out, nil
}

func citedCharterEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, citation, label string) decisioncontext.Section {
	section := decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: "charter", ID: citation}, Required: true, Availability: decisioncontext.Missing}
	member, _, err := repository.ResolveCharter(ctx, stream, citation)
	if err != nil {
		section.Detail = "Recover the cited member charter rule: " + err.Error()
		return section
	}
	section = evidence(label, "charter", member.Document)
	section.Source.ID = string(member.Project) + "/" + member.Document.ID
	section.Detail = fmt.Sprintf("Governs project %s, member %s; cited as %s. Full standing charter, independent of the proposal or conflict report.", member.Project, member.Workstream, citation)
	return section
}

func (s *Controller) charterEvidence(ctx context.Context, repository *trace.Repository, p trace.CharterProposalState) ([]decisioncontext.Section, error) {
	out, err := s.GoverningEvidence(ctx, repository, p.Workstream, false)
	if err != nil {
		return nil, err
	}
	out = append(out, evidence("Proposed standing charter rule", "charter-proposal", p.Latest))
	if p.Proposal.Amends != "" {
		out = append(out, citedCharterEvidence(ctx, repository, p.Workstream, p.Proposal.Amends, "Standing rule cited by the charter proposal"))
	}
	source, stream := repository, p.Workstream
	if p.Proposal.SourceWorkstream != "" {
		stream = p.Proposal.SourceWorkstream
	}
	if p.Proposal.SourceProject != "" && p.Proposal.SourceProject != repository.Project() {
		source = nil
		_, projects := s.Runtimes()
		for _, project := range projects {
			if project.ID == p.Proposal.SourceProject {
				source = project.Repository
				break
			}
		}
	}
	ruling := decisioncontext.Section{Label: "Source ruling for the proposed rule", Source: decisioncontext.Source{Kind: "ruling", ID: p.Proposal.Ruling, Revision: p.Proposal.RulingRevision}, Required: true, Availability: decisioncontext.Missing, Detail: "Recover the independently recorded source ruling at the proposal's revision; quoted owner words alone are insufficient."}
	if source != nil {
		if source.Project() != repository.Project() || stream != p.Workstream {
			governing, err := s.GoverningEvidence(ctx, source, stream, false)
			if err != nil {
				return nil, err
			}
			for i := range governing {
				governing[i].Label = "Source ruling workstream: " + governing[i].Label
			}
			out = append(out, governing...)
		}
		rulings, err := trace.Read[trace.Ruling](source, stream)
		if err != nil {
			return nil, err
		}
		for _, r := range rulings {
			if "workstreams/"+string(r.Workstream)+"/questions/"+r.QuestionID+"/rulings.jsonl" != p.Proposal.Ruling || r.Revision != p.Proposal.RulingRevision {
				continue
			}
			ruling, err = collectedRecord(ruling.Label, "ruling", r.Header, r)
			if err != nil {
				return nil, err
			}
			questions, err := source.Questions(stream)
			if err != nil {
				return nil, err
			}
			question := decisioncontext.Section{Label: "Originating charter question", Required: true, Availability: decisioncontext.Missing, Detail: "Recover the question the source ruling answers."}
			for _, q := range questions {
				if q.Asked.ID == r.QuestionID {
					question, err = collectedRecord(question.Label, "question", q.Asked.Header, q.Asked)
					if err != nil {
						return nil, err
					}
					break
				}
			}
			out = append(out, question)
			break
		}
	}
	return append(out, ruling), nil
}

func (s *Controller) composeEscalation(repository *trace.Repository, g *Gate, purpose string, sections []decisioncontext.Section) (string, []jev.Source, error) {
	kind, err := StreamKind(repository, g.Stream)
	if err != nil {
		return "", nil, err
	}
	req, _, err := jev.ComposeDecision(s.Current().Jev.Model, jev.DecisionRequest{Kind: g.Kind, Options: g.Options}, decisioncontext.Input{
		Purpose: purpose, Authority: decisioncontext.DecisionAuthority(kind.Documents.Planned()),
		Criteria: []string{"Assess the actual question and legal options against recorded intent, standing charter constraints, current rulings, explicit holds and current dissent dispositions with their reasons.", "Recommendations are advice. Preserve binding owner and charter concerns until an authorized disposition resolves them. Use offered deferral or the existing confidence-based fallback for substantive uncertainty; missing evidence is not authorization."}, Sections: sections})
	if err != nil {
		return "", nil, err
	}
	return req.State, req.Sources, nil
}
