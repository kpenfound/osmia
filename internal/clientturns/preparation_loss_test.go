package clientturns

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
)

func TestClientLossBeforeFinalStartDefersWithoutRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, "mason")
	c := r.client("node-a")
	c.connect(api.ClientConnectRequest{})
	c.serve()
	r.place(c.node)
	r.queue("t1")
	done := r.run(context.Background(), "t1")
	offer := c.nextOffer()
	c.prepare(offer, map[string]string{"src/main.go": "prepared"})
	must(t, r.fleet.Leave(c.lease, c.node))
	out := waitFor(t, done, "unstarted client loss")
	var blocked *admission.Blocked
	if !errors.As(out.err, &blocked) || blocked.Assessment.Disposition != admission.Unknown || out.turn.Response != nil || out.turn.Admission == nil || len(out.turn.Attempts) != 1 || out.turn.Attempts[0].Admission == nil || out.turn.Attempts[0].FailureClass != "" || len(r.captures()) != 0 {
		t.Fatalf("unstarted loss consumed execution policy: %+v error %v", out.turn, out.err)
	}
}

func TestUnstartedRemoteHoldExpiresAsRecoverableDeferral(t *testing.T) {
	t.Parallel()
	r := newRig(t, "mason")
	c := r.client("node-a")
	c.connect(api.ClientConnectRequest{})
	c.serve()
	r.place(c.node)
	r.queue("t1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := r.run(ctx, "t1")
	offer := c.nextOffer()
	c.prepare(offer, map[string]string{"src/main.go": "prepared"})
	r.restart()
	r.clock.advance(r.d.Hold + time.Second)
	if expired := r.d.Sweep(); len(expired) != 0 {
		t.Fatalf("unstarted preparation requested interrupted recovery: %+v", expired)
	}
	th := thread1(t, r)
	q := th.Turns[0]
	if th.Active != "" || q.Response != nil || q.Admission == nil || q.Admission.Assessment.Disposition != admission.Unknown || len(q.Attempts) != 1 || q.Attempts[0].Admission == nil || q.Attempts[0].FailureClass != "" || len(r.captures()) != 0 {
		t.Fatalf("hold expiry consumed execution policy: %+v", th)
	}
	cancel()
	waitFor(t, done, "old service invocation")
}
