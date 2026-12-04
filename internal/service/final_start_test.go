package service

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestRemoteFinalAdmissionUsesServiceAuthorityOverTheScopedClaim(t *testing.T) {
	t.Parallel()
	r := newCTRig(t, "mason")
	c := r.client(t, "node-1")
	r.s.clients.SetChooser(func(context.Context, coreadapter.Scope, coreadapter.Profile) (fleet.Identity, bool) {
		return fleet.Identity{ID: "node-1"}, true
	})
	var state atomic.Value
	state.Store(admission.Actionable)
	task := admission.Task{Family: "transport-fixture", Key: "work", Target: admission.Target{Project: string(fixturekit.Project), Workstream: string(fixturekit.Stream), Kind: "unit", ID: "unit"}, Cause: "accepted-work", Decision: "implement", Evidence: []admission.Evidence{{Ref: "task", Version: "1"}}}
	fixturekit.Must(t, r.s.RegisterTaskObserver(task.Family, func(context.Context, admission.Task) admission.Assessment {
		return admission.Assessment{Disposition: state.Load().(admission.Disposition), Complete: true, Explanation: "current workflow authority", Evidence: task.Evidence}
	}))
	port := r.s.taskAdmission(r.repo)
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, Revision: 1, ID: "request-work", Project: fixturekit.Project, Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: ownerActor, Cause: task.Cause, Depth: 3},
		AgentID: "agent", ThreadID: "agent", TurnID: "work", Profile: coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, Prompt: "Perform the accepted task"}
	delivery, err := port.Reserve(context.Background(), task, req)
	fixturekit.Must(t, err)
	_, err = port.Enqueue(context.Background(), delivery.Reference)
	fixturekit.Must(t, err)
	r.runner.Assess = r.s.assessTurn(r.repo)
	sessionDir := mkdir(t, filepath.Join(t.TempDir(), "session"))
	done := make(chan error, 1)
	go func() {
		_, err := r.runner.RunNext(context.Background(), fixturekit.Stream, "agent", coreadapter.PreparedTurn{SessionDirectory: sessionDir})
		done <- err
	}()
	offer := c.nextOffer()
	if offer.Task != delivery.Reference {
		t.Fatalf("offer reference: %+v", offer.Task)
	}
	c.claim(offer)
	c.fetchView(offer)
	state.Store(admission.Obsolete)
	answer := decodeReply[api.ClaimResponse](t, r.fr.post(t, c.node, api.ClientRoute(c.lease, "turns/"+offer.Turn+"/claim"), api.ClaimRequest{Start: &offer.Task, Token: offer.ToolToken}))
	if answer.Answer == api.ClaimTaken || answer.Admission == nil || answer.Admission.Disposition != admission.Obsolete {
		t.Fatalf("service admitted obsolete task: %+v", answer)
	}
	var blocked *admission.Blocked
	if err := <-done; !errors.As(err, &blocked) {
		t.Fatalf("transport disposition: %v", err)
	}
	th, err := r.repo.Thread(fixturekit.Stream, "agent")
	fixturekit.Must(t, err)
	if th.Active != "" || th.Turns[0].Status() != "suppressed" || th.Turns[0].Response != nil || len(r.captures()) != 0 || len(r.engine.Requests) != 0 {
		t.Fatalf("unstarted service turn: %+v captures %d requests %d", th, len(r.captures()), len(r.engine.Requests))
	}
}
