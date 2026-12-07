package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/gitdiff"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/kb"
	"github.com/kpenfound/osmia/internal/trace"
)

// The options of Jev's delivery-route decision. They are the routes a delivery
// approval takes.
const (
	RouteLand        = DeliveryRouteLand
	RoutePullRequest = "pull-request"
)

func deliveryRouteKey(stream config.WorkstreamID, push Push) string {
	return jev.DeliveryRouteKey(stream, push.Review, push.Commit)
}

func routeLabel(route string) string {
	if route == RouteLand {
		return "landing it on the base branch"
	}
	return "marking the pull request ready for review"
}

func (s *Controller) deliveryRouteReason(ctx context.Context, repository *trace.Repository, cfg *config.Config, stream config.WorkstreamID) (landingPush, string, error) {
	if cfg.HasProject() && cfg.Project.Lands() && !strings.EqualFold(cfg.Project.PushRepository(), cfg.Project.Upstream) {
		return landingPush{}, fmt.Sprintf("the project delivers through %s, not its upstream %s", cfg.Project.PushRepository(), cfg.Project.Upstream), nil
	}
	return s.landingTarget(ctx, repository, cfg, stream, false, true)
}

// DeliveryRouteGate returns the gate of the workstream's delivery, whose
// decision is how it is delivered: landed on the base branch, or as its draft
// pull request. It is nil unless the workstream is assembled with a current
// push, and, while Jev has not answered, unless the delivery is clean, so that
// Jev is asked only about a delivery nothing holds back. A result recorded for
// the occurrence stays a gate even when the delivery stopped being clean: a
// binding pick is applied, or refused by the service and handed to the owner,
// and the card shows Jev's result.
func (s *Controller) DeliveryRouteGate(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID) (*intake.Gate, error) {
	if compared, err := intake.ComparedWorkstream(repository, stream); err != nil || compared {
		return nil, err
	}
	cfg := s.About(repository)
	if !cfg.HasProject() || cfg.Project.ID != repository.Project() || !cfg.Project.Lands() {
		return nil, nil
	}
	feature, err := repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return nil, err
	}
	if feature.Value != AssembledState {
		return nil, nil
	}
	push, found, err := CurrentPush(repository, stream)
	if err != nil || !found {
		return nil, err
	}
	if _, retrying, err := PendingLandingRoute(repository, stream); err != nil || retrying {
		return nil, err
	}
	key := deliveryRouteKey(stream, push)
	recorded, err := jev.Recorded(repository, stream, jev.KindDeliveryRoute, key)
	if err != nil {
		return nil, err
	}
	if recorded.Status == jev.None {
		if _, reason, err := s.deliveryRouteReason(ctx, repository, cfg, stream); err != nil || reason != "" {
			return nil, err
		}
	}
	review, decision, approval, err := DeliveryDocuments(repository, stream)
	if err != nil {
		return nil, err
	}
	if approval != nil && approval.DecidedBy == trace.DecidedByJev {
		if refused, err := PublicationRefused(repository, stream, decision.Revision); err != nil {
			return nil, err
		} else if refused {
			return nil, nil
		}
	}
	reached := push.At
	if review.At.After(reached) {
		reached = review.At
	}
	project := repository.Project()
	g := &intake.Gate{Kind: jev.KindDeliveryRoute, Project: project, Stream: stream, Key: key,
		Label: fmt.Sprintf("the delivery of final review %d at %s of workstream %s", push.Review, push.Commit, stream), Cause: FinalReportDocument, Reached: reached,
		Options: []jev.DecisionOption{
			{Name: RouteLand, Description: "Land the workstream: the service fast-forwards the project's base branch to the signed commit checks passed on. No pull request is merged."},
			{Name: RoutePullRequest, Description: "Deliver the workstream as its draft pull request: the service marks it ready for review and the owner or the project merges it."}}}
	g.State = func(ctx context.Context) (string, []jev.Source, error) {
		target, reason, err := s.deliveryRouteReason(ctx, repository, cfg, stream)
		if err != nil {
			return "", nil, err
		}
		if reason != "" {
			return "", nil, errors.New("the delivery is no longer clean: " + reason)
		}
		if target.push.Number != push.Number || target.push.Commit != push.Commit || target.push.Reviewed != push.Reviewed {
			return "", nil, fmt.Errorf("%w: the current push changed since gate collection", decisioncontext.ErrIncomplete)
		}
		return s.deliveryRouteState(ctx, repository, cfg, stream, push, target.report, review, g.Options)
	}
	g.Apply = func(ctx context.Context, res jev.Result) *APIError {
		return s.applyDeliveryRoute(ctx, repository, stream, key, res)
	}
	g.Decision = func() (intake.GateDecision, error) {
		return s.deliveryRouteDecision(repository, stream, push)
	}
	return g, nil
}

