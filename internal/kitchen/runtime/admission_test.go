package runtime_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

type admissionGateway struct{ c *control.Controller }

func (g admissionGateway) Admit(ctx context.Context, req control.AdmissionRequest) (control.Admission, error) {
	return g.c.Admit(ctx, req, control.Conditions{Online: true, Reconciled: true})
}
func (g admissionGateway) Complete(ctx context.Context, out control.Outcome) error {
	return g.c.Complete(ctx, out)
}

func controlledRuntime(t *testing.T) (*fixture, *control.Controller, *state.Store) {
	t.Helper()
	f := setup(t, "complete")
	root, err := config.ResolveRoot(filepath.Join(f.base, "server"), "")
	must(t, err)
	store, err := state.Open(context.Background(), root)
	must(t, err)
	t.Cleanup(func() { store.Close() })
	_, err = store.Register(context.Background(), "ki_dispatch", "dispatch")
	must(t, err)
	order, err := store.CreateOrder(context.Background(), "dispatch", "ki_dispatch", f.order.Request)
	must(t, err)
	f.order = order
	_, err = f.runtime.Prepare(context.Background(), order, "claude")
	must(t, err)
	c, err := control.Open(filepath.Join(f.base, "server-controls"), store, time.Now)
	must(t, err)
	return f, c, store
}

func TestKitchenDispatcherRechecksHoldsAfterPreparation(t *testing.T) {
	f, c, _ := controlledRuntime(t)
	gate := supplierGate{Adapter: skills.ProcessAdapter{Executable: supplier(t), Arguments: []string{"complete"}}, entered: make(chan struct{}), release: make(chan struct{})}
	consumer, err := skills.Open(filepath.Join(f.base, "skills-state"), gate, approved{})
	must(t, err)
	f.options.Skills = consumer
	runtime, err := kr.Open(f.options)
	must(t, err)
	dispatcher := control.Dispatcher{Runtime: runtime, Gateway: admissionGateway{c: c}, Readiness: func(context.Context, state.OrderID) (control.Readiness, error) {
		return control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}, nil
	}}
	called := false
	b := backend{start: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		called = true
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI acknowledgement"}, nil
	}}
	finished := make(chan error, 1)
	go func() { _, err := dispatcher.Start(context.Background(), f.order.ID, f.request, b); finished <- err }()
	<-gate.entered
	_, err = c.Configure(context.Background(), "ki_dispatch", control.SettingsChange{Operation: "pause-during-preparation", Pause: "soft"})
	must(t, err)
	close(gate.release)
	if err := <-finished; !errors.Is(err, control.ErrHeld) {
		t.Fatalf("preparation did not observe current pause: %v", err)
	}
	if called {
		t.Fatal("backend started after pause")
	}
	record, err := runtime.Read(f.order.ID)
	must(t, err)
	if record.Phase != kr.Prepared || record.Begun {
		t.Fatal("held work lost prepared workspace or claimed start")
	}
}

func TestKitchenDispatcherStopsAndResumesRetainedConversation(t *testing.T) {
	f, c, store := controlledRuntime(t)
	ctx := context.Background()
	dispatcher := control.Dispatcher{Runtime: f.runtime, Gateway: admissionGateway{c: c}, Readiness: func(context.Context, state.OrderID) (control.Readiness, error) {
		return control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}, nil
	}}
	var original kr.Launch
	calls := 0
	b := backend{start: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		original = l
		calls++
		must(t, o(kr.Observation{ID: "started", At: time.Now(), Kind: state.TurnStarted, NativeSession: "native-session"}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI input acknowledged", NativeSession: "native-session"}, nil
	}, resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		if l.Directory != original.Directory || l.NativeSession != "native-session" || l.Task != "Continue the feature" {
			t.Fatal("resume lost directory, native conversation or new input")
		}
		calls++
		must(t, o(kr.Observation{ID: "resumed", At: time.Now(), Kind: state.TurnStarted, NativeSession: "native-session"}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI resume acknowledged", NativeSession: "native-session"}, nil
	}, stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
		return kr.StopResult{Stage: "requested", Evidence: "Verified owned processes signalled; helper cessation requires reconciliation"}, nil
	}}
	result, err := dispatcher.Start(ctx, f.order.ID, f.request, b)
	must(t, err)
	if result.Acceptance != kr.Accepted {
		t.Fatal("chef did not start")
	}
	must(t, f.runtime.Flush(ctx, f.order.ID))
	local, err := f.runtime.Read(f.order.ID)
	must(t, err)
	for _, e := range local.Events {
		_, err = store.Append(ctx, f.order.ID, e.Upload)
		must(t, err)
	}
	status, err := c.Change(ctx, f.order.ID, control.OrderChange{Operation: "interrupt", Action: "interrupt"})
	must(t, err)
	if len(status.Stops) != 1 {
		t.Fatal("interruption not authorized")
	}
	entries, err := store.Entries(ctx, f.order.ID, 0)
	must(t, err)
	var command state.Event
	for _, e := range entries {
		if e.Event.ID == status.Stops[0].ID {
			command = e.Event
		}
	}
	upload, err := control.DeliverStop(ctx, f.runtime, f.order.ID, command, b)
	must(t, err)
	if upload.Control.Stage != "delivered" {
		t.Fatal("signalling falsely confirmed cessation")
	}
	_, err = store.Append(ctx, f.order.ID, upload)
	must(t, err)
	observed, err := c.Order(ctx, f.order.ID)
	must(t, err)
	if observed.Stops[0].Stage != "delivered" || !strings.Contains(observed.Stops[0].Evidence, "helper cessation") {
		t.Fatal("helper stop uncertainty was hidden")
	}
	_, err = c.Change(ctx, f.order.ID, control.OrderChange{Operation: "clear-interrupt", Action: "resume"})
	must(t, err)
	_, err = dispatcher.Resume(ctx, f.order.ID, "Continue the feature", b)
	if err == nil || calls != 1 {
		t.Fatal("pending stop allowed another turn")
	}
	must(t, f.runtime.ConfirmStop(f.order.ID, string(command.ID), kr.StopResult{Stage: "confirmed", Evidence: "Recovery verified lead and owned helpers absent"}))
	upload, err = control.DeliverStop(ctx, f.runtime, f.order.ID, command, b)
	must(t, err)
	if upload.Control.Stage != "confirmed" {
		t.Fatal("verified cessation missing")
	}
	_, err = store.Append(ctx, f.order.ID, upload)
	must(t, err)
	must(t, c.Reconcile(ctx, control.Reconciliation{Order: f.order.ID, Invocation: local.Attempt.ID, Status: "quiet", Acceptance: "accepted", Evidence: "Native session, all receipts and side effects reconciled"}))
	_, err = dispatcher.Resume(ctx, f.order.ID, "Continue the feature", b)
	must(t, err)
	if calls != 2 {
		t.Fatal("continuing chef did not resume once")
	}
	if err := c.Reconcile(ctx, control.Reconciliation{Order: f.order.ID, Invocation: local.Attempt.ID, Status: "quiet", Acceptance: "accepted", Evidence: "Late old proof"}); !errors.Is(err, state.ErrConflict) {
		t.Fatal("old stop proof changed continuing invocation")
	}
}
