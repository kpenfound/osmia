package service

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func (k *followUpKit) interruptedLegacyWatch(t *testing.T, actor trace.Actor) trace.QueuedTurn {
	t.Helper()
	k.turn(t, "input", "Historical manager context")
	k.finish(t, "input")
	ctx := context.Background()
	profile, _ := followUpProfile()
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "legacy-request", Revision: 1, Project: k.repo.Project(), Workstream: k.stream, At: k.at, Actor: actor, Cause: "legacy-record"}, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "legacy-turn", Profile: profile, Prompt: "Check back on progress"}
	_, err := k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	q, err := k.repo.ClaimTurn(ctx, k.stream, trace.Manager, "legacy-claim", filepath.Join(t.TempDir(), "legacy"), k.at)
	fixturekit.Must(t, err)
	h := req.Header
	h.Schema, h.ID, h.Actor = "osmia.trace.turn-response", "legacy-response", recoveryActor
	fixturekit.Must(t, k.repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: h, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: req.TurnID, RequestID: req.ID, RequestRevision: 1, Result: coreadapter.SessionResult{StartedAt: k.at, SessionDirectory: q.Claim.SessionDirectory, Session: coreadapter.BackendSession{Backend: "claude", ID: "legacy-session"}, FinalResponse: "Recorded progress before interruption.", Cancelled: true}}))
	fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, trace.Manager, req.TurnID, q.Claim.Token, k.at))
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	return th.Turns[1]
}

func TestLegacyWatchRecoveryCannotStartAnotherModel(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	parent := k.interruptedLegacyWatch(t, followUpActor)
	ctx := context.Background()
	s := &Service{}
	s.options.Reconciliation.Now = k.now
	model := watchModel()
	for range 3 {
		turn, err := s.recoverContinuation(ctx, k.repo, k.stream, trace.Manager, parent.Request.TurnID, parent.Request.Profile)
		var blocked *admission.Blocked
		if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || turn != "" {
			t.Fatalf("obsolete legacy recovery was not rejected before enqueue: turn=%q err=%v", turn, err)
		}
		runner := k.runner(model)
		runner.Assess = s.assessTurn(k.repo)
		runner.Advise = func(context.Context, trace.TurnRequest, coreadapter.Scope) string {
			t.Error("captured legacy work requested advice")
			return ""
		}
		q, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{Scope: coreadapter.Scope{Turn: parent.Request.TurnID}})
		fixturekit.Must(t, err)
		th, err := k.repo.Thread(k.stream, trace.Manager)
		fixturekit.Must(t, err)
		if len(th.Turns) != 2 || !reflect.DeepEqual(th.Turns[1], parent) || !reflect.DeepEqual(q, parent) || len(model.Calls()) != 0 {
			t.Fatalf("obsolete recovery changed captured history or started work: %+v calls=%d", th, len(model.Calls()))
		}
		k.reopen(t)
	}
}

