package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	fleetclient "github.com/kpenfound/osmia/internal/fleet/client"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

func TestKitchenClientDisconnectsCleanlyDuringSynchronization(t *testing.T) {
	for _, stage := range []string{"capabilities", "reconciliation"} {
		t.Run(stage, func(t *testing.T) {
			rig := newFleetRig(t, "")
			network := &kitchenNetwork{}
			network.route(rig.base, false)
			interrupts := make(chan struct{}, 1)
			options := fleetclient.Options{
				Mode: "kitchen", Server: "http://kitchen-disconnect.invalid", Dir: t.TempDir(),
				HTTP: &http.Client{Transport: network}, Interrupts: interrupts,
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			interrupted := false
			stop := func(ctx context.Context) {
				interrupted = true
				interrupts <- struct{}{}
				<-ctx.Done()
			}
			if stage == "capabilities" {
				options.KitchenCapabilities = func(ctx context.Context) ([]transport.Capability, error) {
					stop(ctx)
					return nil, ctx.Err()
				}
			} else {
				options.KitchenReconcile = func(ctx context.Context, _ *transport.Journal) error {
					stop(ctx)
					return nil
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := fleetclient.Run(ctx, options); err != nil {
				t.Fatalf("owner disconnect during %s returned an error: %v", stage, err)
			}
			if !interrupted {
				t.Fatal("client exited before the owner interrupt")
			}
		})
	}
}

func TestKitchenClientReportsCapabilityFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failure   error
		interrupt bool
	}{
		{name: "failure", failure: errors.New("capability inspection failed")},
		{name: "independent cancellation", failure: context.Canceled},
		{name: "failure during disconnect", failure: errors.New("capability inspection failed"), interrupt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interrupts := make(chan struct{}, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := fleetclient.Run(ctx, fleetclient.Options{
				Mode: "kitchen", Server: "http://kitchen-disconnect.invalid", Dir: t.TempDir(),
				Interrupts: interrupts, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				KitchenCapabilities: func(ctx context.Context) ([]transport.Capability, error) {
					if tc.interrupt {
						interrupts <- struct{}{}
						<-ctx.Done()
					}
					return nil, tc.failure
				},
			})
			if !errors.Is(err, tc.failure) {
				t.Fatalf("capability failure = %v, want %v", err, tc.failure)
			}
		})
	}
}
