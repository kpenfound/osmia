package codex

import (
	"context"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
)

// Recover reads the retained invocation's output with the ordinary CLI parser.
// It never launches another process, changes native identity or treats process absence as turn completion.
func (b *Backend) Recover(ctx context.Context, record kr.Record, observer kr.Observer) (kr.Submission, kr.Phase, error) {
	process := kr.AttemptProcess(record)
	if process == nil {
		return kr.Submission{Acceptance: kr.Unknown, Evidence: "No attributable CLI output; owner inspection required"}, kr.Uncertain, nil
	}
	lock, err := localstate.TryOpen(b.OutputDirectory, "codex-observe:"+process.Stdout)
	if err != nil {
		return record.Attempt.Submission, record.Phase, nil
	}
	defer lock.Close()
	s := stream{expected: record.NativeSession, observer: kr.RecoveryObserver(record, observer), seen: map[string]bool{}}
	result := kr.Submission{Acceptance: kr.Unknown, Evidence: "Retained CLI output does not prove submission", Process: process, NativeSession: record.NativeSession}
	err = kr.ReadRecoveryOutput(ctx, *process, func(line []byte, _ int) error { return s.consume(line) })
	if err != nil {
		return result, kr.Uncertain, err
	}
	if !s.started {
		return result, kr.Uncertain, nil
	}
	result.Acceptance, result.Evidence, result.NativeSession = kr.Accepted, "Retained CLI output proves turn start in the intended native thread", s.session
	if s.ended {
		return result, kr.Quiet, nil
	}
	if kr.Inspect(*process) == kr.Owned {
		return result, kr.Running, nil
	}
	return result, kr.Uncertain, nil
}
