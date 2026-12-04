package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestSuppressedFinalReaderSettlesWithoutAReport(t *testing.T) {
	t.Parallel()
	cfg, repo := deliveryTrace(t)
	ctx := context.Background()
	at := fixturekit.DemoStart
	agent := committeeAgent(1)
	header := trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: agent, Revision: 1, Project: repo.Project(), Workstream: stream, At: at, Actor: FinalReviewActor, Cause: "requested-review"}
	fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: header, Role: committeeRole, ThreadID: agent}))
	header.Schema, header.ID = "osmia.trace.turn-request", "request_final-1"
	req := trace.TurnRequest{Header: header, AgentID: agent, ThreadID: agent, TurnID: FinalTurnID(1, agent, 1), Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "fake"}, Prompt: "read current candidate"}
	_, err := repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	_, err = repo.SettleTurnAdmission(ctx, stream, agent, req.TurnID, "", admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "candidate superseded"}, at)
	fixturekit.Must(t, err)
	reviewer := &FinalReviewer{Repository: repo, S: New(Dependencies{
		EnsureCommittee: func(context.Context, *trace.Repository, config.WorkstreamID, int) error { return nil },
		TrackTurn:       func(config.WorkstreamID, context.CancelFunc) func() { return func() {} },
		Now:             func() time.Time { return at },
	})}
	in := FinalReviewInput{Review: 1, Commit: "candidate", Seal: 1, Spec: 1, Plan: 1, Charter: 1}
	result, err := reviewer.Read(ctx, cfg, stream, in, FinalReport{Review: 1}, FinalCheckRun{})
	fixturekit.Must(t, err)
	if result.Outcome != admission.SuppressedOutcome {
		t.Fatalf("suppression became a report: %+v", result)
	}
	_, event := FinalReviewIDs(1)
	body, err := json.Marshal(in)
	fixturekit.Must(t, err)
	op := coreadapter.Operation{ID: trace.OperationID(repo.Project(), stream, event), Boundary: coreadapter.RunnerBoundary, Action: FinalReviewAction, Input: body}
	observed, err := reviewer.Inspect(ctx, op)
	fixturekit.Must(t, err)
	if observed.State != coreadapter.EffectCompleted || observed.Result == nil || observed.Result.Outcome != admission.SuppressedOutcome {
		t.Fatalf("suppressed reader remained live: %+v", observed)
	}
	docs, err := trace.Read[trace.Document](repo, stream)
	fixturekit.Must(t, err)
	for _, d := range docs {
		if d.ID == FinalReportDocument {
			t.Fatalf("suppression created a final report: %+v", d)
		}
	}
}
