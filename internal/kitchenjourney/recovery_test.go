package kitchenjourney

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/kitchenfixture"
)

func cliMode(t *testing.T, f *kitchenfixture.Rig, mode, gate string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"Mode": mode, "Gate": gate})
	fixturekit.Must(t, err)
	kitchenfixture.Put(t, filepath.Join(f.Home, "cli-control.json"), string(data), 0600)
}

func readyOrder(t *testing.T, f *kitchenfixture.Rig) state.Order {
	t.Helper()
	f.Start(t)
	f.Connected(t)
	f.ReleaseSupplier(t)
	out, err := f.C.SubmitKitchenOrder(context.Background(), api.KitchenOrderRequest{Operation: "recovery-order", Kitchen: kitchenfixture.KitchenID(), Projects: f.Projects, Text: "Implement inline filters across both applications."})
	fixturekit.Must(t, err)
	awaitTurn(t, f, out.Order, 1)
	return out.Order
}

func awaitFile(t *testing.T, f *kitchenfixture.Rig, path string) {
	t.Helper()
	kitchenfixture.Await(t, path, func() bool { _, err := os.Stat(path); return err == nil }, f.Output.String)
}

func launches(t *testing.T, f *kitchenfixture.Rig) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.Home, "launch-evidence", "*-invocation.json"))
	fixturekit.Must(t, err)
	return len(files)
}

func awaitDelivery(t *testing.T, f *kitchenfixture.Rig, order state.Order, event state.EventID, stage string) recovery.Status {
	t.Helper()
	var status recovery.Status
	kitchenfixture.Await(t, "delivery "+stage, func() bool {
		var err error
		status, err = f.C.KitchenDelivery(context.Background(), order.ID)
		return err == nil && slices.ContainsFunc(status.Deliveries, func(d recovery.Delivery) bool { return d.Event == event && d.Stage == stage })
	}, func() string { data, _ := json.Marshal(status); return string(data) + "\n" + f.Output.String() })
	return status
}

func awaitInspections(t *testing.T, f *kitchenfixture.Rig) {
	t.Helper()
	path := filepath.Join(f.Home, "pr-inspected.json")
	for range 2 {
		before, _ := os.Stat(path)
		kitchenfixture.Await(t, "fresh external PR reconciliation", func() bool {
			after, err := os.Stat(path)
			return err == nil && (before == nil || after.ModTime().After(before.ModTime()))
		}, f.Output.String)
	}
}

