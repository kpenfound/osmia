package clientturns

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestRemoteDeferredStartReusesDeliveryAndRejectsOldTokens(t *testing.T) {
	t.Parallel()
	r := newRig(t, "mason")
	c := r.client("node-a")
	c.connect(api.ClientConnectRequest{})
	c.serve()
	r.place(c.node)
	delivery := transportDelivery(t, r)
	var state atomic.Value
	state.Store(admission.Actionable)
	r.runner.Now = r.clock.now
	r.runner.Assess = func(context.Context, trace.TurnRequest) admission.Assessment {
		return transportObservation(state.Load().(admission.Disposition))
	}
	done := r.run(context.Background(), delivery.Request.TurnID)
	first := c.nextOffer()
	c.prepare(first, map[string]string{"src/main.go": "prepared"})
	state.Store(admission.Unknown)
	decision, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, first.Turn, api.ClaimRequest{Start: &first.Task, Token: first.ToolToken})
	must(t, err)
	out := waitFor(t, done, "deferred start")
	var blocked *admission.Blocked
	if !errors.As(out.err, &blocked) || decision.Admission == nil || out.turn.Response != nil {
		t.Fatalf("deferral: %+v error %v", decision, out.err)
	}
	r.clock.advance(time.Minute + time.Second)
	state.Store(admission.Actionable)
	done = r.run(context.Background(), first.Turn)
	again := c.nextOffer()
	if again.Task != delivery.Reference || again.Turn != first.Turn || again.ToolToken == first.ToolToken {
		t.Fatalf("retry identity: %+v", again)
	}
	c.prepare(again, map[string]string{"src/main.go": "current"})
	if _, ok := r.d.loadResult(r.d.liveState(again.Turn).rec); ok {
		t.Fatal("retry adopted the prior attempt's result")
	}
	old, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, again.Turn, api.ClaimRequest{Start: &first.Task, Token: first.ToolToken})
	must(t, err)
	if old.Answer != api.ClaimGone {
		t.Fatalf("old token authorized start: %+v", old)
	}
	answer, err := r.fleet.Result(context.Background(), c.lease, c.node, first.Turn, api.TurnResult{Admission: decision.Admission, Token: first.ToolToken})
	must(t, err)
	if answer != api.ViewSuperseded {
		t.Fatalf("old result: %s", answer)
	}
	start, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, again.Turn, api.ClaimRequest{Start: &again.Task, Token: again.ToolToken})
	must(t, err)
	if start.Answer != api.ClaimTaken {
		t.Fatalf("current token was released by a late result: %+v", start)
	}
	duplicate, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, again.Turn, api.ClaimRequest{Start: &again.Task, Token: again.ToolToken})
	must(t, err)
	if duplicate.Answer != api.ClaimGone {
		t.Fatalf("duplicate invocation: %+v", duplicate)
	}
	_, refusal := c.upload(again.Turn, again.ToolToken)
	if refusal != nil {
		t.Fatal(refusal)
	}
	_, err = c.result(again.Turn, complete("current work"))
	must(t, err)
	out = waitFor(t, done, "valid retry")
	if out.err != nil || out.turn.Response == nil || out.turn.Request.Task != delivery.Reference || len(out.turn.Attempts) != 2 || out.turn.Attempts[0].Admission == nil || out.turn.Attempts[0].FailureClass != "" || out.turn.Attempts[1].Profile != out.turn.Attempts[0].Profile || len(r.captures()) != 1 {
		t.Fatalf("retry accounting and capture: %+v error %v captures %d", out.turn, out.err, len(r.captures()))
	}
}
