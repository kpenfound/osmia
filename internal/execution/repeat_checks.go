package execution

import (
	"slices"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

func sameCheckSelection(a, b UnitCheckRun) bool {
	if a.Selection == nil || b.Selection == nil {
		return a.Selection == nil && b.Selection == nil
	}
	return a.Selection.Mode == b.Selection.Mode && slices.Equal(a.Selection.Links, b.Selection.Links)
}

func mayRepeatPassingChecks(run UnitCheckRun, history []UnitCheckRun) bool {
	if run.Status != ChecksPassed {
		return true
	}
	if len(run.Flaky) == 0 {
		return false
	}
	for _, prior := range history {
		if prior.Unit == run.Unit && prior.Run < run.Run && prior.Status == ChecksPassed && prior.Candidate == run.Candidate && prior.Base == run.Base && prior.DiffSHA256 == run.DiffSHA256 && sameCheckSelection(prior, run) {
			return false
		}
	}
	return true
}

func latestCandidateChecks(repo *trace.Repository, stream config.WorkstreamID, unit string, identity UnitReviewIdentity) (UnitCheckRun, []UnitCheckRun, error) {
	runs, err := CheckRuns(repo, stream)
	if err != nil {
		return UnitCheckRun{}, nil, err
	}
	var latest UnitCheckRun
	for _, run := range runs {
		if run.Unit == unit && run.Matches(identity) && run.Run > latest.Run {
			latest = run
		}
	}
	return latest, runs, nil
}