func TestKitchenUncertainSubmissionReconcilesBeforeFurtherDispatch(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := kitchenfixture.New(t, backend)
			order := readyOrder(t, f)
			original := f.Record(t, order.ID)
			gate := filepath.Join(f.Home, "possible-submission")
			cliMode(t, f, "before-ack", gate)
			t.Cleanup(func() { kitchenfixture.Put(t, gate+".release", "release", 0600) })
			reply, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "uncertain-reply", Conversation: order.Conversation, Kind: "message", Text: "Keep the filters inline."})
			fixturekit.Must(t, err)
			awaitFile(t, f, gate)
			f.Crash(t)
			f.RestartService(t)
			f.Start(t)
			uncertain := awaitDelivery(t, f, order, reply.Entry.Event.ID, "submission-uncertain")
			status, err := f.C.KitchenDelivery(ctx, order.ID)
			fixturekit.Must(t, err)
			if len(status.ReplacementOffers) != 0 || launches(t, f) != 2 {
				t.Fatal("unknown submission authorized a replacement or duplicate lead")
			}
			queued, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "queued-during-recovery", Conversation: order.Conversation, Kind: "message", Text: "Retain the same branch."})
			fixturekit.Must(t, err)
			awaitInspections(t, f)
			if launches(t, f) != 2 {
				t.Fatal("reconnect replayed work before the existing CLI acknowledged it")
			}
			recovered, err := os.ReadFile(filepath.Join(f.Home, "pr-inspected.json"))
			fixturekit.Must(t, err)
			remote, err := (kitchenfixture.Remote{Home: f.Home}).Read()
			fixturekit.Must(t, err)
			if !strings.Contains(string(recovered), remote.HeadCommit) {
				t.Fatal("recovery missed the possible submission's PR side effect")
			}
			cliMode(t, f, "", "")
			kitchenfixture.Put(t, gate+".release", "release", 0600)
			submitted := awaitDelivery(t, f, order, reply.Entry.Event.ID, "submitted")
			for _, before := range uncertain.Deliveries {
				if before.Event != reply.Entry.Event.ID {
					continue
				}
				for _, after := range submitted.Deliveries {
					if after.Event == before.Event && (after.ReceivedAt == nil || before.ReceivedAt == nil || !after.ReceivedAt.Equal(*before.ReceivedAt) || !after.AcceptedAt.Equal(before.AcceptedAt) || after.UncertainAt == nil || after.SubmittedAt == nil) {
						t.Fatal("reconciliation lost durable acceptance, receipt or uncertainty timestamps")
					}
				}
			}
			awaitDelivery(t, f, order, queued.Entry.Event.ID, "submitted")
			awaitTurn(t, f, order, 3)
			after := f.Record(t, order.ID)
			if after.NativeSession != original.NativeSession || after.Workspace.Directory != original.Workspace.Directory || launches(t, f) != 3 {
				t.Fatal("recovery did not preserve the exact conversation and one eligible continuation")
			}
			view, err := f.C.KitchenOrder(ctx, order.ID)
			fixturekit.Must(t, err)
			if !slices.ContainsFunc(view.Activity, func(e state.Entry) bool {
				return e.Event.Observation != nil && e.Event.Observation.Kind == "recovered-pr-fact"
			}) {
				t.Fatal("reconciled PR fact missing from owner activity")
			}
		})
	}
}

func TestKitchenActiveWorkBuffersAcrossOutageAndPendingHardPause(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := kitchenfixture.New(t, backend)
			order := readyOrder(t, f)
			gate := filepath.Join(f.Home, "active-work")
			cliMode(t, f, "after-ack", gate)
			t.Cleanup(func() { kitchenfixture.Put(t, gate+".release", "release", 0600) })
			reply, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "active-reply", Conversation: order.Conversation, Kind: "message", Text: "Continue the filters."})
			fixturekit.Must(t, err)
			awaitFile(t, f, gate)
			awaitDelivery(t, f, order, reply.Entry.Event.ID, "submitted")
			f.Network.Route("http://"+f.S.TailnetAddr(), true)
			_, err = f.C.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "offline-hard-pause", Pause: "hard"})
			fixturekit.Must(t, err)
			controls, err := f.C.KitchenOrderControls(ctx, order.ID)
			fixturekit.Must(t, err)
			if len(controls.Stops) == 0 || controls.Stops[len(controls.Stops)-1].Stage != "requested" {
				t.Fatalf("offline stop reported as delivered: %+v", controls.Stops)
			}
			queued, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "offline-reply", Conversation: order.Conversation, Kind: "message", Text: "Review the result."})
			fixturekit.Must(t, err)
			kitchenfixture.Put(t, gate+".release", "release", 0600)
			kitchenfixture.Await(t, "local turn completion during outage", func() bool { return f.Record(t, order.ID).Phase == kr.Quiet }, f.Output.String)
			view, err := f.C.KitchenOrder(ctx, order.ID)
			fixturekit.Must(t, err)
			if countTurns(view) != 1 || launches(t, f) != 2 {
				t.Fatal("offline work was cancelled, uploaded without contact, or dispatched queued work")
			}
			cliMode(t, f, "", "")
			f.RestartService(t)
			awaitTurn(t, f, order, 2)
			awaitInspections(t, f)
			if launches(t, f) != 2 {
				t.Fatal("pending hard pause permitted a continuation")
			}
			_, err = f.C.ConfigureKitchen(ctx, order.Kitchen, control.SettingsChange{Operation: "release-hard-pause", Pause: "none"})
			fixturekit.Must(t, err)
			awaitDelivery(t, f, order, queued.Entry.Event.ID, "submitted")
			awaitTurn(t, f, order, 3)
			if launches(t, f) != 3 {
				t.Fatal("released pause did not admit exactly one queued reply")
			}
		})
	}
}

