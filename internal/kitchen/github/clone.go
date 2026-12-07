package github

import (
	"context"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// CloneSuggestions finds PRs of an inspected clone branch and marks the evidence's limits.
// Callers upload these ordinary facts through the existing execution observation transport.
func (o Observer) CloneSuggestions(ctx context.Context, selection state.ProjectSelection, headRepository, branch, head string) ([]state.PullRequestFact, error) {
	repo := repository(selection.Repository)
	headRepo := repository(headRepository)
	if repo == "" || headRepo == "" || branch == "" || head == "" {
		return nil, ErrValidation
	}
	if o.GitHub == nil {
		return nil, ErrUnavailable
	}
	if o.Acquire != nil {
		release, admitted := o.Acquire(selection.Project)
		if !admitted {
			return nil, ErrUnavailable
		}
		defer release()
	}
	found, err := o.GitHub.Find(ctx, repo, headRepo, branch)
	if err != nil {
		return nil, err
	}
	out := []state.PullRequestFact{}
	for _, p := range found {
		if p.Head != branch || repository(p.HeadRepository) != headRepo {
			continue
		}
		uncertainty := "Clone branch matches; owner confirmation required"
		if p.HeadCommit != head {
			uncertainty = "Clone and remote heads differ; ownership unverified"
		}
		out = append(out, state.PullRequestFact{Project: selection.Project, Repository: repo, Number: p.Number, Branch: p.Head, Head: p.HeadCommit, State: p.State, ObservedAt: o.now(), Uncertainty: uncertainty, Association: state.Provenance{Source: "clone branch inspection", Revision: head, Artifact: headRepo + ":" + branch, ObservedAt: o.now()}})
	}
	return out, nil
}
