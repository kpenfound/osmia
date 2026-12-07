package runtime_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

func TestRuntimeCleanupStopsOnlyVerifiedIncarnationsAndWaitsForCessation(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		name := "owned"
		if reuse {
			name = "reused-pid"
		}
		t.Run(name, func(t *testing.T) {
			f := setup(t, "complete")
			ctx := context.Background()
			app, _, err := kr.StartProcess(exec.Command("sleep", "300"), filepath.Join(f.base, "app-output"))
			must(t, err)
			unrelated, _, err := kr.StartProcess(exec.Command("sleep", "300"), filepath.Join(f.base, "unrelated-output"))
			must(t, err)
			t.Cleanup(func() { kr.Interrupt(app.Process); app.Wait(); kr.Interrupt(unrelated.Process); unrelated.Wait() })
			process := app.Process
			if reuse {
				process.Identity.Started += "not-the-recorded-incarnation"
			}
			_, err = f.runtime.Start(ctx, f.order.ID, f.request, backend{start: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
				return kr.Submission{Acceptance: kr.Accepted, NativeSession: "native", Evidence: "fake CLI accepted", Process: &process}, nil
			}})
			must(t, err)
			record, err := f.runtime.Read(f.order.ID)
			must(t, err)
			must(t, f.runtime.Observe(f.order.ID, record.Attempt.ID, kr.Observation{ID: "turn-ended", At: time.Now().UTC(), Kind: state.TurnEnded}))
			authorize := func(_ workspace.Inspection, remove func(bool) error) error { return remove(false) }
			err = f.runtime.Cleanup(ctx, f.order.ID, authorize)
			if err == nil {
				t.Fatal("live or reused process permitted immediate removal")
			}
			if kr.Inspect(unrelated.Process) != kr.Owned {
				t.Fatal("another order's app was signalled")
			}
			if reuse {
				if !strings.Contains(err.Error(), "ownership") || kr.Inspect(app.Process) != kr.Owned {
					t.Fatalf("reused PID was signalled: %v", err)
				}
				return
			}
			if !strings.Contains(err.Error(), "awaits observed cessation") {
				t.Fatalf("verified app was not stopped resumably: %v", err)
			}
			app.Wait()
			must(t, f.runtime.Cleanup(ctx, f.order.ID, authorize))
			record, err = f.runtime.Read(f.order.ID)
			must(t, err)
			if !record.Removed {
				t.Fatal("verified cleanup was not recorded")
			}
		})
	}
}
