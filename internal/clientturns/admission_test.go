package clientturns

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

type remoteOnlyEngine struct{}

func (remoteOnlyEngine) Enforcer(coreadapter.ExecutionSettings) (agent.Enforcer, error) {
	return nil, errors.New("local execution is unavailable in this remote fixture")
}

func transportObservation(state admission.Disposition) admission.Assessment {
	return admission.Assessment{Disposition: state, Complete: true, Explanation: string(state), Evidence: []admission.Evidence{{Ref: "task", Version: "1"}}}
}

func transportDelivery(t *testing.T, r *rig) trace.TaskDelivery {
	t.Helper()
	task := admission.Task{Family: "transport-test", Key: "work", Target: admission.Target{Project: string(project), Workstream: string(stream), Kind: "unit", ID: "unit"}, Cause: "accepted-work", Decision: "implement", Evidence: transportObservation(admission.Actionable).Evidence}
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: 1, Revision: 1, ID: "request-work", Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "owner", ID: "local"}, Cause: task.Cause, Depth: 3},
		AgentID: "agent", ThreadID: "thread", TurnID: "work", Profile: coreadapter.Profile{Name: "default", Backend: r.backend, Model: "test"}, Prompt: "Perform the accepted task"}
	delivery, err := r.repo.ReserveTaskDelivery(context.Background(), task, transportObservation(admission.Actionable), req)
	must(t, err)
	_, err = r.repo.EnqueueTurn(context.Background(), delivery.Request)
	must(t, err)
	return delivery
}

func TestRemoteFinalStartRefreshesAfterOfferAndClaim(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"offer", "claim"} {
		for _, disposition := range []admission.Disposition{admission.Obsolete, admission.Unknown} {
			t.Run(stage+"/"+string(disposition), func(t *testing.T) {
				r := newRig(t, "mason")
				r.turns.Engine = remoteOnlyEngine{}
				c := r.client("node-a")
				c.connect(api.ClientConnectRequest{})
				c.serve()
				r.place(c.node)
				delivery := transportDelivery(t, r)
				var state atomic.Value
				state.Store(admission.Actionable)
				r.runner.Now = r.clock.now
				r.runner.MaxRetries = 2
				r.runner.Assess = func(_ context.Context, req trace.TurnRequest) admission.Assessment {
					if req.Task == delivery.Reference {
						return transportObservation(state.Load().(admission.Disposition))
					}
					return transportObservation(admission.Actionable)
				}
				done := r.run(context.Background(), delivery.Request.TurnID)
				offer := c.nextOffer()
				if offer.Task != delivery.Reference || !offer.FinalAdmission {
					t.Fatalf("offer lost the delivery: %+v", offer)
				}
				if stage == "offer" {
					state.Store(disposition)
				}
				c.prepare(offer, map[string]string{"src/main.go": "prepared"})
				if stage == "claim" {
					state.Store(disposition)
				}
				answer, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, offer.Turn, api.ClaimRequest{Start: &offer.Task, Token: offer.ToolToken})
				must(t, err)
				if answer.Answer == api.ClaimTaken || answer.Admission == nil || answer.Admission.Disposition != disposition {
					t.Fatalf("final decision: %+v", answer)
				}
				out := waitFor(t, done, "admission settlement")
				var blocked *admission.Blocked
				if !errors.As(out.err, &blocked) || out.turn.Response != nil || len(out.turn.Attempts) != 1 || out.turn.Attempts[0].Admission == nil || out.turn.Attempts[0].FailureClass != "" || len(r.captures()) != 0 {
					t.Fatalf("unstarted turn: %+v error %v captures %d", out.turn, out.err, len(r.captures()))
				}
				if (disposition == admission.Obsolete) != !out.turn.CompletedAt.IsZero() {
					t.Fatalf("completion: %+v", out.turn)
				}
				r.queue("later")
				later := r.run(context.Background(), "later")
				next := c.nextOffer()
				if next.Turn != "later" {
					t.Fatalf("later valid work blocked by %s", next.Turn)
				}
				c.prepare(next, map[string]string{"src/main.go": "later"})
				start, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, next.Turn, api.ClaimRequest{Start: &next.Task, Token: next.ToolToken})
				must(t, err)
				if start.Answer != api.ClaimTaken {
					t.Fatalf("valid start: %+v", start)
				}
				_, refusal := c.upload(next.Turn, next.ToolToken)
				if refusal != nil {
					t.Fatal(refusal)
				}
				_, err = c.result(next.Turn, complete("later work"))
				must(t, err)
				if got := waitFor(t, later, "later work"); got.err != nil || got.turn.Response == nil {
					t.Fatalf("later result: %+v", got)
				}

				if disposition == admission.Unknown {
					state.Store(admission.Actionable)
					r.clock.advance(time.Minute + time.Second)
					resumed := r.run(context.Background(), offer.Turn)
					var again api.TurnOffer
					select {
					case again = <-c.offers:
					case early := <-resumed:
						t.Fatalf("retry returned before an offer: %+v error %v", early.turn, early.err)
					case <-time.After(20 * time.Second):
						t.Fatal("retry did not offer or settle")
					}
					if again.Task != delivery.Reference || again.Turn != offer.Turn {
						t.Fatalf("retry changed logical delivery: %+v", again)
					}
					c.prepare(again, map[string]string{"src/main.go": "current"})
					if _, ok := r.d.loadResult(r.d.liveState(again.Turn).rec); ok {
						t.Fatal("retry adopted a prior attempt's blocked result")
					}
					old, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, again.Turn, api.ClaimRequest{Start: &offer.Task, Token: offer.ToolToken})
					must(t, err)
					if old.Answer != api.ClaimGone {
						t.Fatalf("stale token authorized retry: %+v", old)
					}
					stale, err := r.fleet.Result(context.Background(), c.lease, c.node, offer.Turn, api.TurnResult{Admission: answer.Admission, Token: offer.ToolToken})
					must(t, err)
					if stale != api.ViewSuperseded {
						t.Fatalf("late deferral: %s", stale)
					}
					start, err = r.fleet.RefreshStart(context.Background(), c.lease, c.node, again.Turn, api.ClaimRequest{Start: &again.Task, Token: again.ToolToken})
					must(t, err)
					if start.Answer != api.ClaimTaken {
						t.Fatalf("retry start: %+v", start)
					}
					duplicate, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, again.Turn, api.ClaimRequest{Start: &again.Task, Token: again.ToolToken})
					must(t, err)
					if duplicate.Answer != api.ClaimGone {
						t.Fatalf("duplicate start: %+v", duplicate)
					}
					_, refusal := c.upload(again.Turn, again.ToolToken)
					if refusal != nil {
						t.Fatal(refusal)
					}
					_, err = c.result(again.Turn, complete("current work"))
					must(t, err)
					out = waitFor(t, resumed, "valid retry")
					if out.err != nil || out.turn.Response == nil || len(out.turn.Attempts) != 2 || out.turn.Request.Task != delivery.Reference || out.turn.Attempts[1].Profile != out.turn.Attempts[0].Profile {
						t.Fatalf("retry identity and accounting: %+v error %v", out.turn, out.err)
					}
				}
			})
		}
	}
}

