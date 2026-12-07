package kitchenjourney

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/retry"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/kitchenfixture"
)

type retryClock struct{ at atomic.Int64 }

func (c *retryClock) now() time.Time {
	if at := c.at.Load(); at != 0 {
		return time.Unix(0, at).UTC()
	}
	return time.Now().UTC()
}
func (c *retryClock) set(at time.Time) { c.at.Store(at.UnixNano()) }

func awaitRetry(t *testing.T, f *kitchenfixture.Rig, order state.Order, condition func(retry.Status) bool) retry.Status {
	t.Helper()
	var status retry.Status
	kitchenfixture.Await(t, "provider retry state", func() bool {
		var err error
		status, err = f.C.KitchenRetry(context.Background(), order.ID)
		return err == nil && condition(status)
	}, func() string { data, _ := json.Marshal(status); return string(data) + "\n" + f.Output.String() })
	return status
}

func restOrder(t *testing.T, f *kitchenfixture.Rig, reset *float64) state.Order {
	t.Helper()
	order := readyOrder(t, f)
	b, err := json.Marshal(map[string]any{"Mode": "limit", "Reset": reset})
	fixturekit.Must(t, err)
	kitchenfixture.Put(t, filepath.Join(f.Home, "cli-control.json"), string(b), 0600)
	_, err = f.C.ReplyToKitchen(context.Background(), order.ID, recovery.Input{Operation: "provider-limit", Conversation: order.Conversation, Kind: "message", Text: "Continue the work."})
	fixturekit.Must(t, err)
	awaitTurn(t, f, order, 2)
	awaitRetry(t, f, order, func(s retry.Status) bool { return s.Episode != "" && s.NextEligibleAt != nil })
	return order
}

