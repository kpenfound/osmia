package runtime_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

func TestProviderRetryUsesRecoveryAndRetainsChefWorkspaceAndQueuedReply(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	controlsDirectory := filepath.Join(d.f.base, "controls")
	var err error
	d.controls, err = control.Open(controlsDirectory, d.store, func() time.Time { return now })
	must(t, err)
	d.gateway = deliveryGateway{d.controls}
	d.local.Gateway, d.local.ReconcileAdmission = d.gateway, d.controls.Reconcile
	before, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	marker := filepath.Join(before.Workspace.Directory, "retained-work")
	must(t, os.WriteFile(marker, []byte("unpublished work"), 0600))
	input := d.input(t, "limit-trigger", "Continue the feature", false)
	limited := backend{resume: func(_ context.Context, l kr.Launch, observe kr.Observer) (kr.Submission, error) {
		must(t, observe(kr.Observation{ID: "limit", At: now, Kind: state.ProviderLimited}))
		must(t, observe(kr.Observation{ID: "end", At: now, Kind: state.TurnEnded}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "Provider-limited CLI turn", NativeSession: l.NativeSession}, nil
	}}
	must(t, d.local.Deliver(ctx, input, limited))
	d.upload(t)
	queued := d.input(t, "queued-reply", "Keep these local changes", false)
	status, err := d.controls.Order(ctx, d.f.order.ID)
	must(t, err)
	if status.Retry.NextEligibleAt == nil {
		t.Fatal("limit did not schedule a retry")
	}
	now = *status.Retry.NextEligibleAt
	must(t, d.controls.PumpRetries(ctx, d.f.order.Kitchen))
	entries, err := d.store.Entries(ctx, d.f.order.ID, 0)
	must(t, err)
	var due transport.Envelope
	for _, entry := range entries {
		if entry.Event.Wake != nil && entry.Event.Wake.RetrySchedule != "" {
			due = transport.Envelope{ID: "event:" + string(entry.Event.ID), Order: d.f.order.ID, Entry: &entry}
		}
	}
	if due.Entry == nil {
		t.Fatal("no due wake")
	}
	must(t, d.f.journal.Receive(ctx, []transport.Envelope{due}, now))
	_, err = d.controls.Retry(ctx, d.f.order.ID, retry.Change{Operation: "owner-wait", Action: "wait"})
	must(t, err)
	calls := 0
	resumed := backend{resume: func(_ context.Context, l kr.Launch, observe kr.Observer) (kr.Submission, error) {
		calls++
		if l.NativeSession != before.NativeSession || l.Directory != before.Workspace.Directory {
			t.Fatal("provider retry changed native session or workspace")
		}
		must(t, observe(kr.Observation{ID: "end", At: now, Kind: state.TurnEnded}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "Same native conversation resumed", NativeSession: l.NativeSession}, nil
	}}
	must(t, d.local.Reconcile(ctx, d.f.order.ID, d.inspect()))
	if err := d.local.Deliver(ctx, due, resumed); !errors.Is(err, control.ErrHeld) || calls != 0 {
		t.Fatalf("owner wait bypassed: %v, %d calls", err, calls)
	}
	d.controls, err = control.Open(controlsDirectory, d.store, func() time.Time { return now })
	must(t, err)
	d.local.Gateway = deliveryGateway{d.controls}
	d.local.ReconcileAdmission = d.controls.Reconcile
	once := retry.Change{Operation: "one-attempt", Action: "retry-now"}
	_, err = d.controls.Retry(ctx, d.f.order.ID, once)
	must(t, err)
	must(t, d.local.Reconcile(ctx, d.f.order.ID, d.inspect()))
	must(t, d.local.Deliver(ctx, queued, resumed))
	d.upload(t)
	must(t, d.local.Deliver(ctx, due, resumed))
	d.upload(t)
	delivery, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
	must(t, err)
	discarded := false
	for _, input := range delivery.Deliveries {
		if input.Event == due.Entry.Event.ID && input.Stage == string(state.ProvenNotSubmitted) {
			discarded = true
		}
	}
	if !discarded {
		t.Fatal("obsolete timer wake lacks no-submission evidence")
	}
	if calls != 1 {
		t.Fatal("stale timer wake repeated work after the queued reply completed")
	}
	after, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	if after.Backend != before.Backend || after.Conversation != before.Conversation || !reflect.DeepEqual(after.Workspace, before.Workspace) {
		t.Fatal("rest changed provider, lead, conversation or clones")
	}
	content, err := os.ReadFile(marker)
	must(t, err)
	if string(content) != "unpublished work" {
		t.Fatal("local work was lost")
	}
	status, err = d.controls.Order(ctx, d.f.order.ID)
	must(t, err)
	if status.Retry.Episode != "" {
		t.Fatal("completed non-limited turn retained retry episode")
	}
}
