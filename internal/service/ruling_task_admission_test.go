package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestAmendmentRulingWithoutRecordedRequesterDefersWhileOwnerWorkRuns(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "ruling-origin")
	defer func() { repo.Close() }()
	ctx := context.Background()
	at := f.clock.Now()
	_, err := repo.EnsureManager(ctx, stream, at, ownerActor)
	fixturekit.Must(t, err)
	header := trace.Header{Schema: "osmia.trace.amendment", Version: trace.Version, ID: "1", Revision: 1,
		Project: repo.Project(), Workstream: stream, At: at, Actor: trace.Actor{Kind: "agent", ID: trace.Manager}, Cause: "fixture"}
	sealed, sealDoc, found, err := seal.Latest(repo, stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("the workstream has no seal")
	}
	request := trace.Amendment{Header: header, Requester: header.Actor, Role: trace.Manager, Thread: trace.Manager,
		Seal: sealed.Seal, SealRevision: sealDoc.Revision, SpecHash: sealed.SpecHash,
		Turn: "missing-origin", Change: "Amend the spec", Reason: "Owner request", Citations: []string{"spec#1"}}
	fixturekit.Must(t, repo.Append(ctx, request))
	decision := header
	decision.Schema, decision.ID, decision.Actor = "osmia.trace.document", intake.AmendmentDecisionID("1"), ownerActor
	_, err = repo.RecordDocumentsWith(ctx, []trace.Document{{Header: decision, Path: intake.AmendmentDecisionPath("1"), Content: "{}"}},
		trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "rejected",
			Revision: 1, Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "fixture"},
			Subject: intake.AmendmentSubject("1"), To: intake.AmendmentRejected, Reason: "Owner rejected the amendment"}})
	fixturekit.Must(t, err)
	cfg := f.s.about(repo)
	reopen := func() {
		t.Helper()
		fixturekit.Must(t, repo.Close())
		var err error
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
	}
	profile := coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}
	ruling := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_ruling", Revision: 1,
		Project: repo.Project(), Workstream: stream, At: at, Actor: serviceActor, Cause: decision.ID},
		AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: intake.AmendmentRulingTurn("1"), Profile: profile, Prompt: "Receive the ruling"}
	_, err = f.s.enqueueRuling(ctx, repo, ruling)
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown || blocked.Assessment.Explanation != "ruling asking turn is unavailable" {
		t.Fatalf("missing historical requester authorized a ruling: %v", err)
	}
	reopen()
	_, err = f.s.enqueueRuling(ctx, repo, ruling)
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
		t.Fatalf("restart invented historical ruling authority: %v", err)
	}
	owner := ruling
	owner.ID, owner.TurnID, owner.Actor, owner.Cause = "request_later-owner", "later-owner", ownerActor, "owner-message"
	accepted, err := f.s.enqueueOwnerTask(ctx, repo, owner)
	fixturekit.Must(t, err)
	starts := 0
	runner := f.s.threadRunner(f.s.about(repo), repo, fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Task != accepted.Request.Task {
			t.Fatalf("ruling without an origin reached transport: %+v", p.Task)
		}
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "later-owner"}, StartedAt: at, FinalResponse: "Answered"}, nil
	}), f.clock.Now)
	q, err := runner.RunNext(ctx, stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
	fixturekit.Must(t, err)
	th, err := repo.Thread(stream, trace.Manager)
	fixturekit.Must(t, err)
	if starts != 1 || q.Request.TurnID != owner.TurnID || q.Response == nil || len(th.Turns) != 1 {
		t.Fatalf("unknown ruling blocked later authorized work or consumed an attempt: starts=%d thread=%+v", starts, th)
	}
	reopen()
	_, err = f.s.enqueueRuling(ctx, repo, ruling)
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
		t.Fatalf("later owner input invented historical ruling authority: %v", err)
	}
}