func TestKitchenDueProviderRetryRechecksCurrentHoldsAfterRestart(t *testing.T) {
	for _, hold := range []string{"capacity", "soft-pause", "hard-pause", "auth", "preparation", "budget", "cap", "owner-interrupt", "owner-retry", "uncertain-side-effects"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			clock := &retryClock{}
			f := kitchenfixture.New(t, "claude", func(o *service.Options) {
				o.Reconciliation.Now = clock.now
				o.Location = time.FixedZone("connected-kitchen", (12-time.Now().UTC().Hour())*60*60)
			})
			reset := float64(time.Now().Add(83 * time.Minute).Unix())
			order := restOrder(t, f, &reset)
			original := f.Record(t, order.ID)
			before, err := f.C.KitchenRetry(ctx, order.ID)
			fixturekit.Must(t, err)
			if before.ProviderReset == nil || before.ProviderReset.Unix() != int64(reset) || !before.NextEligibleAt.Equal(*before.ProviderReset) {
				t.Fatalf("valid reset not scheduled: %+v", before)
			}
			cliMode(t, f, "", "")
			release := func() {}
			switch hold {
			case "capacity":
				slots := 2
				_, err = f.C.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "expand", ActiveSlots: &slots})
				fixturekit.Must(t, err)
				gate := filepath.Join(f.Home, "other-active-chef")
				cliMode(t, f, "after-ack", gate)
				t.Cleanup(func() { kitchenfixture.Put(t, gate+".release", "release", 0600) })
				_, err = f.C.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "occupy-capacity", Kitchen: order.Kitchen, Projects: f.Projects, Text: "Inspect the other application."})
				fixturekit.Must(t, err)
				awaitFile(t, f, gate)
				slots = 1
				_, err = f.C.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "lower", ActiveSlots: &slots})
				fixturekit.Must(t, err)
				release = func() { cliMode(t, f, "", ""); kitchenfixture.Put(t, gate+".release", "release", 0600) }
			case "soft-pause", "hard-pause":
				pause := strings.TrimSuffix(hold, "-pause")
				_, err = f.C.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "hold", Pause: pause})
				fixturekit.Must(t, err)
				release = func() {
					_, err := f.C.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "release", Pause: "none"})
					fixturekit.Must(t, err)
				}
			case "auth":
				cliMode(t, f, "no-auth", "")
				release = func() { cliMode(t, f, "", "") }
			case "preparation":
				f.Stop(t)
				config, err := os.ReadFile(f.SupplierConfig)
				fixturekit.Must(t, err)
				var cfg map[string]json.RawMessage
				fixturekit.Must(t, json.Unmarshal(config, &cfg))
				var intent map[string]any
				fixturekit.Must(t, json.Unmarshal(cfg["Intent"], &intent))
				intent["Identity"].(map[string]any)["ArtifactRef"] = "different-intended-artifact"
				cfg["Intent"], err = json.Marshal(intent)
				fixturekit.Must(t, err)
				changed, err := json.Marshal(cfg)
				fixturekit.Must(t, err)
				kitchenfixture.Put(t, f.SupplierConfig, string(changed), 0600)
				f.Start(t)
				release = func() { f.Stop(t); kitchenfixture.Put(t, f.SupplierConfig, string(config), 0600); f.Start(t) }
			case "budget":
				files := fixturekit.ConfigFiles(t, f.Options.Config.Root)
				files.Write(t, files.TopText+"\n[budget]\nper_day = \"0.005\"\n")
				_, err = f.C.Reload(ctx)
				fixturekit.Must(t, err)
				budget, err := f.C.KitchenDailyBudget(ctx)
				fixturekit.Must(t, err)
				if budget.SpendUSD == "0" || budget.LimitUSD != "0.005" {
					t.Fatalf("shared budget missing kitchen spend: %+v", budget)
				}
				release = func() {
					files.Write(t, files.TopText)
					_, err := f.C.Reload(ctx)
					fixturekit.Must(t, err)
					var runtime api.RuntimeResponse
					fixturekit.Must(t, f.C.Do(ctx, "GET", api.Prefix+"/runtime", nil, &runtime))
					for _, pause := range runtime.Effective.Pauses {
						if pause.Target.Scope == "factory" {
							if pause.Source != "daily-budget" {
								t.Fatalf("unexpected shared hold: %+v", pause)
							}
							fixturekit.Must(t, f.C.Do(ctx, "DELETE", api.Prefix+"/runtime/pause", api.ClearPauseRequest{Scope: "factory"}, &api.MutationResponse{}))
						}
					}
				}
			case "cap":
				cap := 0.005
				_, err = f.C.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "hold", Action: "cap", CapUSD: &cap})
				fixturekit.Must(t, err)
				release = func() {
					_, err := f.C.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "release", Action: "cap"})
					fixturekit.Must(t, err)
				}
			case "owner-interrupt":
				_, err = f.C.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "hold", Action: "interrupt"})
				fixturekit.Must(t, err)
				release = func() {
					_, err := f.C.ControlKitchenOrder(ctx, order.ID, control.OrderChange{Operation: "release", Action: "resume"})
					fixturekit.Must(t, err)
				}
			case "owner-retry":
				_, err = f.C.ChangeKitchenRetry(ctx, order.ID, retry.Change{Operation: "hold", Action: "wait"})
				fixturekit.Must(t, err)
				release = func() {
					_, err := f.C.ChangeKitchenRetry(ctx, order.ID, retry.Change{Operation: "release", Action: "retry-now"})
					fixturekit.Must(t, err)
				}
			case "uncertain-side-effects":
				kitchenfixture.Put(t, filepath.Join(f.Home, "gh-unavailable"), "unavailable", 0600)
				release = func() { fixturekit.Must(t, os.Remove(filepath.Join(f.Home, "gh-unavailable"))) }
			}
			baseline := launches(t, f)
			f.RestartService(t)
			after, err := f.C.KitchenRetry(ctx, order.ID)
			fixturekit.Must(t, err)
			if after.Attempts != before.Attempts || after.NextEligibleAt == nil || !after.NextEligibleAt.Equal(*before.NextEligibleAt) {
				t.Fatalf("restart changed eligibility: %+v", after)
			}
			clock.set(before.NextEligibleAt.Add(3 * time.Hour))
			path := filepath.Join(f.Home, "pr-inspection-attempt.json")
			for range 2 {
				info, _ := os.Stat(path)
				kitchenfixture.Await(t, "client retry/reconciliation cycle", func() bool {
					next, e := os.Stat(path)
					return e == nil && (info == nil || next.ModTime().After(info.ModTime()))
				}, f.Output.String)
			}
			held, err := f.C.KitchenRetry(ctx, order.ID)
			fixturekit.Must(t, err)
			if launches(t, f) != baseline || held.Attempts != 0 || held.InFlight != "" {
				t.Fatalf("%s hold consumed or dispatched a retry: %+v", hold, held)
			}
			release()
			awaitTurn(t, f, order, 3)
			awaitRetry(t, f, order, func(s retry.Status) bool { return s.Episode == "" })
			awaitInspections(t, f)
			if launches(t, f) != baseline+1 {
				t.Fatal("releasing a delayed hold caused catch-up dispatch")
			}
			record := f.Record(t, order.ID)
			if record.NativeSession != original.NativeSession || !reflect.DeepEqual(record.Workspace, original.Workspace) {
				t.Fatal("provider rest changed the chef or selected clones")
			}
		})
	}
}

