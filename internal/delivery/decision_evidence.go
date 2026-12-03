package delivery

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

// DecisionEvidence collects publication evidence for the presented review and
// exact draft, with independent intent and current authority. Required records
// remain whole; missing or stale records prevent a composed request.
func (s *Controller) DecisionEvidence(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, p DeliveryPresentation) ([]decisioncontext.Section, error) {
	sections, err := intake.OwnerIntentEvidence(repository, stream)
	if err != nil {
		return nil, err
	}
	if s.AuthorityEvidence == nil {
		sections = append(sections, decisioncontext.Section{Label: "Applicable authority", Required: true,
			Availability: decisioncontext.Missing, Detail: "Current charter, rulings and owner controls are unavailable."})
	} else {
		authority, err := s.AuthorityEvidence(ctx, repository, stream)
		if err != nil {
			return nil, err
		}
		sections = append(sections, authority...)
	}
	docs, err := trace.DocumentsByID(repository, stream,
		FinalReportDocument, plan.SpecDocument, FinalChecksDocument(p.Report.Review), BriefDocument(p.Report.Review), PublicationDocument)
	if err != nil {
		return nil, err
	}
	pinned := func(label, kind, id string, revision int) decisioncontext.Section {
		section := decisioncontext.Section{Label: label, Source: decisioncontext.Source{Kind: kind, ID: id, Revision: revision},
			Required: true, Availability: decisioncontext.Missing, Detail: "The record at the applicable revision is required."}
		for _, d := range docs {
			if d.ID == id && d.Revision == revision && revision > 0 {
				section.Availability, section.Content, section.Detail = decisioncontext.Available, d.Content, ""
			}
		}
		return section
	}
	latest := func(id string) trace.Document {
		var out trace.Document
		for _, d := range docs {
			if d.ID == id && d.Revision > out.Revision {
				out = d
			}
		}
		return out
	}
	review := pinned("Exact final review and findings", "final-review", FinalReportDocument, p.ReviewRevision)
	if latest(FinalReportDocument).Revision != p.ReviewRevision {
		review.Availability, review.Detail = decisioncontext.Stale, "The presented final review is no longer current."
	}
	var report FinalReport
	if review.Availability == decisioncontext.Available {
		if err := json.Unmarshal([]byte(review.Content), &report); err != nil {
			review.Availability, review.Detail = decisioncontext.Unreadable, err.Error()
		} else if report.Review != p.Report.Review || report.Commit != p.Report.Commit {
			review.Availability, review.Detail = decisioncontext.Stale, "The presented review identity does not match its source."
		}
	}
	sections = append(sections, review, pinned("Governing reviewed spec", "spec", plan.SpecDocument, p.Report.Spec))
	checkDoc := latest(FinalChecksDocument(p.Report.Review))
	checks := pinned("Commit-matched check evidence", "final-checks", FinalChecksDocument(p.Report.Review), checkDoc.Revision)
	if checks.Availability == decisioncontext.Available {
		var run FinalCheckRun
		if err := json.Unmarshal([]byte(checks.Content), &run); err != nil {
			checks.Availability, checks.Detail = decisioncontext.Unreadable, err.Error()
		} else if run.Review != p.Report.Review || run.Commit != p.Report.Commit {
			checks.Availability, checks.Detail = decisioncontext.Stale, "The recorded checks belong to a different review or commit."
		}
	}
	if p.Checks != nil {
		checks.Detail += " Presented check state: " + routeChecks(p.Checks)
	}
	sections = append(sections, checks)
	brief := decisioncontext.Section{Label: "Manager delivery brief", Source: decisioncontext.Source{Kind: "delivery-brief", ID: BriefDocument(p.Report.Review)},
		Required: true, Availability: decisioncontext.Empty, Detail: "No brief is recorded for this exact review; a recommendation is not owner authorization."}
	if p.Brief != nil {
		switch p.Brief.State {
		case BriefRecorded:
			d := latest(BriefDocument(p.Report.Review))
			brief = pinned(brief.Label, "delivery-brief", d.ID, d.Revision)
			var b Brief
			if brief.Availability == decisioncontext.Available {
				if err := json.Unmarshal([]byte(brief.Content), &b); err != nil {
					brief.Availability, brief.Detail = decisioncontext.Unreadable, err.Error()
				} else if b.Review != p.Report.Review || b.ReviewRevision != p.ReviewRevision || b.Commit != p.Report.Commit {
					brief.Availability, brief.Detail = decisioncontext.Stale, "The brief is not for this exact review and commit."
				}
			}
		case BriefWaiting:
			brief.Availability, brief.Detail = decisioncontext.Missing, "The manager delivery brief is still pending."
		}
	}
	sections = append(sections, brief)
	push, found, err := PushOfCommit(repository, stream, p.Report.Commit)
	if err != nil {
		return nil, err
	}
	pushEvidence := decisioncontext.Section{Label: "Reviewed and signed pushed commits", Source: decisioncontext.Source{Kind: "publication", ID: PublicationDocument},
		Required: true, Availability: decisioncontext.Empty, Detail: "No completed automatic push is recorded for this reviewed commit."}
	if found {
		pushEvidence.Availability, pushEvidence.Detail = decisioncontext.Missing, "A completed push was observed but its record is absent from the collected snapshot; collect current publication evidence."
		for _, d := range docs {
			if d.ID != PublicationDocument {
				continue
			}
			var publication DeliveryPublication
			if err := json.Unmarshal([]byte(d.Content), &publication); err != nil {
				return nil, err
			}
			if publication.Operation == push.Operation && publication.Commit == push.Commit && publication.Status == PublicationOpened {
				pushEvidence = pinned(pushEvidence.Label, "publication", d.ID, d.Revision)
			}
		}
		if checks.Availability == decisioncontext.Available {
			var run FinalCheckRun
			if err := json.Unmarshal([]byte(checks.Content), &run); err != nil {
				return nil, err
			}
			if run.PushedCommit != "" && run.PushedCommit != push.Commit || run.Push != 0 && run.Push != push.Number {
				for i := range sections {
					if sections[i].Label == checks.Label {
						sections[i].Availability, sections[i].Detail = decisioncontext.Stale, "The check run names a different signed commit or push."
					}
				}
			}
		}
	}
	sections = append(sections, pushEvidence)
	proposal, err := s.publicationProposal(repository, stream, p)
	if err != nil {
		return nil, err
	}
	return append(sections, proposal), nil
}