func TestHistoricalQueuedLegacyWatchContinuationSettlesAcrossRestart(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	parent := k.interruptedLegacyWatch(t, followUpActor)
	ctx := context.Background()
	historical := parent.Request
	historical.ID, historical.TurnID = "request_manager-recover-2", "manager-recover-2"
	historical.Actor, historical.Cause = recoveryActor, parent.Response.ID
	_, err := k.repo.EnqueueTurn(ctx, historical)
	fixturekit.Must(t, err)
	k.reopen(t)
	s := &Service{}
	s.options.Reconciliation.Now = k.now
	model := watchModel()
	advice, relays := 0, 0
	var first trace.QueuedTurn
	for i := range 3 {
		runner := k.runner(model)
		runner.Assess = s.assessTurn(k.repo)
		runner.Advise = func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" }
		settled, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir(), Scope: coreadapter.Scope{Turn: historical.TurnID}})
		var blocked *admission.Blocked
		if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || settled.Response != nil || settled.Status() != admission.SuppressedOutcome || len(settled.Attempts) != 0 || settled.Claim != nil || len(model.Calls()) != 0 || advice != 0 {
			t.Fatalf("historical queue ran or acquired a synthetic response: %+v %v calls=%d advice=%d", settled, err, len(model.Calls()), advice)
		}
		if i == 0 {
			first = settled
		} else if !reflect.DeepEqual(settled, first) {
			t.Fatalf("reconciliation changed durable suppression: %+v", settled)
		}
		op, err := thread.TurnOperation(k.project.ID, "historical-recovery", thread.TurnInput{Workstream: k.stream, Agent: trace.Manager, Turn: historical.TurnID})
		fixturekit.Must(t, err)
		dispatcher := thread.Dispatcher{Runner: runner, Relay: func(context.Context, trace.Thread, trace.QueuedTurn) error { relays++; return nil }}
		result, err := dispatcher.Apply(ctx, op)
		fixturekit.Must(t, err)
		if result.Outcome != admission.SuppressedOutcome || relays != 0 {
			t.Fatalf("synthetic suppression reached outcome handling: %+v relays=%d", result, relays)
		}
		th, err := k.repo.Thread(k.stream, trace.Manager)
		fixturekit.Must(t, err)
		if len(th.Turns) != 3 || th.Active != "" || !reflect.DeepEqual(th.Turns[1], parent) || !reflect.DeepEqual(th.Turns[2].Request, historical) {
			t.Fatalf("settlement changed history or retained an active claim: %+v", th)
		}
		k.pass(t)
		k.at = k.at.Add(time.Minute)
		k.reopen(t)
	}
	owner := historical
	owner.ID, owner.TurnID, owner.Actor, owner.Cause = "request_later-owner", "later-owner", ownerActor, "owner-message"
	accepted, err := s.enqueueOwnerTask(ctx, k.repo, owner)
	fixturekit.Must(t, err)
	k.reopen(t)
	runner := k.runner(model)
	runner.Assess = s.assessTurn(k.repo)
	runner.Advise = func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" }
	for range 2 {
		q, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir(), Scope: coreadapter.Scope{Turn: owner.TurnID}})
		fixturekit.Must(t, err)
		if q.Response == nil || q.Request.Task != accepted.Request.Task || q.Request.TurnID != owner.TurnID || len(model.Calls()) != 1 || advice != 1 {
			t.Fatalf("later explicit owner work did not execute exactly once: %+v calls=%d advice=%d", q, len(model.Calls()), advice)
		}
		k.reopen(t)
		runner.Store, runner.Assess = k.repo, s.assessTurn(k.repo)
	}
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	if len(th.Turns) != 4 || !reflect.DeepEqual(th.Turns[1], parent) || !reflect.DeepEqual(th.Turns[2], first) {
		t.Fatalf("owner work changed legacy history: %+v", th)
	}
}

func TestRecoveryAdmissionDoesNotAbortThreadRestart(t *testing.T) {
	t.Parallel()
	for _, disposition := range []admission.Disposition{admission.Obsolete, admission.Unknown} {
		t.Run(string(disposition), func(t *testing.T) {
			k := newFollowUpKit(t)
			actor := followUpActor
			if disposition == admission.Unknown {
				actor = recoveryActor
			}
			parent := k.interruptedLegacyWatch(t, actor)
			ctx := context.Background()
			_, cfg, _ := activityFixture(t)
			runtimeStore, _, err := runtime.Open(runtime.Inputs{Config: cfg, Workstreams: map[config.ProjectID][]config.WorkstreamID{cfg.Project.ID: {k.stream}}})
			fixturekit.Must(t, err)
			defer runtimeStore.Close()
			s := &Service{cfg: cfg, store: runtimeStore}
			s.options.Reconciliation.Now = k.now
			s.options.Threads = func(*trace.Repository, *config.Config) (coreadapter.Reconciler, error) { return nil, nil }
			for range 2 {
				k.reopen(t)
				before, err := k.repo.Thread(k.stream, trace.Manager)
				fixturekit.Must(t, err)
				observed := s.assessTurn(k.repo)(ctx, parent.Request)
				if observed.Disposition != disposition {
					t.Fatalf("recovery authority: %+v", observed)
				}
				fixturekit.Must(t, s.recoverThread(ctx, cfg, k.repo, k.stream, before))
				after, err := k.repo.Thread(k.stream, trace.Manager)
				fixturekit.Must(t, err)
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("blocked startup recovery changed durable history: %+v", after)
				}
			}
			owner := parent.Request
			owner.ID, owner.TurnID, owner.Actor, owner.Cause = "request_restart-owner", "restart-owner", ownerActor, "owner-message"
			accepted, err := s.enqueueOwnerTask(ctx, k.repo, owner)
			fixturekit.Must(t, err)
			model := watchModel()
			runner := k.runner(model)
			runner.Assess = s.assessTurn(k.repo)
			q, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
			fixturekit.Must(t, err)
			if q.Request.Task != accepted.Request.Task || q.Response == nil || len(model.Calls()) != 1 {
				t.Fatalf("blocked recovery obstructed later owner work: %+v calls=%d", q, len(model.Calls()))
			}
		})
	}
}

