package control_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func limit(t *testing.T, r *rig, o state.Order, invocation string, reset *time.Time) {
	t.Helper()
	_, err := r.store.Append(context.Background(), o.ID, state.Event{ID: state.EventID("limit-" + invocation), At: r.now, Observation: &state.ExecutionObservation{
		Invocation: invocation, Conversation: o.Conversation, Kind: state.ProviderLimited, ProviderReset: reset, Source: state.Provenance{Source: "fake-provider", ObservedAt: r.now},
	}})
	must(t, err)
	_, err = r.store.Append(context.Background(), o.ID, state.Event{ID: state.EventID("end-" + invocation), At: r.now, Observation: &state.ExecutionObservation{
		Invocation: invocation, Conversation: o.Conversation, Kind: state.TurnEnded, Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now},
	}})
	must(t, err)
}

func retryStatus(t *testing.T, r *rig, o state.Order) retry.Status {
	t.Helper()
	status, err := r.c.Order(context.Background(), o.ID)
	must(t, err)
	return status.Retry
}

func TestProviderResetEvidenceAndBoundedExhaustion(t *testing.T) {
	for _, evidence := range []string{"future", "expired", "zero", "missing"} {
		t.Run(evidence, func(t *testing.T) {
			r := setup(t)
			o := r.order(t, evidence)
			var reset *time.Time
			due := r.now.Add(5 * time.Minute)
			switch evidence {
			case "future":
				due = r.now.Add(83 * time.Minute)
				reset = &due
			case "expired":
				past := r.now.Add(-time.Minute)
				reset = &past
			case "zero":
				reset = &time.Time{}
			}
			limit(t, r, o, "initial", reset)
			status := retryStatus(t, r, o)
			if status.Attempts != 0 || status.NextEligibleAt == nil || !status.NextEligibleAt.Equal(due) || (status.ProviderReset != nil) != (evidence == "future") {
				t.Fatalf("reset policy: %+v", status)
			}
			if admit(t, r.c, o, "early").Allowed {
				t.Fatal("provider wait was bypassed")
			}
		})
	}
	r := setup(t)
	o := r.order(t, "bounded")
	limit(t, r, o, "initial", nil)
	for index, minutes := range []int{5, 10, 20, 40, 60, 60} {
		status := retryStatus(t, r, o)
		due := r.now.Add(time.Duration(minutes) * time.Minute)
		if status.Attempts != index || status.NextEligibleAt == nil || !status.NextEligibleAt.Equal(due) {
			t.Fatalf("retry %d: %+v, want %v", index+1, status, due)
		}
		r.now = due
		invocation := fmt.Sprintf("retry-%d", index+1)
		if !admit(t, r.c, o, invocation).Allowed {
			t.Fatal("due retry held")
		}
		complete(t, r, o, invocation, "accepted")
		limit(t, r, o, invocation, nil)
		var err error
		r.c, err = control.Open(r.dir, r.store, func() time.Time { return r.now })
		must(t, err)
	}
	status := retryStatus(t, r, o)
	if status.Attempts != 6 || status.OwnerHold != "exhausted" || status.NextEligibleAt != nil || admit(t, r.c, o, "seventh").Allowed {
		t.Fatalf("six unsuccessful retries did not require owner action: %+v", status)
	}
	must(t, r.c.PumpRetries(context.Background(), o.Kitchen))
	entries, err := r.store.Entries(context.Background(), o.ID, 0)
	must(t, err)
	for _, e := range entries {
		if e.Event.Wake != nil {
			t.Fatal("exhausted schedule emitted a wake")
		}
	}
	_, err = r.c.Change(context.Background(), o.ID, control.OrderChange{Operation: "interrupt-exhausted", Action: "interrupt"})
	must(t, err)
	restarted, err := r.c.Retry(context.Background(), o.ID, retry.Change{Operation: "restart-exhausted", Action: "restart-schedule"})
	must(t, err)
	if restarted.Attempts != 0 || restarted.OwnerHold != "" || restarted.NextEligibleAt == nil || !restarted.NextEligibleAt.Equal(r.now.Add(5*time.Minute)) {
		t.Fatalf("explicit restart did not reset the exhausted bound: %+v", restarted)
	}
	r.now = *restarted.NextEligibleAt
	if admit(t, r.c, o, "still-interrupted").Allowed || retryStatus(t, r, o).Attempts != 0 {
		t.Fatal("restarting the schedule bypassed owner interruption")
	}
}

