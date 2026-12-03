package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func evidence(label, kind string, d trace.Document) decisioncontext.Section {
	return decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: d.ID, Revision: d.Revision},
		Required: true, Availability: decisioncontext.Available, Content: d.Content}
}

// OwnerIntentEvidence collects the immutable handed input independently of any
// proposal. Design transcripts remain subordinate to the brief. Older hand-ins
// identify their intake origin and the limits of that baseline.
func OwnerIntentEvidence(repository *trace.Repository, stream config.WorkstreamID) ([]decisioncontext.Section, error) {
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if d.ID != HandedDocument || d.Revision != 1 {
			continue
		}
		section := evidence("Owner intent baseline", "handed", d)
		section.Detail = fmt.Sprintf("Immutable intake at %s, source %q, actor %s/%s. Independent of the proposed spec and plan.", d.Path, d.Source, d.Actor.Kind, d.Actor.ID)
		if strings.HasPrefix(d.Source, "design:") && d.Path == DesignBriefPath {
			brief, transcript, found := strings.Cut(d.Content, DesignTranscriptHeading)
			if !found {
				section.Availability = decisioncontext.Unreadable
				section.Detail += " The design brief/transcript boundary is unavailable; recover the handed record."
				return []decisioncontext.Section{section}, nil
			}
			section.Content = brief
			section.Detail += " The handed brief takes precedence wherever the attached transcript differs."
			attached := evidence("Attached design transcript", "handed", d)
			attached.Required = false
			attached.Content = transcript
			attached.Detail = "Supporting history only; conflicts never override the handed brief."
			if strings.TrimSpace(transcript) == "" {
				attached.Availability = decisioncontext.Empty
			}
			return []decisioncontext.Section{section, attached}, nil
		}
		section.Label = "Legacy intake baseline"
		section.Detail += " No structured owner-started design brief is recorded. This handed intake is the authoritative baseline; it does not supply separate design decisions or rejected options."
		return []decisioncontext.Section{section}, nil
	}
	return []decisioncontext.Section{{Label: "Owner intent baseline", Source: decisioncontext.Source{Kind: "handed", ID: HandedDocument, Revision: 1},
		Required: true, Availability: decisioncontext.Missing, Detail: "No immutable handed brief or authoritative legacy handed intake is recorded. A draft or recommendation cannot substitute for owner intent."}}, nil
}