func TestKitchenNativeResumeRefusalOffersExplicitTranscriptReplacement(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := kitchenfixture.New(t, backend)
			order := readyOrder(t, f)
			before := f.Record(t, order.ID)
			cliMode(t, f, "no-resume", "")
			reply, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "resume-refused", Conversation: order.Conversation, Kind: "message", Text: "Keep the filters inline."})
			fixturekit.Must(t, err)
			var status recovery.Status
			kitchenfixture.Await(t, "proven native refusal offer", func() bool {
				status, err = f.C.KitchenDelivery(ctx, order.ID)
				return err == nil && len(status.ReplacementOffers) == 1
			}, f.Output.String)
			if launches(t, f) != 1 {
				t.Fatal("unsupported resume submitted work")
			}
			awaitDelivery(t, f, order, reply.Entry.Event.ID, "proven-not-submitted")
			f.Crash(t)
			f.RestartService(t)
			f.Start(t)
			awaitInspections(t, f)
			if launches(t, f) != 1 {
				t.Fatal("replacement started without the owner's choice")
			}
			cliMode(t, f, "", "")
			choice, err := f.C.RecoverKitchen(ctx, order.ID, recovery.Choice{Operation: "choose-labelled-replacement", Action: "replace", Target: status.ReplacementOffers[0].Event.ID})
			fixturekit.Must(t, err)
			if choice.Conversation == nil {
				t.Fatal("replacement provenance missing")
			}
			awaitTurn(t, f, order, 2)
			after := f.Record(t, order.ID)
			if after.NativeSession == before.NativeSession || after.Workspace.Directory != before.Workspace.Directory || len(after.Originals) != 1 || after.Originals[0].Conversation != order.Conversation || launches(t, f) != 2 {
				t.Fatal("replacement lost the original conversation or directory")
			}
			if !strings.Contains(after.Task, "owner-chosen replacement conversation") || !strings.Contains(after.Task, "Should the filters stay inline?") || !strings.Contains(after.Task, "Pending owner input") {
				t.Fatal("replacement did not label transcript and pending input")
			}
			status = awaitDelivery(t, f, order, reply.Entry.Event.ID, "submitted")
			for _, delivery := range status.Deliveries {
				if delivery.Event == reply.Entry.Event.ID && (delivery.Conversation != order.Conversation || delivery.DestinationConversation != after.Conversation) {
					t.Fatal("replacement delivery rewrote the accepted destination")
				}
			}
			t.Logf("retained original conversation and explicitly selected replacement for %s", backend)
		})
	}
}

func TestKitchenUnknownCLIExitRetainsDeliveryUncertaintyAcrossReconnect(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := kitchenfixture.New(t, backend)
			order := readyOrder(t, f)
			cliMode(t, f, "unknown-exit", "")
			reply, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "unknown-exit", Conversation: order.Conversation, Kind: "message", Text: "Keep the filters inline."})
			fixturekit.Must(t, err)
			awaitDelivery(t, f, order, reply.Entry.Event.ID, "submission-uncertain")
			f.Crash(t)
			f.RestartService(t)
			f.Start(t)
			awaitInspections(t, f)
			status := awaitDelivery(t, f, order, reply.Entry.Event.ID, "submission-uncertain")
			if len(status.ReplacementOffers) != 0 || launches(t, f) != 2 {
				t.Fatal("unknown CLI exit authorized replay or replacement")
			}
			_, err = f.C.RecoverKitchen(ctx, order.ID, recovery.Choice{Operation: "refuse-invented-offer", Action: "replace", Target: reply.Entry.Event.ID})
			if err == nil {
				t.Fatal("ordinary execution failure accepted as a replacement offer")
			}
			view, err := f.C.KitchenOrder(ctx, order.ID)
			fixturekit.Must(t, err)
			if countTurns(view) != 1 || len(view.Conversations) != 1 {
				t.Fatal("unacknowledged CLI exit invented completion or a replacement conversation")
			}
		})
	}
}
