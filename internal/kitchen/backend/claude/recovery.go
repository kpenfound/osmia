package claude

import (
	"context"
	"strconv"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
)

// Recover matches retained input and native output using the ordinary acknowledgement parser.
// Recovered cumulative costs disclose unavailable deltas when the prior baseline cannot be established.
func (b *Backend) Recover(ctx context.Context, record kr.Record, observer kr.Observer) (kr.Submission, kr.Phase, error) {
	process := kr.AttemptProcess(record)
	result := kr.Submission{Acceptance: kr.Unknown, Evidence: "Retained native acknowledgement is unavailable; owner inspection required", NativeSession: record.NativeSession, Process: process}
	if process == nil {
		return result, kr.Uncertain, nil
	}
	inputFile, err := localstate.Open(b.Directory, "claude-output:"+process.Stdout)
	if err != nil {
		return result, kr.Uncertain, err
	}
	var in invocation
	err = inputFile.Load(&in)
	inputFile.Close()
	if err != nil {
		return result, kr.Uncertain, err
	}
	if in.Input.UUID == "" || in.Input.Session == "" || in.Directory != record.Workspace.Directory || (record.NativeSession != "" && in.Input.Session != record.NativeSession) {
		return result, kr.Uncertain, nil
	}
	costFile, err := localstate.TryOpen(b.Directory, "claude-cost:"+in.Input.Session)
	if err != nil {
		return record.Attempt.Submission, record.Phase, nil
	}
	defer costFile.Close()
	ready := make(chan response, 1)
	s := stream{in: in, costFile: costFile, observer: kr.RecoveryObserver(record, observer), ready: ready}
	err = kr.ReadRecoveryOutput(ctx, *process, func(line []byte, n int) error { return s.consume(line, "line-"+strconv.Itoa(n)) })
	if err != nil {
		return result, kr.Uncertain, err
	}
	if !s.accepted {
		return result, kr.Uncertain, nil
	}
	result = kr.Submission{Acceptance: kr.Accepted, Evidence: "Retained native output acknowledges the exact intended user message", NativeSession: in.Input.Session, Process: process}
	if s.ended {
		return result, kr.Quiet, nil
	}
	if kr.Inspect(*process) == kr.Owned {
		return result, kr.Running, nil
	}
	return result, kr.Uncertain, nil
}
