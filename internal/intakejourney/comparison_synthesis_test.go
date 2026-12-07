package intakejourney

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
)

func TestComparisonSynthesisExplicitlyTargetsOneConversationOnceAcrossRestart(t *testing.T) {
	for _, target := range []string{"workgroup", "kitchen"} {
		t.Run(target, func(t *testing.T) {
			d, store, request := comparisonDesign(t)
			ctx := context.Background()
			var out api.ComparisonResponse
			fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/design/"+string(d.stream)+"/both", request, &out))
			fixturekit.ConversationAwait(t, func() bool {
				selected, found, err := intake.DesignSelectionOf(d.repo, out.Workstream)
				if err != nil || !found || len(selected.Members) != 2 {
					return false
				}
				st, err := d.repo.Workflow(out.Workstream, intake.DesignStartSubject)
				return err == nil && st.Value == "complete"
			})
			order, err := store.Order(ctx, out.Order)
			fixturekit.Must(t, err)
			_, err = store.Append(ctx, out.Order, state.Event{ID: "other-answer", At: order.AcceptedAt, Message: &state.Message{Conversation: order.Conversation, Author: state.Chef, Text: "Private answer from the kitchen."}})
			fixturekit.Must(t, err)
			decision := api.ComparisonDecisionRequest{Operation: "synthesis", Synthesis: "Combine the API with the layout; keep empty filters.", Target: target}
			fixturekit.Must(t, d.c.Do(ctx, "POST", api.Prefix+"/comparisons/"+out.ID+"/decision", decision, &out))
			original := out.Decision
			var crashed atomic.Bool
			kitchenIntakeBoundary(t, d, func(name string) error {
				if name == "comparison-synthesis-accepted" && crashed.CompareAndSwap(false, true) {
					return errors.New("lost send acknowledgement")
				}
				return nil
			})
			path := api.Prefix + "/comparisons/" + out.ID + "/synthesis"
			send := api.ComparisonSynthesisRequest{Revision: original.Revision}
			if err := d.c.Do(ctx, "POST", path, send, &out); err == nil {
				t.Fatal("expected lost acknowledgement")
			}
			if !crashed.Load() {
				t.Fatal("synthesis did not reach durable acceptance")
			}
			kitchenIntakeBoundary(t, d, func(string) error { return nil })
			fixturekit.Must(t, d.c.Do(ctx, "POST", path, send, &out))
			fixturekit.Must(t, d.c.Do(ctx, "POST", path, send, &out))
			kitchenMessages, workgroupMessages := 0, 0
			for _, entry := range out.KitchenConversation {
				if entry.Event.Message != nil && entry.Event.Message.Author == state.Owner {
					if entry.Event.Message.Text != decision.Synthesis {
						t.Fatal("synthesis included another answer")
					}
					kitchenMessages++
				}
			}
			for _, entry := range out.WorkgroupConversation {
				if entry.Kind == "message" {
					if entry.Text != decision.Synthesis || strings.Contains(entry.Text, "Private answer") {
						t.Fatal("synthesis forwarded another answer")
					}
					workgroupMessages++
				}
			}
			if target == "kitchen" && (kitchenMessages != 1 || workgroupMessages != 0) || target == "workgroup" && (workgroupMessages != 1 || kitchenMessages != 0) {
				t.Fatalf("duplicate or crossed delivery: kitchen %d, workgroup %d", kitchenMessages, workgroupMessages)
			}
			send.Revision++
			if err := d.c.Do(ctx, "POST", path, send, &out); !intakefixture.Failed(err, api.Conflict) {
				t.Fatalf("stale synthesis sent: %v", err)
			}
			open, err := intake.IsDesignWorkstream(d.repo, d.stream)
			fixturekit.Must(t, err)
			if !open {
				t.Fatal("synthesis closed design discussion")
			}
		})
	}
}