func (s *Controller) deliveryRouteDecision(repository *trace.Repository, stream config.WorkstreamID, push Push) (intake.GateDecision, error) {
	feature, err := repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return intake.GateDecision{}, err
	}
	if route, retrying, err := PendingLandingRoute(repository, stream); err != nil {
		return intake.GateDecision{}, err
	} else if retrying {
		return intake.GateDecision{Recorded: true, ByJev: route.Decider.By == trace.DecidedByJev}, nil
	}
	l := &Lander{Repository: repository}
	_, input, outcome, landing, err := l.latest(stream)
	if err != nil {
		return intake.GateDecision{}, err
	}
	landedPush := landing && input.Push == push.Number
	if landedPush && input.Decider.By == trace.DecidedByJev && outcome != nil && outcome.Outcome == LandOutcomeFailed && feature.Value == AssembledState {
		return intake.GateDecision{}, nil
	}
	if landedPush && (outcome == nil || outcome.Outcome != LandOutcomeFailed) {
		return intake.GateDecision{Recorded: true, ByJev: input.Decider.By == trace.DecidedByJev}, nil
	}
	_, decision, approval, err := DeliveryDocuments(repository, stream)
	if err != nil {
		return intake.GateDecision{}, err
	}
	if approval != nil {
		refused, err := PublicationRefused(repository, stream, decision.Revision)
		if err != nil {
			return intake.GateDecision{}, err
		}
		if !refused || approval.DecidedBy == trace.DecidedByJev {
			return intake.GateDecision{Recorded: true, ByJev: approval.DecidedBy == trace.DecidedByJev}, nil
		}
	}
	if feature.Value != AssembledState {
		return intake.GateDecision{Recorded: true}, nil
	}
	return intake.GateDecision{}, nil
}

func (s *Controller) deliveryRouteState(ctx context.Context, repository *trace.Repository, cfg *config.Config, stream config.WorkstreamID, push Push, report FinalReport, review trace.Document, options []jev.DecisionOption) (string, []jev.Source, error) {
	p, api := s.PresentDelivery(ctx, repository.Project(), stream, repository)
	if api != nil {
		return "", nil, fmt.Errorf("%w: cannot collect the publication proposal: %s", decisioncontext.ErrIncomplete, api.Message)
	}
	if p.Report.Review != push.Review || p.Report.Commit != push.Reviewed || p.ReviewRevision != review.Revision {
		return "", nil, fmt.Errorf("%w: the final review changed since gate collection", decisioncontext.ErrIncomplete)
	}
	sections, err := s.DecisionEvidence(ctx, repository, stream, p)
	if err != nil {
		return "", nil, err
	}
	size, err := s.changeSize(ctx, repository, cfg, stream, push, report)
	if err != nil {
		return "", nil, err
	}
	sections = append(sections, decisioncontext.Section{Label: "Size of the change and the areas it touches",
		Source:   decisioncontext.Source{Kind: "change-size", ID: report.Upstream.Commit + ".." + push.Reviewed},
		Required: true, Availability: decisioncontext.Available, Content: size,
		Detail: "Derived from the diff of the reviewed base and reviewed commit. No code is supplied."})
	planned, err := repository.Planned(stream)
	if err != nil {
		return "", nil, err
	}
	req, _, err := jev.ComposeDecision(s.Current().Jev.Model, jev.DecisionRequest{Kind: jev.KindDeliveryRoute, Options: options}, decisioncontext.Input{
		Purpose:   fmt.Sprintf("Choose the delivery route for final review %d, reviewed commit %s and signed pushed commit %s of workstream %s.", report.Review, push.Reviewed, push.Commit, stream),
		Authority: decisioncontext.DecisionAuthority(planned),
		Criteria: []string{"The existing service gate requires a clean delivery: no blocking findings, passing checks on this push, an upstream base and no unresolved publication or merge-order dependency. It rechecks eligibility when applying the pick.",
			"Land only when the review, governing constraints and size of the change support direct delivery without a person's review. Choose pull-request when a person should review first; defer on substantive uncertainty.",
			"The supplied proposal is the exact title, description, style and messages for publication or fallback to the pull request. Neither route waives owner controls or publication restrictions."},
		Sections: sections,
	})
	return req.State, req.Sources, err
}

