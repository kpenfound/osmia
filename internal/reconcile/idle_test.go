package reconcile

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
)

func TestRunSchedulesOnlyWhenSomethingChanged(t *testing.T) {
	t.Parallel()
	f := setup(t, coreadapter.RunnerBoundary)
	var changes, passes, polled atomic.Uint64
	scheduled := make(chan struct{}, 100)
	c, err := New(f.repository, Options{
		Worker: "worker", Interval: time.Millisecond, Idle: time.Hour,
		Changes: func() uint64 { polled.Add(1); return changes.Load() },
		Hold:    func(_ config.WorkstreamID, _ coreadapter.Operation) bool { return true },
		Schedule: func(context.Context) error {
			passes.Add(1)
			scheduled <- struct{}{}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	wait := func() {
		t.Helper()
		select {
		case <-scheduled:
		case <-time.After(10 * time.Second):
			t.Fatal("no pass ran")
		}
	}
	ticks := func() {
		t.Helper()
		target := polled.Load() + 20
		for deadline := time.Now().Add(10 * time.Second); polled.Load() < target; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the loop stopped ticking")
			}
		}
	}
	wait()
	ticks()
	if n := passes.Load(); n != 1 {
		t.Fatalf("%d passes without a change", n)
	}
	changes.Add(1)
	wait()
	ticks()
	if n := passes.Load(); n != 2 {
		t.Fatalf("%d passes after one change", n)
	}
	cancel()
	<-done
}
