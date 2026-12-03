package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func pinnedEvidence(docs []trace.Document, label, kind, id string, revision int) decisioncontext.Section {
	for _, d := range docs {
		if d.ID == id && d.Revision == revision && revision > 0 {
			return evidence(label, kind, d)
		}
	}
	return decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: id, Revision: revision},
		Required: true, Availability: decisioncontext.Missing, Detail: "The exact applicable revision is required; a latest draft cannot replace it."}
}

func (s *Controller) packetObjectionEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, entry shed.Entry) ([]decisioncontext.Section, error) {
	sections, err := OwnerIntentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	authority, err := s.AuthorityEvidence(ctx, repository, stream)
	if err != nil {
		return nil, err
	}
	sections = append(sections, authority...)
	dissent, err := DissentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	sections = append(sections, dissent...)
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	packet, doc, found, err := shed.LatestPacket(repository, stream)
	if err != nil {
		return nil, err
	}
	if !found {
		return append(sections, decisioncontext.Section{Label: "Ratification packet", Source: decisioncontext.Source{Kind: "packet"},
			Required: true, Availability: decisioncontext.Missing, Detail: "Recover the packet and its pinned proposal before judging an objection."}), nil
	}
	sections = append(sections, evidence("Ratification packet", "packet", doc))
	kind, err := StreamKind(repository, stream)
	if err != nil {
		return nil, err
	}
	sections = append(sections, pinnedEvidence(docs, "Pinned spec", "spec", kind.Documents.Drafted[0], packet.Revision.Spec))
	if kind.Documents.Planned() {
		sections = append(sections, pinnedEvidence(docs, "Pinned plan", "plan", plan.PlanDocument, packet.Revision.Plan))
	}
	current, err := Dissent(repository, stream)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(current, func(e shed.Entry) bool { return e.ID == entry.ID })
	if i < 0 {
		return append(sections, decisioncontext.Section{Label: "Selected objection",
			Source:   decisioncontext.Source{Kind: "dissent-record", ID: shed.DocumentID(entry.Round, entry.Member)},
			Required: true, Availability: decisioncontext.Stale, Detail: "The selected objection no longer stands. Read the current packet dispositions."}), nil
	}
	expectedKind, _ := objectionKind(entry)
	actualKind, eligible := objectionKind(current[i])
	if !eligible || actualKind != expectedKind {
		return append(sections, decisioncontext.Section{Label: "Selected objection",
			Source:   decisioncontext.Source{Kind: "dissent-record", ID: shed.DocumentID(entry.Round, entry.Member)},
			Required: true, Availability: decisioncontext.Stale, Detail: "The selected objection's authority or disposition changed. Read the current packet dispositions."}), nil
	}
	entry = current[i]
	selected := pinnedEvidence(docs, "Selected objection", "dissent-record", shed.DocumentID(entry.Round, entry.Member), 0)
	for _, d := range docs {
		if d.ID == selected.Source.ID && d.Revision > selected.Source.Revision {
			selected = evidence(selected.Label, "dissent-record", d)
		}
	}
	body, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	selected.Content += "\nCurrent selected objection: " + string(body)
	selected.Detail = "Kind and member identify original authority; Blocking is current force. Disposition, Note and Escalation retain the actual status and reasons. Historical contributions and current rulings are supplied separately."
	sections = append(sections, selected)
	if entry.Kind == shed.CharterConflict {
		projects := map[config.ProjectID]bool{}
		citations := slices.Clone(entry.Citations)
		slices.Sort(citations)
		for _, citation := range slices.Compact(citations) {
			member, _, err := repository.ResolveCharter(ctx, stream, citation)
			if err != nil {
				sections = append(sections, decisioncontext.Section{Label: "Conflict rule " + citation,
					Source: decisioncontext.Source{Kind: "charter", ID: citation}, Required: true,
					Availability: decisioncontext.Unreadable, Detail: err.Error()})
				continue
			}
			projects[member.Project] = true
			section := evidence("Conflict rule "+citation, "charter", member.Document)
			section.Source.ID = string(member.Project) + "/" + member.Document.ID
			section.Detail = fmt.Sprintf("Authoritative charter of project %s, member %s, cited as %s.", member.Project, member.Workstream, citation)
			sections = append(sections, section)
		}
		if len(projects) < 2 {
			sections = append(sections, decisioncontext.Section{Label: "Conflicting charter authorities",
				Source: decisioncontext.Source{Kind: "workstream", ID: string(stream)}, Required: true,
				Availability: decisioncontext.Missing, Detail: "A charter conflict requires readable cited rules from at least two member projects."})
		}
	}
	latest := map[string]trace.Document{}
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "shed/") && strings.HasSuffix(d.Path, "/reply.json") && d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var ids []string
	for id := range latest {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		sections = append(sections, evidence("Architect reply "+id, "reply", latest[id]))
	}
	if len(ids) == 0 {
		sections = append(sections, decisioncontext.Section{Label: "Architect replies", Source: decisioncontext.Source{Kind: "workstream", ID: string(stream)},
			Required: true, Availability: decisioncontext.Empty, Detail: "No architect reply is recorded; no answer to the objection is presumed."})
	}
	return sections, nil
}

