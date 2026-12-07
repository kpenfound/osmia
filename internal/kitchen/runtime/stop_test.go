package runtime_test

import (
	"context"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func TestKitchenRuntimeStopConfirmationPreservesContinuingTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		phase    kr.Phase
		dispatch bool
	}{
		{name: "running", phase: kr.Running},
		{name: "uncertain", phase: kr.Uncertain},
		{name: "running-during-dispatch", phase: kr.Running, dispatch: true},
		{name: "uncertain-during-dispatch", phase: kr.Uncertain, dispatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, "complete")
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			calls := 0
			b := backend{
				start: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
					if err := o(kr.Observation{ID: "started", At: time.Now().UTC(), Kind: state.TurnStarted}); err != nil {
						return kr.Submission{}, err
					}
					return kr.Submission{Acceptance: kr.Accepted, Evidence: "native acknowledgement", NativeSession: "native"}, nil
				},
				resume: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
					calls++
					acceptance := kr.Unknown
					var err error
					if tc.phase == kr.Running {
						acceptance = kr.Accepted
						err = o(kr.Observation{ID: "started", At: time.Now().UTC(), Kind: state.TurnStarted})
					}
					close(entered)
					<-release
					return kr.Submission{Acceptance: acceptance, Evidence: "native continuation observation", NativeSession: "native"}, err
				},
				stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
					return kr.StopResult{Stage: "requested", Evidence: "interruption requested"}, nil
				},
			}
			_, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b)
			must(t, err)
			first, err := f.runtime.Read(f.order.ID)
			must(t, err)
			_, err = f.runtime.RequestStop(context.Background(), f.order.ID, "interrupt", b)
			must(t, err)
			confirmed := kr.StopResult{Stage: "confirmed", Evidence: "native interrupted turn observed"}
			must(t, f.runtime.ConfirmStop(f.order.ID, "interrupt", confirmed))
			finished := make(chan error, 1)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				_, err := f.runtime.Resume(context.Background(), f.order.ID, "continue", b)
				finished <- err
			}()
			t.Cleanup(func() { unblock(); <-returned })
			<-entered
			if !tc.dispatch {
				unblock()
				must(t, <-finished)
			}
			restarted, err := kr.Open(f.options)
			must(t, err)
			for _, result := range []kr.StopResult{
				confirmed,
				{Stage: "requested", Evidence: "delayed signal acknowledgement"},
				{Stage: "uncertain", Evidence: "delayed interrupted connection"},
			} {
				must(t, restarted.ConfirmStop(f.order.ID, "interrupt", result))
				record, err := restarted.Read(f.order.ID)
				must(t, err)
				if record.Phase != tc.phase {
					t.Fatalf("old stop confirmation changed continuing turn to %s; want %s", record.Phase, tc.phase)
				}
				if record.Stops[0].Attempt != first.Attempt.ID || record.Stops[0].Result != confirmed {
					t.Fatalf("stop lost its original invocation or confirmed evidence: %+v", record.Stops[0])
				}
			}
			if tc.dispatch {
				unblock()
				must(t, <-finished)
			}
			submission, err := restarted.Resume(context.Background(), f.order.ID, "duplicate", b)
			if err == nil || submission.Acceptance != kr.NotStarted || calls != 1 {
				t.Fatalf("active turn admitted duplicate resume: acceptance=%s calls=%d err=%v", submission.Acceptance, calls, err)
			}
		})
	}
}

func TestKitchenRuntimeConfirmedStopSurvivesAdapterReply(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	confirmed := kr.StopResult{Stage: "confirmed", Evidence: "native interrupted turn observed"}
	stops := 0
	b := backend{
		start: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
			err := o(kr.Observation{ID: "started", At: time.Now().UTC(), Kind: state.TurnStarted})
			return kr.Submission{Acceptance: kr.Accepted, Evidence: "native acknowledgement", NativeSession: "native"}, err
		},
		stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
			stops++
			err := f.runtime.ConfirmStop(f.order.ID, "interrupt", confirmed)
			return kr.StopResult{Stage: "requested", Evidence: "signal delivery acknowledged after turn ended"}, err
		},
	}
	_, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b)
	must(t, err)
	_, err = f.runtime.RequestStop(context.Background(), f.order.ID, "interrupt", b)
	must(t, err)
	restarted, err := kr.Open(f.options)
	must(t, err)
	result, err := restarted.RequestStop(context.Background(), f.order.ID, "interrupt", b)
	must(t, err)
	record, err := restarted.Read(f.order.ID)
	must(t, err)
	if result != confirmed || record.Stops[0].Result != confirmed || record.Phase != kr.Quiet || stops != 1 {
		t.Fatalf("delayed adapter reply regressed stop: result=%+v record=%+v deliveries=%d", result, record.Stops[0], stops)
	}
}

