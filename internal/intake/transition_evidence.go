package intake

import (
	"context"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/charter"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

// TransitionEvidence collects independent intent, authority and the applicable
// governing revisions for routing. Debate uses its group-pinned or current draft.
func (s *Controller) TransitionEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, debate bool) ([]decisioncontext.Section, error) {
	sections, err := OwnerIntentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	authority, err := s.TransitionAuthorityEvidence(ctx, repository, stream)
	if err != nil {
		return nil, err
	}
	sections = append(sections, authority...)
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	kind, err := StreamKind(repository, stream)
	if err != nil {
		return nil, err
	}
	current, _, sealed, err := seal.Latest(repository, stream)
	if err != nil {
		return nil, err
	}
	pin := current.Revision
	specLabel, planLabel := "Governing routing spec", "Governing routing plan"
	if debate {
		pin, err = (&Debate{Repository: repository}).DraftPin(stream)
		if err != nil {
			return nil, err
		}
		specLabel, planLabel = "Proposed routing spec", "Proposed routing plan"
		dissent, err := DissentEvidence(repository, stream)
		if err != nil {
			return nil, err
		}
		sections = append(sections, dissent...)
		for _, d := range docs {
			if strings.HasPrefix(d.Path, "shed/") && (strings.HasSuffix(d.Path, "/reply.json") || strings.HasSuffix(d.Path, "/redrafted.json")) {
				sections = append(sections, evidence(fmt.Sprintf("Debate reply %s revision %d", d.ID, d.Revision), "shed-reply", d))
			}
		}
	} else if !sealed {
		sections = append(sections, decisioncontext.Section{Label: "Governing seal", Source: decisioncontext.Source{Kind: "seal", ID: seal.DocumentID}, Required: true, Availability: decisioncontext.Missing, Detail: "Routing needs the ratified governing revisions; no seal is recorded."})
	}
	sections = append(sections, pinnedEvidence(docs, specLabel, "spec", kind.Documents.Drafted[0], pin.Spec))
	if kind.Documents.Planned() {
		sections = append(sections, pinnedEvidence(docs, planLabel, "plan", plan.PlanDocument, pin.Plan))
	}
	return sections, nil
}

// TransitionAuthorityEvidence reads authority from the supplied trace, including
// archived or controller-owned traces outside the running service's active set.
func (s *Controller) TransitionAuthorityEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) ([]decisioncontext.Section, error) {
	local := *s
	local.LoadCharter = func(ctx context.Context, _ config.ProjectID) (trace.Document, charter.Charter, error) {
		doc, err := repository.Charter(ctx)
		return doc, charter.Parse(doc.Content), err
	}
	return local.AuthorityEvidence(ctx, repository, stream)
}