func (s *Controller) amendmentEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, c AmendmentCase, current seal.Seal) ([]decisioncontext.Section, error) {
	sections, err := OwnerIntentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	authority, err := s.AuthorityEvidence(ctx, repository, stream)
	if err != nil {
		return nil, err
	}
	sections = append(sections, authority...)
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	baseline := pinnedEvidence(docs, "Governing amendment seal", "seal", seal.DocumentID, c.Request.SealRevision)
	governing, _, sealed, err := seal.Latest(repository, stream)
	if err != nil {
		return nil, err
	}
	matches, err := AmendmentSealMatches(repository, stream, c.Request.SealRevision, current)
	if err != nil {
		baseline.Availability, baseline.Detail = decisioncontext.Unreadable, err.Error()
	} else if !matches || !sealed || governing.Seal != current.Seal || governing.SpecHash != current.SpecHash || governing.Revision != current.Revision {
		baseline.Availability, baseline.Detail = decisioncontext.Stale, "The governing seal changed since filing. Retire this amendment through the existing path and file against the current seal."
	}
	sections = append(sections, baseline)
	kind, err := StreamKind(repository, stream)
	if err != nil {
		return nil, err
	}
	sections = append(sections, pinnedEvidence(docs, "Sealed governing spec", "spec", kind.Documents.Drafted[0], current.Revision.Spec))
	if kind.Documents.Planned() {
		sections = append(sections, pinnedEvidence(docs, "Sealed governing plan", "plan", plan.PlanDocument, current.Revision.Plan))
	}
	request, err := json.Marshal(c.Request)
	if err != nil {
		return nil, err
	}
	sections = append(sections, decisioncontext.Section{Label: "Amendment request",
		Source:   decisioncontext.Source{Kind: "amendment", ID: c.Request.ID, Revision: c.Request.Revision},
		Required: true, Availability: decisioncontext.Available, Content: string(request),
		Detail: "The request describes the proposed intent change; it is not independent owner authorization."})
	packet := evidence("Presented amendment packet", "amendment-packet", c.Packet)
	packet.Detail = "Presentation snapshot and recommendation; current dissent and authority are collected separately."
	now, found, err := ReadAmendment(repository, stream, c.Request.ID)
	if err != nil {
		return nil, err
	}
	if !found || now.Packet.Revision != c.Packet.Revision || now.Spec.Revision != c.Spec.Revision || now.Plan.Revision != c.Plan.Revision {
		packet.Availability, packet.Detail = decisioncontext.Stale, "The selected packet or proposal revisions changed before evidence collection. Read the current amendment."
	}
	var parsed amendmentPacket
	if err := json.Unmarshal([]byte(c.Packet.Content), &parsed); err != nil {
		packet.Availability, packet.Detail = decisioncontext.Unreadable, "The presented amendment packet cannot be read: "+err.Error()
	} else if parsed.Spec != c.Spec.Content || kind.Documents.Planned() && parsed.Plan != c.Plan.Content {
		packet.Availability, packet.Detail = decisioncontext.Stale, "The packet's proposal text differs from the selected proposal revisions that application will record. Recover a consistent presentation."
	}
	sections = append(sections, packet)
	for _, proposal := range []struct {
		label    string
		doc      trace.Document
		required bool
	}{{"Proposed amendment spec", c.Spec, true}, {"Proposed amendment plan", c.Plan, kind.Documents.Planned()}} {
		if !proposal.required {
			continue
		}
		section := evidence(proposal.label, "amendment-proposal", proposal.doc)
		section.Detail = "Exact proposal revision selected by ReadAmendment and recorded in the application decision; the packet must contain the same text."
		if proposal.doc.Revision == 0 {
			section.Availability = decisioncontext.Missing
		}
		sections = append(sections, section)
	}
	records, err := AmendmentRecords(repository, stream, c.Request.ID)
	if err != nil {
		return nil, err
	}
	entries := AmendmentDissent(records)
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
		section := evidence("Amendment debate "+id, "amendment-debate", latest[id])
		for _, record := range records {
			if latest[id].Path != AmendmentRoundPath(c.Request.ID, record.Round, record.Member) {
				continue
			}
			var current []shed.Entry
			for _, entry := range entries {
				if entry.Member == record.Member && entry.Round == record.Round {
					current = append(current, entry)
				}
			}
			body, err := json.Marshal(current)
			if err != nil {
				return nil, err
			}
			section.Content += "\nCurrent amendment dissent for this contribution: " + string(body)
			section.Detail = "Current dispositions derived from the supplied amendment debate records. Concessions and later revision acceptance retain their reasons in that history. Engineering concerns are advisory; unresolved owner and charter concerns bind."
		}
		sections = append(sections, section)
	}
	if len(records) == 0 {
		sections = append(sections, decisioncontext.Section{Label: "Current amendment dissent",
			Source:   decisioncontext.Source{Kind: "workstream", ID: string(stream)},
			Required: true, Availability: decisioncontext.Empty, Detail: "No amendment committee objections are recorded."})
	}
	return sections, nil
}

