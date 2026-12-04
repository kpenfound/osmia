package service

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/amendment"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestApplyingChangeWaitsForMemberApplicationWork(t *testing.T) {
	for _, cross := range []bool{false, true} {
		t.Run(map[bool]string{false: "same repository", true: "cross repository"}[cross], func(t *testing.T) {
			for _, kind := range []string{"land effect", "rebase effect", "active worker", "captured worker", "queued seal", "queued change turn"} {
				t.Run(kind, func(t *testing.T) {
					ctx := context.Background()
					s, authority, g := workgroupFeedFixture(t, cross, 2)
					if cross {
						var pins []trace.GroupMemberApproval
						for _, stream := range s.lifecycle().ChangeMembers(g, authority) {
							repo, err := s.lifecycle().ChangeMemberRepository(authority, stream)
							fixturekit.Must(t, err)
							pins = append(pins, trace.GroupMemberApproval{Project: repo.Project(), Workstream: stream})
						}
						fixturekit.Must(t, trace.RecordGroupApproval(ctx, authority, g.Members[0], trace.GroupApproval{Workgroup: g.ID, Members: pins, Complete: true}, fixturekit.DemoStart, ownerActor))
					}
					clock := &fixturekit.FixedClock{At: fixturekit.DemoStart}
					s.options.Reconciliation.Now = clock.Now
					member := fixturekit.Quiet
					repo, err := s.lifecycle().ChangeMemberRepository(authority, member)
					fixturekit.Must(t, err)
					c := lifecycle.WorkgroupChange{ID: "c1", Workgroup: g.ID, Host: g.Members[0], State: "applying",
						Request:  lifecycle.ChangeRequest{Kind: "amend", Scope: "workgroup", Change: "Revise the contract"},
						Decision: &lifecycle.ChangeDecision{Revision: 1, Decision: "approve"},
						Impact:   amendment.Impact{Streams: []amendment.StreamImpact{{Workstream: member, Action: amendment.Replan}}},
					}
					fixturekit.FeedDocument(t, authority, c.Host, lifecycle.WorkgroupChangeDocument(c.ID), lifecycle.WorkgroupChangePath(c.ID), 1, fixturekit.DemoStart, c)
					fixturekit.Must(t, s.lifecycle().ChangeBoundary(ctx, repo, member, c, false))
					cfg := *s.current()
					cfg.Loop.StallAfter = "45m"
					log := &exitLog{}
					w := stallWatch{s: s, cfg: &cfg, repository: s.projects[0].repository, submit: log.submit}
					for _, stream := range s.lifecycle().ChangeMembers(g, authority) {
						repo, err := s.lifecycle().ChangeMemberRepository(authority, stream)
						fixturekit.Must(t, err)
						base, err := baseWaiting(repo, stream)
						fixturekit.Must(t, err)
						edge, err := edgeWaiting(repo, stream)
						fixturekit.Must(t, err)
						_, paused := s.pausing(repo.Project(), stream)
						capacity, reserved := s.pool.WorkWait(repo.Project(), stream, architectRole, &cfg.Capacity)
						if base || edge || paused || capacity || reserved {
							t.Fatal("application fixture has an unrelated wait")
						}
					}
					scan := func() []router.Exit {
						t.Helper()
						log.reset()
						clock.Advance(time.Minute)
						fixturekit.Must(t, w.Pass(ctx))
						return changeStalls(log.occurrencesSlice(), lifecycle.WorkgroupChangeDocument(c.ID))
					}
					clock.QuietFor(2 * time.Hour)
					if got := scan(); len(got) != 0 {
						t.Fatalf("first unexplained scan: %+v", got)
					}
					settle := memberApplicationWork(t, repo, member, c.ID, kind, clock)
					for range 3 {
						clock.Advance(time.Hour)
						if got := scan(); len(got) != 0 {
							t.Fatalf("%s beyond the stall window raised %d change stalls", kind, len(got))
						}
					}
					settle()
					clock.Advance(time.Hour)
					if got := scan(); len(got) != 0 {
						t.Fatalf("first scan after application work settled: %+v", got)
					}
					if got := scan(); len(got) != 1 || got[0].Task == nil {
						t.Fatalf("second complete unexplained scan: %+v", got)
					}
				})
			}
		})
	}
}

