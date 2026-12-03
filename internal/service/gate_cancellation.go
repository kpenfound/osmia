package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/trace"
)

const (
	cancelApproveClose = "approve-close"
	cancelApproveDraft = "approve-draft"
	cancelReject       = "reject"
)

func (s *Service) cancellationGates(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) ([]intake.Gate, error) {
	changes, err := readChanges(repository, stream)
	if err != nil {
		return nil, err
	}
	var out []intake.Gate
	for _, c := range changes {
		if c.Request.Kind != "cancel" || c.State != "presented" || c.Decision != nil || c.Host != stream {
			continue
		}
		out = append(out, s.cancellationGate(repository, stream, c, changePresentedAt(repository, stream, c)))
	}
	return out, nil
}

func changePresentedAt(repository *trace.Repository, stream config.WorkstreamID, c lifecycle.WorkgroupChange) time.Time {
	docs, err := trace.DocumentsByID(repository, stream, workgroupChangeDocument(c.ID))
	if err != nil {
		return time.Time{}
	}
	var at time.Time
	for _, d := range docs {
		if d.ID == workgroupChangeDocument(c.ID) && d.Revision == c.Revision {
			at = d.At
		}
	}
	return at
}

func (s *Service) cancellationGate(repository *trace.Repository, stream config.WorkstreamID, c lifecycle.WorkgroupChange, reached time.Time) intake.Gate {
	project := repository.Project()
	scope := "the whole workgroup"
	if c.Request.Scope == "workstream" {
		scope = "member workstream " + string(c.Request.Workstream)
	}
	g := intake.Gate{Kind: jev.KindCancellation, Project: project, Stream: stream, Key: jev.CancellationKey(c.ID, c.Revision),
		Label: fmt.Sprintf("the cancellation %s of workgroup %s", c.ID, c.Workgroup), Cause: workgroupChangeDocument(c.ID), Reached: reached,
		Options: []jev.DecisionOption{
			{Name: cancelApproveClose, Description: "Approve the cancellation and close its open pull requests. Merged work stays as it is."},
			{Name: cancelApproveDraft, Description: "Approve the cancellation and leave its open pull requests as drafts. Merged work stays as it is."},
			{Name: cancelReject, Description: "Reject the cancellation: the work continues as approved."}}}
	g.State = func(ctx context.Context) (string, []jev.Source, error) {
		changes, err := readChanges(repository, stream)
		if err != nil {
			return "", nil, err
		}
		current := slices.IndexFunc(changes, func(now lifecycle.WorkgroupChange) bool {
			return now.ID == c.ID && now.Revision == c.Revision && now.State == "presented" && now.Decision == nil
		})
		section := decisioncontext.Section{Label: "Presented cancellation and complete workgroup impact", Source: decisioncontext.Source{Kind: "workgroup-change", ID: workgroupChangeDocument(c.ID), Revision: c.Revision}, Required: true, Availability: decisioncontext.Stale, Detail: "Recover the current presented cancellation revision before deciding."}
		var sections []decisioncontext.Section
		if current >= 0 {
			now := changes[current]
			body, err := json.Marshal(struct {
				Request lifecycle.ChangeRequest
				Summary string
				Members []amendment.Member
				Impact  amendment.Impact
				Retired []config.WorkstreamID
			}{now.Request, now.Summary(), now.Members, now.Impact, now.Retired})
			if err != nil {
				return "", nil, err
			}
			section.Availability, section.Content = decisioncontext.Available, string(body)
			section.Detail = "Projection of the exact presented revision: request, full summary, all member states, pull requests, unit actions and retired members. Amendment drafts/debate are inapplicable to cancellation. Merged work remains merged."
			if len(now.Members) == 0 || len(now.Impact.Streams) != len(now.Members) {
				section.Availability, section.Detail = decisioncontext.Missing, "Cancellation requires complete member and impact rows; recover the presented impact analysis."
			}
			for _, member := range now.Members {
				if !slices.ContainsFunc(now.Impact.Streams, func(row amendment.StreamImpact) bool { return row.Workstream == member.Workstream }) {
					section.Availability, section.Detail = decisioncontext.Missing, "Cancellation impact omits member "+string(member.Workstream)
				}
				if member.Retired {
					continue
				}
				governing, err := s.intake().GoverningEvidence(ctx, repository, member.Workstream, false)
				if err != nil {
					return "", nil, err
				}
				for i := range governing {
					governing[i].Label = string(member.Workstream) + ": " + governing[i].Label
				}
				sections = append(sections, governing...)
			}
		}
		sections = append(sections, section)
		return s.composeEscalation(repository, g, fmt.Sprintf("Decide the presented cancellation of %s and disposition of its open pull requests from the full affected workgroup impact. Approve-close closes open pull requests; approve-draft leaves them as drafts; reject continues approved work. Merged work stays merged and archived members receive no effect.", scope), sections)
	}
	g.Apply = func(ctx context.Context, res jev.Result) *APIError {
		d := lifecycle.ChangeDecision{Revision: c.Revision, DecidedBy: trace.DecidedByJev, Judgment: res.Judgment}
		switch res.Pick {
		case cancelApproveClose:
			d.Decision, d.PullRequests = "approve", "close"
		case cancelApproveDraft:
			d.Decision, d.PullRequests = "approve", "draft"
		case cancelReject:
			d.Decision = "reject"
		default:
			return &APIError{Code: Conflict, Message: fmt.Sprintf("%q is not a decision on a cancellation", res.Pick)}
		}
		_, api := s.lifecycle().DecideChange(ctx, string(stream), c.ID, d)
		return api
	}
	g.Decision = func() (intake.GateDecision, error) {
		changes, err := readChanges(repository, stream)
		if err != nil {
			return intake.GateDecision{}, err
		}
		for _, now := range changes {
			if now.ID == c.ID && now.Decision != nil {
				return intake.GateDecision{Recorded: true, ByJev: now.Decision.DecidedBy == trace.DecidedByJev}, nil
			}
		}
		return intake.GateDecision{}, nil
	}
	return g
}
