package service

import (
	"context"
	"fmt"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/trace"
)

func (s *Service) deliveryGate(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, e InboxEntry) (*intake.Gate, error) {
	if compared, err := intake.ComparedWorkstream(repository, stream); err != nil || compared {
		return nil, err
	}
	review, _ := e.Answer.Body["review"].(int)
	revision, _ := e.Answer.Body["review_revision"].(int)
	commit, _ := e.Answer.Body["commit"].(string)
	draft, _ := e.Answer.Body["draft_hash"].(string)
	accept, _ := e.Answer.Body["accept_blocking"].(bool)
	if review == 0 || revision == 0 || commit == "" || draft == "" {
		return nil, nil
	}
	p, api := s.delivery().PresentDelivery(ctx, repository.Project(), stream, repository)
	if api != nil {
		if api.Code == Conflict {
			return nil, nil
		}
		return nil, fmt.Errorf("%s", api.Message)
	}
	if p.Approval != nil || p.Report.Review != review || p.ReviewRevision != revision || p.Report.Commit != commit || p.DraftHash != draft {
		return nil, nil
	}
	label := "Mark ready for review"
	switch {
	case p.Maintenance:
		label = "Update pull request"
	case accept:
		label = "Accept findings and mark ready for review"
	}
	effect := ": publish exactly the presented title, description, style and messages and mark the pull request ready for review."
	if p.DraftPullRequest {
		label = "Approve delivery as a draft"
		if accept {
			label = "Accept findings and approve delivery as a draft"
		}
		effect = ": publish exactly the presented title, description, style and messages; keep the pull request a draft until its merge-order dependencies have merged. Checks, final review and fresh delivery approval are required to mark it ready."
	}
	project := repository.Project()
	g := &intake.Gate{Kind: jev.KindDeliveryApproval, Project: project, Stream: stream, Key: jev.DeliveryKey(review, revision, commit, draft),
		Label: fmt.Sprintf("the delivery of final review %d of workstream %s", review, stream), Cause: delivery.FinalReportDocument, Reached: e.OpenedAt,
		Options: []jev.DecisionOption{{Name: "approve", Description: label + effect}}}
	g.State = func(ctx context.Context) (string, []jev.Source, error) {
		current, api := s.delivery().PresentDelivery(ctx, project, stream, repository)
		if api != nil {
			return "", nil, fmt.Errorf("%w: cannot collect delivery evidence: %s", decisioncontext.ErrIncomplete, api.Message)
		}
		if current.Report.Review != review || current.ReviewRevision != revision || current.Report.Commit != commit || current.DraftHash != draft {
			return "", nil, fmt.Errorf("%w: the final review or publication proposal changed; read the current presentation", decisioncontext.ErrIncomplete)
		}
		sections, err := s.delivery().DecisionEvidence(ctx, repository, stream, current)
		if err != nil {
			return "", nil, err
		}
		sections = append(sections, decisioncontext.Section{Label: "Offered delivery action", Source: decisioncontext.Source{Kind: "delivery-card", ID: g.Key, Revision: revision},
			Required: true, Availability: decisioncontext.Available, Content: fmt.Sprintf("%s\n%s\nBlocked: %s\nAccept blocking findings: %t", label, e.Question, e.Blocked, accept)})
		planned, err := repository.Planned(stream)
		if err != nil {
			return "", nil, err
		}
		req, _, err := jev.ComposeDecision(s.current().Jev.Model, jev.DecisionRequest{Kind: g.Kind, Options: g.Options}, decisioncontext.Input{
			Purpose:   "Decide whether the exact presented delivery proposal is supported by the recorded intent, review, check evidence and publication controls.",
			Authority: decisioncontext.DecisionAuthority(planned),
			Criteria: []string{"Approve only when the complete proposal is within recorded intent and applicable authority; substantive uncertainty stays with the owner.",
				"Review findings, failed or incomplete checks, before-you-ship instructions and dependency restrictions require explicit consideration. A delivery approval does not waive owner holds or publication safeguards.",
				"Approval accepts the offered action with exactly the supplied title, description, style and messages. Editing, waiting or requesting repairs remains with the owner."},
			Sections: sections,
		})
		return req.State, req.Sources, err
	}
	g.Apply = func(ctx context.Context, res jev.Result) *APIError {
		if res.Pick != "approve" {
			return &APIError{Code: Conflict, Message: fmt.Sprintf("%q is not a delivery decision", res.Pick)}
		}
		_, api := s.delivery().ApproveDeliveryBy(ctx, string(stream), DeliveryDecision{Review: review, ReviewRevision: revision, Commit: commit, DraftHash: draft, AcceptBlocking: accept}, res.Judgment)
		return api
	}
	g.Decision = func() (intake.GateDecision, error) {
		_, _, approval, err := delivery.DeliveryDocuments(repository, stream)
		if err != nil || approval == nil {
			return intake.GateDecision{}, err
		}
		if approval.Review != review || approval.ReviewRevision != revision || approval.Commit != commit || approval.DraftHash != draft {
			return intake.GateDecision{}, nil
		}
		return intake.GateDecision{Recorded: true, ByJev: approval.DecidedBy == trace.DecidedByJev}, nil
	}
	return g, nil
}
