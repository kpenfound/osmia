package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
)

func TestGateWorkerRefreshesStateAndSourcesBeforeProviderAndRetry(t *testing.T) {
	t.Parallel()
	for _, afterRetry := range []bool{false, true} {
		for _, change := range []string{"missing gate", "changed state", "changed sources", "unreadable gates", "unreadable state"} {
			t.Run(fmt.Sprintf("%s/retry=%t", change, afterRetry), func(t *testing.T) {
				t.Parallel()
				p := &gateJev{confidence: 0.97}
				f := newGateFixture(t, p)
				g := f.gate(jev.KindRatification, jev.RatificationKey(1, 1, 1), "ratify")
				moved := !afterRetry
				p.wait = func(context.Context, string) error {
					moved = true
					return &systemone.Error{Kind: systemone.KindUnavailable, Message: "temporary provider failure"}
				}
				bind := func() {
					f.w.readGates = func(context.Context) ([]intake.Gate, error) {
						current := g.gate
						if moved {
							switch change {
							case "missing gate":
								return nil, nil
							case "changed state":
								current.State = func(context.Context) (string, []jev.Source, error) {
									return "new packet", nil, nil
								}
							case "changed sources":
								current.State = func(ctx context.Context) (string, []jev.Source, error) {
									text, _, err := g.gate.State(ctx)
									return text, []jev.Source{{Kind: "spec", ID: "spec", Revision: 2}}, err
								}
							case "unreadable gates":
								return nil, fmt.Errorf("gate authority unavailable")
							case "unreadable state":
								current.State = func(context.Context) (string, []jev.Source, error) {
									return "", nil, fmt.Errorf("packet unavailable")
								}
							}
						}
						return []intake.Gate{current}, nil
					}
				}
				bind()
				f.w.handle(context.Background(), g.gate)
				wantCalls := 0
				if afterRetry {
					wantCalls = 1
				}
				for range 2 {
					f.restart(p)
					bind()
					f.w.handle(context.Background(), g.gate)
				}
				if len(p.Requests()) != wantCalls || g.applied.Load() != 0 {
					t.Fatalf("invalid authority invoked or applied judgment: requests=%d applied=%d", len(p.Requests()), g.applied.Load())
				}
				if res := f.result(t, g); res.Status != jev.None || res.Recorded || res.Blocked != nil {
					t.Fatalf("suppressed judgment became a durable outcome: %+v", res)
				}
				p.wait = nil
				f.restart(p)
				if change == "unreadable gates" || change == "unreadable state" {
					f.w.handle(context.Background(), g.gate)
					f.w.handle(context.Background(), g.gate)
					if len(p.Requests()) != wantCalls+1 || g.applied.Load() != 1 {
						t.Fatalf("available authority did not resume once: requests=%d applied=%d", len(p.Requests()), g.applied.Load())
					}
				} else {
					later := f.gate(jev.KindRatification, jev.RatificationKey(2, 1, 1), "ratify")
					f.w.handle(context.Background(), later.gate)
					f.w.handle(context.Background(), later.gate)
					if len(p.Requests()) != wantCalls+1 || later.applied.Load() != 1 || g.applied.Load() != 0 {
						t.Fatalf("stale judgment blocked later work: requests=%d applied=%d stale=%d", len(p.Requests()), later.applied.Load(), g.applied.Load())
					}
				}
			})
		}
	}
}
