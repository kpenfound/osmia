package lifecycle

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Controller) dependencyRoutingEvidence(repo *trace.Repository, c *dependencyCase) func(context.Context) ([]decisioncontext.Section, error) {
	if c == nil {
		return nil
	}
	return func(ctx context.Context) ([]decisioncontext.Section, error) {
		up, ok := s.upstreamOf(repo, c.Upstream)
		if !ok {
			return []decisioncontext.Section{{Label: "Upstream authoritative records", Required: true, Availability: decisioncontext.Unreadable, Detail: "The upstream trace is unavailable."}}, nil
		}
		sections, err := intake.OwnerIntentEvidence(up, c.Upstream)
		if err != nil {
			return nil, err
		}
		authority, err := s.Intake().TransitionAuthorityEvidence(ctx, up, c.Upstream)
		if err != nil {
			return nil, err
		}
		sections = append(sections, authority...)
		current, _, sealed, err := seal.Latest(up, c.Upstream)
		if err != nil {
			return nil, err
		}
		docs, err := trace.Read[trace.Document](up, c.Upstream)
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			if d.ID == plan.SpecDocument && sealed && d.Revision == current.Revision.Spec ||
				d.ID == plan.PlanDocument && sealed && d.Revision == current.Revision.Plan ||
				d.ID == delivery.FinalReportDocument {
				sections = append(sections, decisioncontext.Section{Label: fmt.Sprintf("Record %s revision %d", d.ID, d.Revision), Source: decisioncontext.Source{Kind: "document", ID: d.ID, Revision: d.Revision}, Required: true, Availability: decisioncontext.Available, Content: d.Content})
			}
		}
		if !sealed {
			sections = append(sections, decisioncontext.Section{Label: "Upstream governing seal", Availability: decisioncontext.Inapplicable, Required: true, Detail: "The upstream ended without a ratified seal. Its handed intent and recorded terminal outcome are authoritative; drafts are not owner approval."})
		}
		for i := range sections {
			sections[i].Label = "Upstream " + sections[i].Label
			if sections[i].Source.ID != "" {
				sections[i].Source.ID = fmt.Sprintf("%s/%s/%s", up.Project(), c.Upstream, sections[i].Source.ID)
			}
		}
		return sections, nil
	}
}