func routeChecks(c *DeliveryChecks) string {
	if c == nil {
		return "No check result is recorded."
	}
	out := c.Summary + "."
	if c.Commit != "" {
		out += " Commit " + c.Commit + "."
	}
	return out
}

func (s *Controller) changeSize(ctx context.Context, repository *trace.Repository, cfg *config.Config, stream config.WorkstreamID, push Push, report FinalReport) (string, error) {
	if report.Upstream == nil || report.Upstream.Commit == "" {
		return "", errors.New("final review records no base the change is measured from")
	}
	g, err := featureWorkspaces(cfg, repository).Of(stream)
	if err != nil {
		return "", err
	}
	diff, err := g.Diff(ctx, report.Upstream.Commit, push.Reviewed)
	if err != nil {
		return "", fmt.Errorf("cannot measure the change: %w", err)
	}
	files := gitdiff.Parse(diff)
	added, removed := 0, 0
	paths := make([]string, 0, len(files))
	for _, f := range files {
		added += f.Added
		removed += f.Removed
		paths = append(paths, f.Path)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d files changed, %d lines added and %d removed.\n", len(files), added, removed)
	entities, err := kb.Load(repository)
	if err != nil {
		return "", fmt.Errorf("cannot read the entity map for change size: %w", err)
	}
	if len(entities.Entities) == 0 {
		b.WriteString("The project's entity map names no areas for the change.\n")
		return b.String(), nil
	}
	located := entities.ResolvePaths(paths)
	counts := map[string]int{}
	for _, m := range located.Matches {
		for _, id := range m.Entities {
			counts[id]++
		}
	}
	names := make([]string, 0, len(counts))
	for id := range counts {
		names = append(names, id)
	}
	slices.Sort(names)

	for _, id := range names {
		fmt.Fprintf(&b, "- %s: %d files\n", id, counts[id])
	}
	if n := len(located.Unresolved); n > 0 {
		fmt.Fprintf(&b, "%d files belong to no entity.\n", n)
	}
	return b.String(), nil
}

func (s *Controller) applyDeliveryRoute(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, key string, res jev.Result) *APIError {
	decider := LandDecider{By: trace.DecidedByJev, Judgment: res.Judgment}
	cfg := s.About(repository)
	switch res.Pick {
	case RouteLand, RoutePullRequest:
	default:
		return &APIError{Code: Conflict, Message: fmt.Sprintf("%q is not a delivery route", res.Pick)}
	}
	if !cfg.HasProject() || cfg.Project.ID != repository.Project() || !cfg.Project.Lands() {
		return &APIError{Code: Conflict, Message: "the project does not land, so Jev has no delivery route to choose"}
	}
	feature, err := repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return &APIError{Code: Internal, Message: "cannot read feature state"}
	}
	if feature.Value != AssembledState {
		return &APIError{Code: Conflict, Message: fmt.Sprintf("the workstream is %s, not assembled", featureState(feature.Value))}
	}
	push, found, err := CurrentPush(repository, stream)
	if err != nil {
		return &APIError{Code: Internal, Message: "cannot read pushes"}
	}
	if !found || deliveryRouteKey(stream, push) != key {
		if started, err := landingDecidedBy(repository, stream, decider); err != nil {
			return &APIError{Code: Internal, Message: "cannot read landing records"}
		} else if started {
			return nil
		}
		return &APIError{Code: Conflict, Message: "the delivery this decision was made for is no longer the workstream's current delivery"}
	}
	l := &Lander{Repository: repository}
	if _, input, outcome, landing, err := l.latest(stream); err != nil {
		return &APIError{Code: Internal, Message: "cannot read landing records"}
	} else if landing && input.Push == push.Number && input.Decider == decider {
		if outcome != nil && outcome.Outcome == LandOutcomeFailed {
			return &APIError{Code: Conflict, Message: outcome.Evidence}
		}
		if res.Pick == RouteLand {
			return s.applyLand(ctx, repository, stream, decider)
		}
		return nil
	}
	if err := s.routeProposalCurrent(ctx, repository, stream, res.Judgment); err != nil {
		return &APIError{Code: Conflict, Message: err.Error()}
	}
	if res.Pick == RouteLand {
		return s.applyLand(ctx, repository, stream, decider)
	}
	return s.applyPullRequest(ctx, repository, cfg, stream, decider)
}