func TestSessionRecoveryWithMissingAncestryDoesNotDispatchAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, cfg, repo := activityFixture(t)
	defer func() { repo.Close() }()
	at, stream := fixturekit.DemoStart, fixturekit.Stream
	fixturekit.Must(t, repo.CreateSessionWorkstream(ctx, stream, "default", "base", "session-branch", "", at, ownerActor))
	h := trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: SessionAgentID, Revision: 1, Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "session-open"}
	fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: sessionRole, ThreadID: SessionAgentID}))
	profile, err := cfg.NamedProfile("default")
	fixturekit.Must(t, err)
	h.Schema, h.ID, h.Actor, h.Cause = "osmia.trace.turn-request", "request_missing-origin", recoveryActor, "missing-response"
	req := trace.TurnRequest{Header: h, AgentID: SessionAgentID, ThreadID: SessionAgentID, TurnID: "missing-origin", Profile: profile, Prompt: "Continue the session"}
	_, err = repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	_, err = repo.ClaimTurn(ctx, stream, SessionAgentID, "claim", t.TempDir(), at)
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	fixturekit.Must(t, repo.AbandonTurn(ctx, stream, SessionAgentID, req.TurnID, at))
	before, err := repo.Thread(stream, SessionAgentID)
	fixturekit.Must(t, err)
	s := &Service{}
	s.options.Reconciliation.Now = func() time.Time { return at }
	for range 2 {
		fixturekit.Must(t, repo.Close())
		repo, err = trace.Open(cfg.Root, cfg.Project)
		fixturekit.Must(t, err)
		fixturekit.Must(t, s.recoverSession(ctx, cfg, repo, stream, SessionAgentID, req.TurnID))
		after, err := repo.Thread(stream, SessionAgentID)
		fixturekit.Must(t, err)
		if !reflect.DeepEqual(before, after) || s.assessTurn(repo)(ctx, req).Disposition != admission.Unknown {
			t.Fatalf("missing session ancestry consumed work or lost deferral: %+v", after)
		}
	}
	owner := req
	owner.ID, owner.TurnID, owner.Actor, owner.Cause = "request_session-owner", "session-owner", ownerActor, "owner-message"
	accepted, err := s.enqueueOwnerTask(ctx, repo, owner)
	fixturekit.Must(t, err)
	starts := 0
	runner := thread.Runner{Store: repo, Now: s.now, Assess: s.assessTurn(repo), Turns: fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Task != accepted.Request.Task {
			t.Fatal("missing session ancestry reached transport")
		}
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "session-owner"}, StartedAt: at, FinalResponse: "Answered"}, nil
	})}
	for range 2 {
		q, err := runner.RunNext(ctx, stream, SessionAgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir(), Scope: coreadapter.Scope{Turn: owner.TurnID}})
		fixturekit.Must(t, err)
		if q.Response == nil || starts != 1 {
			t.Fatalf("explicit session owner work did not run exactly once: %+v starts=%d", q, starts)
		}
	}
}