func TestKitchenUnknownProviderResetExhaustsSixDurableRetries(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			clock := &retryClock{}
			f := kitchenfixture.New(t, backend, func(o *service.Options) { o.Reconciliation.Now = clock.now })
			order := restOrder(t, f, nil)
			for index, minutes := range []int{5, 10, 20, 40, 60, 60} {
				status, err := f.C.KitchenRetry(ctx, order.ID)
				fixturekit.Must(t, err)
				if status.Attempts != index || status.NextEligibleAt == nil || status.ProviderReset != nil {
					t.Fatalf("retry %d: %+v", index, status)
				}
				view, err := f.C.KitchenOrder(ctx, order.ID)
				fixturekit.Must(t, err)
				var at time.Time
				for _, entry := range view.Activity {
					if obs := entry.Event.Observation; obs != nil && obs.Kind == state.ProviderLimited {
						at = entry.Event.At
					}
				}
				if !status.NextEligibleAt.Equal(at.Add(time.Duration(minutes) * time.Minute)) {
					t.Fatalf("retry %d wait: due=%v observation=%v", index, status.NextEligibleAt, at)
				}
				f.RestartService(t)
				persisted, err := f.C.KitchenRetry(ctx, order.ID)
				fixturekit.Must(t, err)
				if !reflect.DeepEqual(status, persisted) {
					t.Fatal("restart changed the retry counter or schedule")
				}
				clock.set(*status.NextEligibleAt)
				awaitTurn(t, f, order, index+3)
				awaitRetry(t, f, order, func(s retry.Status) bool { return s.Attempts == index+1 && s.InFlight == "" })
			}
			exhausted, err := f.C.KitchenRetry(ctx, order.ID)
			fixturekit.Must(t, err)
			if exhausted.Attempts != 6 || exhausted.OwnerHold != "exhausted" || exhausted.NextEligibleAt != nil {
				t.Fatalf("unbounded retry episode: %+v", exhausted)
			}
			f.Crash(t)
			f.RestartService(t)
			f.Start(t)
			clock.set(clock.now().Add(24 * time.Hour))
			awaitInspections(t, f)
			if launches(t, f) != 8 {
				t.Fatal("exhaustion launched a seventh automatic retry")
			}
			change := retry.Change{Operation: "owner-once", Action: "retry-now"}
			cliMode(t, f, "", "")
			_, err = f.C.ChangeKitchenRetry(ctx, order.ID, change)
			fixturekit.Must(t, err)
			_, err = f.C.ChangeKitchenRetry(ctx, order.ID, change)
			fixturekit.Must(t, err)
			awaitTurn(t, f, order, 9)
			awaitRetry(t, f, order, func(s retry.Status) bool { return s.Episode == "" })
			awaitInspections(t, f)
			if launches(t, f) != 9 {
				t.Fatal("idempotent owner retry admitted multiple attempts")
			}
			t.Logf("%s retained six automatic retries across service restart", backend)
		})
	}
}