func landingDecidedBy(repository *trace.Repository, stream config.WorkstreamID, decider LandDecider) (bool, error) {
	records, err := repository.Operations(stream)
	if err != nil {
		return false, err
	}
	for _, r := range records {
		if in, err := DecodeLand(r.Operation); err == nil && in.Decider == decider {
			return true, nil
		}
	}
	return false, nil
}

func (s *Controller) applyLand(ctx context.Context, repository *trace.Repository, stream config.WorkstreamID, decider LandDecider) *APIError {
	result, err := s.LandWorkstream(ctx, repository, stream, LandRequest{Decider: decider})
	if err != nil {
		return &APIError{Code: Internal, Message: "cannot land the workstream: " + err.Error()}
	}
	switch result.Outcome {
	case LandingRefusedBeforePush:
		return &APIError{Code: Conflict, Message: result.Reason}
	}
	return nil
}

func (s *Controller) applyPullRequest(ctx context.Context, repository *trace.Repository, cfg *config.Config, stream config.WorkstreamID, decider LandDecider) *APIError {
	target, reason, err := s.deliveryRouteReason(ctx, repository, cfg, stream)
	if err != nil {
		return &APIError{Code: Internal, Message: "cannot validate the delivery"}
	}
	if reason != "" {
		return &APIError{Code: Conflict, Message: reason}
	}
	if inFlight, err := LandingInFlight(repository, stream); err != nil {
		return &APIError{Code: Internal, Message: "cannot read landing records"}
	} else if inFlight {
		return &APIError{Code: Conflict, Message: "a landing of the workstream is under way; it delivers the workstream, or says why it did not, before the pull request is marked ready"}
	}
	if _, _, err := s.recordDecidedApproval(ctx, repository, cfg, stream, target.report, decider, "Jev chose to deliver the workstream as its pull request"); err != nil {
		if errors.Is(err, trace.ErrConflict) {
			return &APIError{Code: Conflict, Message: "delivery decision changed; read the current presentation"}
		}
		return &APIError{Code: Internal, Message: "cannot record the approval to mark the pull request ready"}
	}
	return nil
}

func recommendedRoute(repository *trace.Repository, stream config.WorkstreamID, push Push) (string, error) {
	res, err := jev.Recorded(repository, stream, jev.KindDeliveryRoute, deliveryRouteKey(stream, push))
	if err != nil {
		return "", err
	}
	switch {
	case res.Status == jev.Nonbinding && res.Pick != "", res.Status == jev.Binding && res.Refused != "":
		return res.Pick, nil
	}
	return "", nil
}