type returnedTurns func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error)

func (f returnedTurns) Run(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return f(ctx, p)
}

func TestRemoteBlockedStartSettlesAcrossRestartWithoutAResponse(t *testing.T) {
	t.Parallel()
	r := newRig(t, "mason")
	c := r.client("node-a")
	c.connect(api.ClientConnectRequest{})
	c.serve()
	r.place(c.node)
	r.queue("t1")
	var state atomic.Value
	state.Store(admission.Actionable)
	r.runner.Assess = func(context.Context, trace.TurnRequest) admission.Assessment {
		return transportObservation(state.Load().(admission.Disposition))
	}
	returned, release := make(chan struct{}), make(chan struct{})
	r.runner.Turns = returnedTurns(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		result, err := r.turns.Run(ctx, p)
		close(returned)
		<-release
		return result, err
	})
	done := r.run(context.Background(), "t1")
	offer := c.nextOffer()
	c.prepare(offer, map[string]string{"src/main.go": "prepared"})
	state.Store(admission.Obsolete)
	answer, err := r.fleet.RefreshStart(context.Background(), c.lease, c.node, offer.Turn, api.ClaimRequest{Start: &offer.Task, Token: offer.ToolToken})
	must(t, err)
	if answer.Admission == nil {
		t.Fatalf("missing suppression: %+v", answer)
	}
	waitFor(t, returned, "returned unstarted transport")
	r.restart()
	close(release)
	waitFor(t, done, "old invocation")
	th := thread1(t, r)
	if th.Active != "" || th.Turns[0].Status() != "suppressed" || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 1 || th.Turns[0].Attempts[0].Admission == nil || len(r.captures()) != 0 {
		t.Fatalf("recovered suppression: %+v captures %d", th, len(r.captures()))
	}
}