func TestProviderDueRetryRetainsControlsAndNeverCatchesUp(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	o := r.order(t, "held")
	_, err := r.store.Append(ctx, o.ID, state.Event{ID: "owner-message", At: r.now, Message: &state.Message{Conversation: o.Conversation, Author: state.Owner, Text: "Keep the same implementation"}})
	must(t, err)
	limit(t, r, o, "initial", nil)
	r.now = r.now.Add(48 * time.Hour)
	for _, test := range []struct {
		name       string
		conditions control.Conditions
		readiness  control.Readiness
	}{
		{"offline", control.Conditions{Reconciled: true}, ready},
		{"server-recovery", control.Conditions{Online: true}, ready},
		{"budget", control.Conditions{Online: true, Reconciled: true, BudgetExhausted: true}, ready},
		{"pause", control.Conditions{Online: true, Reconciled: true, Pause: "soft"}, ready},
		{"auth", online, control.Readiness{Prepared: true, Reconciled: true}},
		{"preparation", online, control.Readiness{Authenticated: true, Reconciled: true}},
		{"local-recovery", online, control.Readiness{Prepared: true, Authenticated: true}},
	} {
		grant, err := r.c.Admit(ctx, control.AdmissionRequest{Order: o.ID, Invocation: test.name, Readiness: test.readiness}, test.conditions)
		must(t, err)
		if grant.Allowed || retryStatus(t, r, o).Attempts != 0 {
			t.Fatalf("%s ran or consumed a retry: %+v", test.name, grant)
		}
	}
	must(t, r.c.PumpRetries(ctx, o.Kitchen))
	must(t, r.c.PumpRetries(ctx, o.Kitchen))
	entries, err := r.store.Entries(ctx, o.ID, 0)
	must(t, err)
	wakes := 0
	token := ""
	for _, e := range entries {
		if e.Event.Wake != nil {
			wakes++
			token = e.Event.Wake.RetrySchedule
		}
	}
	if wakes != 1 || token == "" {
		t.Fatalf("delayed retries burst: %d wakes", wakes)
	}
	var wg sync.WaitGroup
	grants := make(chan bool, 2)
	for _, inv := range []string{"one", "two"} {
		wg.Add(1)
		go func(inv string) {
			defer wg.Done()
			grant, err := r.c.Admit(ctx, control.AdmissionRequest{Order: o.ID, Invocation: inv, Readiness: ready, RetrySchedule: token}, online)
			if err != nil {
				t.Error(err)
			}
			grants <- grant.Allowed
		}(inv)
	}
	wg.Wait()
	close(grants)
	allowed := 0
	for grant := range grants {
		if grant {
			allowed++
		}
	}
	status := retryStatus(t, r, o)
	if allowed != 1 || status.Attempts != 1 {
		t.Fatalf("concurrent due retries: %d allowed, %+v", allowed, status)
	}
	snapshot, err := r.c.Order(ctx, o.ID)
	must(t, err)
	invocation := snapshot.Reservation.Invocation
	complete(t, r, o, invocation, "accepted")
	limit(t, r, o, invocation, nil)
	status = retryStatus(t, r, o)
	if status.NextEligibleAt == nil || !status.NextEligibleAt.Equal(r.now.Add(10*time.Minute)) {
		t.Fatalf("next wait caught up from an old deadline: %+v", status)
	}
	entries, err = r.store.Entries(ctx, o.ID, 0)
	must(t, err)
	if entries[0].Event.Message == nil || entries[0].Event.Message.Text != "Keep the same implementation" {
		t.Fatal("provider rest lost queued input")
	}
	saved, err := r.store.Order(ctx, o.ID)
	must(t, err)
	if saved.Conversation != o.Conversation || saved.Request.Text != o.Request.Text {
		t.Fatal("provider rest replaced order identity or conversation")
	}
}

func TestProviderOwnerActionsAndNoStartRecovery(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	o := r.order(t, "owner-controls")
	limit(t, r, o, "initial", nil)
	for _, action := range []string{"wait", "cancel"} {
		status, err := r.c.Retry(ctx, o.ID, retry.Change{Operation: action, Action: action})
		must(t, err)
		r.c, err = control.Open(r.dir, r.store, func() time.Time { return r.now })
		must(t, err)
		r.now = r.now.Add(24 * time.Hour)
		if status.OwnerHold != action || retryStatus(t, r, o).OwnerHold != action || admit(t, r.c, o, action).Allowed {
			t.Fatal("owner hold did not persist")
		}
		must(t, r.c.PumpRetries(ctx, o.Kitchen))
	}
	_, err := r.c.Change(ctx, o.ID, control.OrderChange{Operation: "interrupt", Action: "interrupt"})
	must(t, err)
	once := retry.Change{Operation: "once", Action: "retry-now"}
	_, err = r.c.Retry(ctx, o.ID, once)
	must(t, err)
	if admit(t, r.c, o, "blocked-once").Allowed || retryStatus(t, r, o).Attempts != 0 {
		t.Fatal("retry-now bypassed interruption")
	}
	_, err = r.c.Change(ctx, o.ID, control.OrderChange{Operation: "resume", Action: "resume"})
	must(t, err)
	if !admit(t, r.c, o, "manual").Allowed {
		t.Fatal("retry-now remained held")
	}
	complete(t, r, o, "manual", "accepted")
	limit(t, r, o, "manual", nil)
	_, err = r.c.Retry(ctx, o.ID, once)
	must(t, err)
	if admit(t, r.c, o, "repeated-operation").Allowed {
		t.Fatal("lost owner response repeated retry-now")
	}
	restart := retry.Change{Operation: "restart", Action: "restart-schedule"}
	status, err := r.c.Retry(ctx, o.ID, restart)
	must(t, err)
	if status.OwnerHold != "" || status.Attempts != 0 || status.NextEligibleAt == nil || !status.NextEligibleAt.Equal(r.now.Add(5*time.Minute)) {
		t.Fatalf("restart: %+v", status)
	}
	r.now = r.now.Add(5 * time.Minute)
	if !admit(t, r.c, o, "no-start").Allowed {
		t.Fatal("restart did not become due")
	}
	complete(t, r, o, "no-start", "not-started")
	if retryStatus(t, r, o).Attempts != 0 {
		t.Fatal("proven no-start consumed an attempt")
	}
	if !admit(t, r.c, o, "success").Allowed {
		t.Fatal("no-start lost eligibility")
	}
	complete(t, r, o, "success", "accepted")
	_, err = r.store.Append(ctx, o.ID, state.Event{ID: "completed", At: r.now, Observation: &state.ExecutionObservation{Invocation: "success", Conversation: o.Conversation, Kind: state.TurnEnded, Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now}}})
	must(t, err)
	if status := retryStatus(t, r, o); status.Episode != "" || status.Attempts != 0 || status.NextEligibleAt != nil {
		t.Fatalf("completed non-limited turn retained the episode: %+v", status)
	}
}