// AuthorityEvidence collects the applicable project charter, current workstream
// rulings, owner redraft instructions and explicit runtime owner holds.
func (s *Controller) AuthorityEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) ([]decisioncontext.Section, error) {
	project := repository.Project()
	charter := decisioncontext.Section{Label: "Applicable project charter", Source: decisioncontext.Source{Kind: "charter", ID: "charter"},
		Required: true, Availability: decisioncontext.Missing, Detail: "The applicable charter must be readable."}
	if s.LoadCharter != nil {
		d, _, err := s.LoadCharter(ctx, project)
		if err != nil {
			charter.Availability, charter.Detail = decisioncontext.Unreadable, err.Error()
		} else {
			charter = evidence(charter.Label, "charter", d)
			if strings.TrimSpace(d.Content) == "" {
				charter.Availability, charter.Content, charter.Detail = decisioncontext.Empty, "", "The authoritative standing charter is empty; it adds no project rules."
			}
		}
	}
	out := []decisioncontext.Section{charter}
	questions, err := repository.Questions(stream)
	if err != nil {
		return nil, err
	}
	for _, q := range questions {
		r := q.Ruling
		if r == nil || r.Decision != trace.DecisionRuling {
			continue
		}
		body, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		out = append(out, decisioncontext.Section{Label: "Current ruling on question " + q.Asked.ID,
			Source:   decisioncontext.Source{Kind: "ruling", ID: r.ID, Revision: r.Revision},
			Required: true, Availability: decisioncontext.Available,
			Content: "Question: " + q.Asked.Question + "\nRuling: " + string(body),
			Detail:  "Current authoritative ruling on this workstream; OwnerResponse is the original ruling and ReturnedAnswer is its relay. DecidedBy retains delegated decision provenance."})
	}
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	latest := map[string]trace.Document{}
	for _, d := range docs {
		if d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var ids []string
	for id, d := range latest {
		if d.Actor.Kind == "owner" && strings.HasPrefix(d.Path, "shed/") && strings.HasSuffix(d.Path, "/redraft.json") {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		out = append(out, evidence("Owner redraft instructions "+id, "owner-redraft", latest[id]))
	}
	holds := decisioncontext.Section{Label: "Explicit owner holds", Source: decisioncontext.Source{Kind: "runtime", ID: "runtime.json"},
		Required: true, Availability: decisioncontext.Empty, Detail: "No applicable explicit owner pause is currently recorded."}
	if s.Effective == nil {
		holds.Availability, holds.Detail = decisioncontext.Missing, "Current runtime owner controls are unavailable."
	} else {
		state, diagnostics := s.Effective()
		if len(diagnostics) != 0 {
			holds.Availability, holds.Detail = decisioncontext.Unreadable, fmt.Sprintf("Runtime diagnostics: %v", diagnostics)
		} else {
			var pauses []runtime.Pause
			for _, p := range state.Pauses {
				if p.Source == runtime.PauseOwner && (p.Target.Scope == "factory" ||
					p.Target.Scope == "project" && p.Target.Project == project ||
					p.Target.Scope == "workstream" && p.Target.Project == project && p.Target.Workstream == stream) {
					pauses = append(pauses, p)
				}
			}
			if len(pauses) != 0 {
				body, err := json.Marshal(pauses)
				if err != nil {
					return nil, err
				}
				holds.Availability, holds.Content = decisioncontext.Available, string(body)
				holds.Detail = "Current explicit owner controls, including scope, mode, reason and time. This decision does not lift a pause."
			}
		}
	}
	return append(out, holds), nil
}

// DissentEvidence preserves current dispositions and their reasons alongside
// committee records that explain concessions and acceptance of later revisions.
func DissentEvidence(repository *trace.Repository, stream config.WorkstreamID) ([]decisioncontext.Section, error) {
	records, err := shed.Records(repository, stream)
	if err != nil {
		return nil, err
	}
	entries, err := DissentRecord(repository, stream, records)
	if err != nil {
		return nil, err
	}
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	latest := map[string]trace.Document{}
	for _, d := range docs {
		if d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var out []decisioncontext.Section
	var ids []string
	for id, d := range latest {
		if strings.HasPrefix(d.Path, "shed/") && (strings.HasSuffix(d.Path, "/rulings.json") || shed.IsManagerPath(d.Path)) {
			ids = append(ids, id)
		}
	}
	for _, r := range records {
		ids = append(ids, shed.DocumentID(r.Round, r.Member))
	}
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		d, ok := latest[id]
		if !ok {
			return nil, fmt.Errorf("dissent source %s is unavailable", id)
		}
		section := evidence("Dissent history "+id, "dissent-record", d)
		section.Detail = "Historical contribution or disposition. Concessions retain their reasons. A successful objection-free later revision accepts that revision; failed turns do not. Current blocking force is separate from original authority: kind and member identify authority."
		for _, r := range records {
			if shed.DocumentID(r.Round, r.Member) != id {
				continue
			}
			var current []shed.Entry
			for _, e := range entries {
				if e.Member == r.Member && e.Round == r.Round {
					current = append(current, e)
				}
			}
			body, err := json.Marshal(current)
			if err != nil {
				return nil, err
			}
			section.Content += "\nCurrent dissent dispositions for this contribution: " + string(body)
			section.Detail += " Current dispositions are derived from these supplied records and the latest owner/manager rulings, including dismissal and resolution notes. Objections absent from current standing were conceded or accepted on a successful later revision, as recorded in the supplied history."
		}
		out = append(out, section)
	}
	if len(out) == 0 {
		out = append(out, decisioncontext.Section{Label: "Current dissent dispositions",
			Source: decisioncontext.Source{Kind: "workstream", ID: string(stream)}, Required: true,
			Availability: decisioncontext.Empty, Detail: "The workstream has no committee objections or dispositions recorded."})
	}
	return out, nil
}