func amendmentJudgmentProposal(repository *trace.Repository, stream config.WorkstreamID, c AmendmentCase, judgment string) *APIError {
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return &APIError{Code: Internal, Message: "Cannot read the amendment judgment before applying its proposal."}
	}
	var doc trace.Document
	for _, d := range docs {
		if d.ID == judgment && d.Revision > doc.Revision {
			doc = d
		}
	}
	var record jev.Record
	if err := json.Unmarshal([]byte(doc.Content), &record); err != nil {
		return &APIError{Code: Internal, Message: "Cannot read the amendment judgment before applying its proposal."}
	}
	if record.Task != jev.KindIntentAmendment.Task() || record.Version < 2 {
		return nil
	}
	for _, expected := range []jev.Source{
		{Kind: "amendment-packet", ID: c.Packet.ID, Revision: c.Packet.Revision},
		{Kind: "amendment-proposal", ID: c.Spec.ID, Revision: c.Spec.Revision},
		{Kind: "amendment-proposal", ID: c.Plan.ID, Revision: c.Plan.Revision},
	} {
		if expected.ID == "" && expected.Revision == 0 {
			continue
		}
		if !slices.Contains(record.Sources, expected) {
			return &APIError{Code: Conflict, Message: "The presented amendment packet or proposal revisions differ from the recorded judgment; the decision is the owner's."}
		}
	}
	return nil
}