func memberApplicationWork(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, change, kind string, clock *fixturekit.FixedClock) func() {
	t.Helper()
	ctx := context.Background()
	h := trace.Header{Version: trace.Version, Revision: 1, Project: repo.Project(), Workstream: stream, At: fixturekit.DemoStart, Actor: stallSeeder, Cause: "old-member-task"}
	switch kind {
	case "land effect", "rebase effect", "queued seal":
		action := LandAction
		if kind == "rebase effect" {
			action = RebaseAction
		}
		if kind == "queued seal" {
			action = lifecycle.SealAction
			h.Schema, h.ID, h.Cause = "osmia.trace.document", "change-approved-"+change, lifecycle.WorkgroupChangeDocument(change)
			fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "tools/change-approved-" + change + ".json", Content: `{"approved":true}`}}))
		}
		event := trace.EventID("member-application", "operation")
		op := coreadapter.Operation{ID: trace.OperationID(repo.Project(), stream, event), Boundary: coreadapter.RepositoryBoundary, Action: action, Input: []byte(`{"unit":"u1"}`)}
		h.Schema, h.ID = "osmia.trace.transition", "member-application"
		_, err := repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: "member-application", To: "queued", Reason: "member repository work"}, Events: []trace.Event{{ID: event, Kind: "operation", Body: action, Operation: &op}}})
		fixturekit.Must(t, err)
		if kind != "queued seal" {
			fixturekit.Must(t, repo.WithOperation(ctx, stream, event, stallSeeder, func() time.Time { return fixturekit.DemoStart }, func(a *trace.OperationAttempt, _ trace.OperationRecord) error {
				observe := a.Action("observe", fixturekit.DemoStart)
				observe.Observation = &coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: "member repository work not yet applied"}
				if err := a.Record(ctx, observe); err != nil {
					return err
				}
				return a.Record(ctx, a.Action("effect", fixturekit.DemoStart))
			}))
			idle, err := lifecycle.ChangeIdle(repo, stream)
			fixturekit.Must(t, err)
			if idle {
				t.Fatal("application boundary did not wait for the started repository effect")
			}
		}
		return func() {
			fixturekit.Must(t, repo.WithOperation(ctx, stream, event, stallSeeder, clock.Now, func(a *trace.OperationAttempt, _ trace.OperationRecord) error {
				result := coreadapter.OperationResult{Outcome: "succeeded", Evidence: "member repository work reconciled"}
				observe := a.Action("observe", clock.Now())
				observe.Observation = &coreadapter.Observation{State: coreadapter.EffectCompleted, Evidence: result.Evidence, Result: &result}
				if err := a.Record(ctx, observe); err != nil {
					return err
				}
				completed := a.Action("result", clock.Now())
				completed.Result = &result
				if err := a.Record(ctx, completed); err != nil {
					return err
				}
				return a.Record(ctx, a.Action("acknowledge", clock.Now()))
			}))
		}
	default:
		h.Schema, h.ID = "osmia.trace.agent", "member-worker"
		fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: masonRole, ThreadID: "member-worker"}))
		h.Schema, h.ID = "osmia.trace.turn-request", "request-member-worker"
		if kind == "queued change turn" {
			h.Cause = lifecycle.WorkgroupChangeDocument(change)
		}
		_, err := repo.EnqueueTurn(ctx, trace.TurnRequest{Header: h, AgentID: "member-worker", ThreadID: "member-worker", TurnID: "member-worker-turn", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Complete member work"})
		fixturekit.Must(t, err)
		if kind == "queued change turn" {
			return func() {
				_, err := repo.CancelQueuedTurn(ctx, stream, "member-worker", "member-worker-turn", clock.Now(), stallSeeder, "application task settled")
				fixturekit.Must(t, err)
			}
		}
		q, err := repo.ClaimTurn(ctx, stream, "member-worker", "member-token", t.TempDir(), fixturekit.DemoStart)
		fixturekit.Must(t, err)
		capture := func() {
			h := q.Request.Header
			h.Schema, h.ID, h.At = "osmia.trace.turn-response", "response-member-worker", clock.Now()
			fixturekit.Must(t, repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: h, AgentID: q.Request.AgentID, ThreadID: q.Request.ThreadID, TurnID: q.Request.TurnID, RequestID: q.Request.ID, RequestRevision: 1, Result: coreadapter.SessionResult{SessionDirectory: q.Claim.SessionDirectory, StartedAt: fixturekit.DemoStart, Session: coreadapter.BackendSession{Backend: "fake", ID: "member-session"}, FinalResponse: "Member work completed", Outcome: &coreadapter.Outcome{Status: "complete", Report: "Member work completed"}}}))
		}
		if kind == "captured worker" {
			capture()
		}
		idle, err := lifecycle.ChangeIdle(repo, stream)
		fixturekit.Must(t, err)
		if idle {
			t.Fatal("application boundary did not wait for the member worker")
		}
		return func() {
			if kind != "captured worker" {
				capture()
			}
			fixturekit.Must(t, repo.CompleteTurn(ctx, stream, q.Request.AgentID, q.Request.TurnID, q.Claim.Token, clock.Now()))
		}
	}
}