func (s *Controller) publicationProposal(repository *trace.Repository, stream config.WorkstreamID, p DeliveryPresentation) (decisioncontext.Section, error) {
	references, err := s.PendingMergeOrderReferences(repository, stream)
	if err != nil {
		return decisioncontext.Section{}, err
	}
	wait, err := s.EdgePublicationWait(repository, stream)
	if err != nil {
		return decisioncontext.Section{}, err
	}
	reference, waiting, err := s.UnresolvedMergeOrderEdge(repository, stream)
	if err != nil {
		return decisioncontext.Section{}, err
	}
	cfg := s.About(repository)
	body, err := json.Marshal(struct {
		Review               int
		ReviewRevision       int
		Commit               string
		DraftHash            string
		Title                string
		Description          string
		Style                string
		Messages             []workspace.DeliveryMessage
		Maintenance          bool
		DraftPullRequest     bool
		Delivery             string
		PushRepository       string
		Upstream             string
		BaseBranch           string
		ReviewedBase         *seal.Base
		MergeOrderReferences []string
		PublicationWait      string
		MergeOrderWaiting    bool
		MergeOrderReference  string
	}{p.Report.Review, p.ReviewRevision, p.Report.Commit, p.DraftHash, p.Title, p.Draft, p.Style, p.Messages, p.Maintenance, p.DraftPullRequest,
		cfg.Project.Delivery, cfg.Project.PushRepository(), cfg.Project.Upstream, cfg.Project.BaseBranch, p.Report.Upstream, references, wait, waiting, reference})
	if err != nil {
		return decisioncontext.Section{}, err
	}
	return decisioncontext.Section{Label: "Exact publication proposal and dependency restrictions",
		Source:   decisioncontext.Source{Kind: "delivery-proposal", ID: DescriptionHash(string(body)), Revision: p.ReviewRevision},
		Required: true, Availability: decisioncontext.Available, Content: string(body),
		Detail: "Derived from the presented draft and current configured destination and dependency readers. Title, description, style and messages are supplied in full. Approval does not waive merge order, publication waits or owner controls."}, nil
}

func (s *Controller) routeProposalCurrent(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, judgment string) error {
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return err
	}
	var doc trace.Document
	for _, d := range docs {
		if d.ID == judgment && d.Revision > doc.Revision {
			doc = d
		}
	}
	if doc.Revision == 0 {
		return nil
	}
	var record jev.Record
	if err := json.Unmarshal([]byte(doc.Content), &record); err != nil {
		return err
	}
	if record.Version < 2 {
		return nil
	}
	p, api := s.PresentDelivery(ctx, repository.Project(), stream, repository)
	if api != nil {
		return fmt.Errorf("cannot validate the judged publication proposal: %s", api.Message)
	}
	proposal, err := s.publicationProposal(repository, stream, p)
	if err != nil {
		return err
	}
	for _, source := range record.Sources {
		if source.Kind == proposal.Source.Kind && source.ID == proposal.Source.ID && source.Revision == proposal.Source.Revision {
			return nil
		}
	}
	return fmt.Errorf("the final review or publication proposal changed since judgment; the delivery requires owner handling")
}
