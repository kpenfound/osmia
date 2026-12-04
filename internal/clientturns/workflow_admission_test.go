package clientturns

import (
	"context"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestRemoteFinalStartPreservesTheDispatchWorkflowGate(t *testing.T) {
	t.Parallel()
	r := newRig(t, "mason")
	c := r.client("node-a")
	c.connect(api.ClientConnectRequest{})
	c.serve()
	r.place(c.node)
	r.queue("work")
	transition := func(id, from, to string) {
		t.Helper()
		h := trace.Header{Schema: "osmia.trace.transition", Version: 1, Revision: 1, ID: id, Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "task-transition"}
		version := uint64(0)
		if from != "" {
			version = 1
		}
		_, err := r.repo.Transact(context.Background(), trace.Transaction{ExpectedVersion: version, Transition: trace.Transition{Header: h, Subject: "task", From: from, To: to, Reason: "task authority"}})
		must(t, err)
	}
	transition("active-task", "", "active")
	ctx := trace.WithTurnAdmission(context.Background(), stream, "task", "active")
	done := r.run(ctx, "work")
	offer := c.nextOffer()
	c.prepare(offer, map[string]string{"src/main.go": "prepared"})
	transition("retired-task", "active", "done")
	answer, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, offer.Turn, api.ClaimRequest{Start: &offer.Task, Token: offer.ToolToken})
	must(t, err)
	if answer.Answer == api.ClaimTaken || answer.Admission == nil || answer.Admission.Disposition != admission.Obsolete {
		t.Fatalf("workflow gate lost across the client request: %+v", answer)
	}
	out := waitFor(t, done, "retired workflow")
	if out.turn.Response != nil || out.turn.Status() != "suppressed" || len(r.captures()) != 0 {
		t.Fatalf("retired task executed: %+v error %v", out.turn, out.err)
	}
}
