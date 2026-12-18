package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestTurnsWaitForACompatibleSlotBeforeStartingAnAttempt(t *testing.T) {
	for name, busy := range map[string]bool{"no Git client": false, "Git client busy": true} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := store.Open(ctx, t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cfg := config.Default()
			machines := fleet.New(nil, 0, "", false, nil)
			if _, err := machines.Connect(fleet.ConnectRequest{Name: "plain", Slots: 1, Sandbox: "confined", Git: false}); err != nil {
				t.Fatal(err)
			}
			if busy {
				if _, err := machines.Connect(fleet.ConnectRequest{Name: "git", Slots: 1, Sandbox: "confined", Git: true}); err != nil {
					t.Fatal(err)
				}
			}
			runner := &turns.Runner{Store: st, Config: cfg}
			prepare := func(context.Context, store.Turn) (turns.Prepared, error) { return turns.Prepared{}, nil }
			runner.Register(turns.Type{Name: "design", Role: "designer", Commands: true, Prepare: prepare}, turns.Type{Name: "manage", Role: "manager", Prepare: prepare})
			s := &Scheduler{Store: st, Config: cfg, Turns: runner, Flow: &flow.Factory{Store: st}, Fleet: machines}
			s.Init(nil)
			ctx, cancel := context.WithCancel(ctx)
			defer s.done.Wait()
			defer cancel()
			if err := st.Update(ctx, func(tx *store.Tx) error {
				if busy {
					if _, err := tx.QueueTurn(store.Turn{ID: "a", Thread: "a", Subject: "a", Role: "designer", Type: "design"}); err != nil {
						return err
					}
				}
				if _, err := tx.QueueTurn(store.Turn{ID: "b", Thread: "b", Subject: "b", Role: "designer", Type: "design"}); err != nil {
					return err
				}
				_, err := tx.QueueTurn(store.Turn{ID: "c", Thread: "c", Subject: "c", Role: "manager", Type: "manage"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.pass(ctx); err != nil {
				t.Fatal(err)
			}
			offer, err := machines.Claim(ctx, "plain", time.Second)
			if err != nil || offer == nil || offer.Type != "manage" {
				t.Fatalf("plain client got %v, %v", offer, err)
			}
			if err := st.View(ctx, func(r *store.Reader) error {
				waiting, err := r.Turn("b")
				if waiting.State != store.TurnQueued || waiting.Attempt != 0 || !waiting.Started.IsZero() {
					t.Errorf("waiting turn %s, attempt %d, started %v", waiting.State, waiting.Attempt, waiting.Started)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := machines.Finish("plain", offer.Turn, fleet.Outcome{}); err != nil {
				t.Fatal(err)
			}
			if busy {
				first, err := machines.Claim(ctx, "git", time.Second)
				if err != nil || first == nil || first.Thread != "a" {
					t.Fatalf("first Git offer %v, %v", first, err)
				}
				if err := machines.Finish("git", first.Turn, fleet.Outcome{}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := machines.Connect(fleet.ConnectRequest{Name: "git", Slots: 1, Sandbox: "confined", Git: true}); err != nil {
				t.Fatal(err)
			}
			s.done.Wait()
			if err := s.pass(ctx); err != nil {
				t.Fatal(err)
			}
			next, err := machines.Claim(ctx, "git", time.Second)
			if err != nil || next == nil || next.Thread != "b" || next.Attempt != 1 {
				t.Fatalf("waiting Git turn got %v, %v", next, err)
			}
			if err := machines.Finish("git", next.Turn, fleet.Outcome{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