func TestKitchenRuntimeStopConfirmationRequiresCurrentInvocation(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"prior-turn", "unbound"} {
		t.Run(target, func(t *testing.T) {
			f := setup(t, "complete")
			b := backend{
				start: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
					err := o(kr.Observation{ID: "ended", At: time.Now().UTC(), Kind: state.TurnEnded})
					return kr.Submission{Acceptance: kr.Accepted, Evidence: "native turn ended", NativeSession: "native"}, err
				},
				resume: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
					err := o(kr.Observation{ID: "started", At: time.Now().UTC(), Kind: state.TurnStarted})
					return kr.Submission{Acceptance: kr.Accepted, Evidence: "native continuation acknowledged", NativeSession: "native"}, err
				},
				stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
					t.Fatal("stop without the current invocation targeted active work")
					return kr.StopResult{}, nil
				},
			}
			_, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b)
			must(t, err)
			first, err := f.runtime.Read(f.order.ID)
			must(t, err)
			_, err = f.runtime.Resume(context.Background(), f.order.ID, "continue", b)
			must(t, err)
			retained, err := f.runtime.Read(f.order.ID)
			must(t, err)
			stop := kr.Stop{ID: "retained-interrupt", At: first.Attempt.At, Result: kr.StopResult{Stage: "requested", Evidence: "retained pending control"}}
			if target == "prior-turn" {
				stop.Attempt = first.Attempt.ID
			}
			retained.Stops = append(retained.Stops, stop)
			file, err := localstate.Open(f.options.Directory, "record:"+string(f.order.ID))
			must(t, err)
			err = file.Save(retained)
			closeErr := file.Close()
			must(t, err)
			must(t, closeErr)

			restarted, err := kr.Open(f.options)
			must(t, err)
			if _, err := restarted.DeliverStop(context.Background(), f.order.ID, stop.ID, b); err == nil {
				t.Fatal("stop without the current invocation was delivered")
			}
			must(t, restarted.ConfirmStop(f.order.ID, stop.ID, kr.StopResult{Stage: "confirmed", Evidence: "retained stop reconciled"}))
			record, err := restarted.Read(f.order.ID)
			must(t, err)
			if record.Phase != kr.Running || record.Attempt.ID != retained.Attempt.ID || record.Stops[0].Result.Stage != "confirmed" {
				t.Fatalf("unrelated cessation changed active invocation: phase=%s attempt=%s stop=%+v", record.Phase, record.Attempt.ID, record.Stops[0])
			}
			submission, err := restarted.Resume(context.Background(), f.order.ID, "duplicate", b)
			if err == nil || submission.Acceptance != kr.NotStarted {
				t.Fatalf("unrelated cessation admitted duplicate resume: acceptance=%s err=%v", submission.Acceptance, err)
			}
		})
	}
}

func TestKitchenRuntimeReconcilesPendingStopOnlyAfterNativeEndAndProcessCessation(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(map[bool]string{false: "exit-without-turn-end", true: "observed-turn-end"}[ended], func(t *testing.T) {
			t.Parallel()
			f := setup(t, "complete")
			child, _, err := kr.StartProcess(exec.Command("/bin/sh", "-c", "exec sleep 60"), t.TempDir())
			must(t, err)
			t.Cleanup(func() { _, _ = kr.Interrupt(child.Process); _ = child.Wait() })
			b := backend{
				start: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
					must(t, o(child.Started()))
					must(t, o(kr.Observation{ID: "start", At: time.Now().UTC(), Kind: state.TurnStarted}))
					return kr.Submission{Acceptance: kr.Accepted, Evidence: "native acknowledgement", NativeSession: "native", Process: &child.Process}, nil
				},
				stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
					return kr.StopResult{Stage: "requested", Evidence: "verified signal requested"}, nil
				},
			}
			_, err = f.runtime.Start(context.Background(), f.order.ID, f.request, b)
			must(t, err)
			result, err := f.runtime.RequestStop(context.Background(), f.order.ID, "pending-stop", b)
			must(t, err)
			if result.Stage != "requested" {
				t.Fatal("running process reported stopped")
			}
			record, err := f.runtime.Read(f.order.ID)
			must(t, err)
			if ended {
				must(t, f.runtime.Observe(f.order.ID, record.Attempt.ID, kr.Observation{ID: "end", At: time.Now().UTC(), Kind: state.TurnEnded}))
			}
			result, err = f.runtime.DeliverStop(context.Background(), f.order.ID, "pending-stop", b)
			must(t, err)
			if result.Stage == "confirmed" {
				t.Fatal("native turn end concealed a remaining process")
			}
			_, err = kr.Interrupt(child.Process)
			must(t, err)
			_ = child.Wait()
			result, err = f.runtime.DeliverStop(context.Background(), f.order.ID, "pending-stop", b)
			must(t, err)
			if (result.Stage == "confirmed") != ended {
				t.Fatalf("cessation without matching native turn evidence: %+v", result)
			}
		})
	}
}
