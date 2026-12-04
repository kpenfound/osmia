package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestLegacyOwnerContinuationResolvesOriginalRequestAndRetiresWithConversation(t *testing.T) {
	t.Parallel()
	_, _, repo := activityFixture(t)
	ctx := context.Background()
	at, stream := fixturekit.DemoStart, fixturekit.Stream
	fixturekit.Must(t, repo.CreateWorkstream(ctx, stream, at, ownerActor))
	_, err := repo.EnsureManager(ctx, stream, at, ownerActor)
	fixturekit.Must(t, err)
	root := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_owner-root", Revision: 1, Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "owner-message"}, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "owner-root", Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, Prompt: "perform my request"}
	_, err = repo.EnqueueTurn(ctx, root)
	fixturekit.Must(t, err)
	q, err := repo.ClaimTurn(ctx, stream, trace.Manager, "claim", t.TempDir(), at)
	fixturekit.Must(t, err)
	header := root.Header
	header.Schema, header.ID, header.Actor = "osmia.trace.turn-response", "response_owner-root", recoveryActor
	response := trace.TurnResponse{Header: header, AgentID: root.AgentID, ThreadID: root.ThreadID, TurnID: root.TurnID, RequestID: root.ID, RequestRevision: 1, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "captured-owner"}, StartedAt: at, SessionDirectory: q.Claim.SessionDirectory, Cancelled: true}}
	fixturekit.Must(t, repo.CaptureTurn(ctx, "claim", response))
	s := &Service{}
	captured := root
	captured.TurnID, captured.ID, captured.Cause = "manager-recover-captured", "request_manager-recover-captured", response.ID
	_, err = s.enqueueContinuation(ctx, repo, captured)
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
		t.Fatalf("captured parent was retried before reconciliation: %v", err)
	}
	fixturekit.Must(t, repo.CompleteTurn(ctx, stream, trace.Manager, root.TurnID, "claim", at))
	next := root
	next.TurnID, next.ID, next.Cause = "manager-recover-1", "request_manager-recover-1", response.ID
	_, err = s.enqueueContinuation(ctx, repo, next)
	fixturekit.Must(t, err)
	observed, handled := s.assessLegacyConversation(ctx, repo, next)
	if !handled || observed.Disposition != admission.Actionable || len(observed.Evidence) != 2 || observed.Evidence[0].Ref != root.ID {
		t.Fatalf("continuation lost original owner task: %+v", observed)
	}
	fixturekit.Must(t, repo.BeginFreshManager(ctx, stream))
	observed, handled = s.assessLegacyConversation(ctx, repo, next)
	if !handled || observed.Disposition != admission.Obsolete {
		t.Fatalf("retired conversation still authorized legacy recovery: %+v", observed)
	}
	proposed := next
	proposed.TurnID, proposed.ID = "manager-recover-retired", "request_manager-recover-retired"
	_, err = s.enqueueContinuation(ctx, repo, proposed)
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
		t.Fatalf("retired conversation enqueued legacy recovery: %v", err)
	}
	thread, err := repo.Thread(stream, trace.Manager)
	fixturekit.Must(t, err)
	if len(thread.Turns) != 2 {
		t.Fatalf("obsolete recovery added a request: %+v", thread)
	}
}
