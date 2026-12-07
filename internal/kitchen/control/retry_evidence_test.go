package control_test

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func TestProviderFutureResetAndDuplicateEvidenceRemainStable(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	o := r.order(t, "known-reset")
	limit(t, r, o, "initial", nil)
	r.now = r.now.Add(5 * time.Minute)
	must(t, r.c.PumpRetries(ctx, o.Kitchen))
	future := r.now.Add(2 * time.Hour)
	_, err := r.store.Append(ctx, o.ID, state.Event{ID: "reset-evidence", At: r.now, Observation: &state.ExecutionObservation{
		Invocation: "initial", Conversation: o.Conversation, Kind: state.ProviderLimited, ProviderReset: &future, Source: state.Provenance{Source: "fake-provider", ObservedAt: r.now},
	}})
	must(t, err)
	status := retryStatus(t, r, o)
	if status.ProviderReset == nil || !status.ProviderReset.Equal(future) || status.Attempts != 0 {
		t.Fatalf("future evidence lost: %+v", status)
	}
	oldToken := "limit-initial"
	grant, err := r.c.Admit(ctx, control.AdmissionRequest{Order: o.ID, Invocation: "obsolete", RetrySchedule: oldToken, Readiness: ready}, online)
	must(t, err)
	if !grant.Obsolete || grant.Allowed {
		t.Fatal("old timer remained executable after reset evidence")
	}
	r.now = future
	must(t, r.c.PumpRetries(ctx, o.Kitchen))
	must(t, r.c.PumpRetries(ctx, o.Kitchen))
	if !admit(t, r.c, o, "known-retry").Allowed {
		t.Fatal("known reset did not become eligible")
	}
	if retryStatus(t, r, o).Attempts != 0 {
		t.Fatal("known-reset attempt consumed the unknown-reset bound")
	}
	complete(t, r, o, "known-retry", "accepted")
	limit(t, r, o, "known-retry", nil)
	status = retryStatus(t, r, o)
	if status.Attempts != 0 || status.ProviderReset != nil || !status.NextEligibleAt.Equal(r.now.Add(5*time.Minute)) {
		t.Fatalf("missing reset did not begin bounded waits: %+v", status)
	}
	_, err = r.store.Append(ctx, o.ID, state.Event{ID: "duplicate-limit", At: r.now.Add(time.Minute), Observation: &state.ExecutionObservation{
		Invocation: "known-retry", Conversation: o.Conversation, Kind: state.ProviderLimited, Source: state.Provenance{Source: "fake-provider", ObservedAt: r.now},
	}})
	must(t, err)
	if again := retryStatus(t, r, o); again.NextEligibleAt == nil || !again.NextEligibleAt.Equal(*status.NextEligibleAt) || again.Attempts != status.Attempts {
		t.Fatalf("duplicate limit advanced schedule: %+v", again)
	}
}

func TestProviderOwnerWaitDuringNoStartAndLateTurnEndPreserveHold(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	o := r.order(t, "no-start-owner-wait")
	limit(t, r, o, "initial", nil)
	_, err := r.c.Retry(ctx, o.ID, retry.Change{Operation: "once", Action: "retry-now"})
	must(t, err)
	if !admit(t, r.c, o, "pending").Allowed {
		t.Fatal("manual attempt was held")
	}
	_, err = r.c.Retry(ctx, o.ID, retry.Change{Operation: "wait-during-admission", Action: "wait"})
	must(t, err)
	must(t, r.c.Reconcile(ctx, control.Reconciliation{Order: o.ID, Invocation: "pending", Acceptance: "not-started", Status: "quiet", Evidence: "Recovered local intent did not invoke backend"}))
	_, err = r.store.Append(ctx, o.ID, state.Event{ID: "late-prior-turn-end", At: r.now.Add(-time.Hour), Observation: &state.ExecutionObservation{
		Invocation: "older-turn", Conversation: o.Conversation, Kind: state.TurnEnded, Source: state.Provenance{Source: "fake-cli", ObservedAt: r.now},
	}})
	must(t, err)
	r.now = r.now.Add(24 * time.Hour)
	status := retryStatus(t, r, o)
	if status.OwnerHold != "wait" || status.Episode == "" || status.Attempts != 0 || admit(t, r.c, o, "after-recovery").Allowed {
		t.Fatalf("recovery or buffered old end cleared owner wait: %+v", status)
	}
}
