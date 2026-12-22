package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestDirectLandingSuccessIsNotNotifiedOnRollback(t *testing.T) {
	s := open(t, t.TempDir())
	notifications := 0
	s.Subscribe(func(change Change) { notifications += len(change.DirectLandings) })
	refused := errors.New("could not finish landing")
	err := s.Update(t.Context(), func(tx *Tx) error {
		if err := tx.Append(Event{
			Kind: "operation", Subject: "w_a", Workstream: "w_a",
			Body: json.RawMessage(`{"action":"land-delivery","outcome":"succeeded","operation":"o_land"}`),
		}); err != nil {
			return err
		}
		if err := tx.Forget("w_a"); err != nil {
			return err
		}
		return refused
	})
	if !errors.Is(err, refused) || notifications != 0 {
		t.Fatalf("rollback returned %v and notified %d landing successes", err, notifications)
	}
}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(context.Background(), dir, func() time.Time { return time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestStateSurvivesReopening(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	err := s.Update(context.Background(), func(tx *Tx) error {
		created, err := tx.Create(Subject{ID: "w_a", Kind: "workstream", Workstream: "w_a", State: "handed"}, map[string]string{"kind": "feature"})
		if err != nil {
			return err
		}
		_, err = tx.SetState(created, "sketched")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open(t, dir)
	err = reopened.View(context.Background(), func(r *Reader) error {
		got, err := r.Subject("w_a")
		var data map[string]string
		if err == nil {
			err = got.Decode(&data)
		}
		if err != nil || got.State != "sketched" || got.Version != 2 || data["kind"] != "feature" {
			t.Fatalf("reopened subject %+v %v %v", got, data, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAWriteFromAStaleReadIsRefused(t *testing.T) {
	s := open(t, t.TempDir())
	ctx := context.Background()
	var stale Subject
	if err := s.Update(ctx, func(tx *Tx) (err error) {
		stale, err = tx.Create(Subject{ID: "u_a", Kind: "unit", State: "ready"}, nil)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.SetState(stale, "implementing"); return err }); err != nil {
		t.Fatal(err)
	}
	err := s.Update(ctx, func(tx *Tx) error { _, err := tx.SetState(stale, "planned"); return err })
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale move = %v", err)
	}
	err = s.Update(ctx, func(tx *Tx) error {
		if _, err := tx.PutDocument("w_a", "plan.json", "{}", "architect", 0); err != nil {
			return err
		}
		_, err := tx.PutDocument("w_a", "plan.json", "{}", "owner", 0)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("edit of a revision the writer did not see = %v", err)
	}
}

func TestHistoryIsReadOnePageAtATime(t *testing.T) {
	s := open(t, t.TempDir())
	ctx := context.Background()
	if err := s.Update(ctx, func(tx *Tx) error {
		for i := range 7 {
			if err := tx.Append(Event{Workstream: "w_a", Kind: "note", Summary: string(rune('a' + i))}); err != nil {
				return err
			}
		}
		return tx.Append(Event{Workstream: "w_b", Kind: "note", Summary: "other"})
	}); err != nil {
		t.Fatal(err)
	}
	var read string
	after := int64(0)
	for pages := 0; ; pages++ {
		var page []Event
		if err := s.View(ctx, func(r *Reader) (err error) { page, err = r.History("w_a", after, 3); return }); err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			if pages != 3 {
				t.Fatalf("%d pages", pages)
			}
			break
		}
		if len(page) > 3 {
			t.Fatalf("page of %d rows", len(page))
		}
		for _, e := range page {
			read += e.Summary
			after = e.Seq
		}
	}
	if read != "abcdefg" {
		t.Fatalf("history read %q", read)
	}
}

func TestSubscribersLearnWhichScopesACommitTouched(t *testing.T) {
	s := open(t, t.TempDir())
	var seen []Change
	s.Subscribe(func(c Change) { seen = append(seen, c) })
	ctx := context.Background()
	if err := s.Update(ctx, func(tx *Tx) error {
		_, err := tx.Create(Subject{ID: "w_a", Kind: "workstream", Project: "p_a", Workgroup: "g_a", Workstream: "w_a", State: "handed"}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("refused")
	if err := s.Update(ctx, func(tx *Tx) error {
		if _, err := tx.Create(Subject{ID: "w_b", Kind: "workstream", Workstream: "w_b", State: "handed"}, nil); err != nil {
			return err
		}
		return failed
	}); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatalf("changes %+v", seen)
	}
	touched := map[string]bool{}
	for _, scope := range seen[0].Scopes {
		touched[scope] = true
	}
	if !touched["w_a"] || !touched["g_a"] || !touched["p_a"] || touched["w_b"] {
		t.Fatalf("scopes %v", seen[0].Scopes)
	}
	if err := s.View(ctx, func(r *Reader) error {
		if _, err := r.Subject("w_b"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a rolled-back subject is stored: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestATurnStoredWithoutTokenCountsIsPartialOnceItHasRun(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		attempt int
		body    string
		partial bool
	}{
		{"queued and never run", 0, `{"note":"build it"}`, false},
		{"queued again after a failure", 1, `{"error":"the session failed"}`, true},
		{"waiting on a provider limit after its first run", 0, `{"error":"no capacity","not_before":"2027-01-04T09:15:00Z"}`, true},
		{"counted, with no session yet", 0, `{"tokens":{}}`, false},
		{"counted, after a failure", 1, `{"error":"the session failed","tokens":{"output":5,"sessions":1}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, t.TempDir())
			if err := s.Update(ctx, func(tx *Tx) error {
				_, err := tx.QueueTurn(Turn{ID: "t1", Type: "implement", Role: "builder"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.write.ExecContext(ctx, `UPDATE turns SET attempt = ?, body = ? WHERE id = 't1'`, tc.attempt, tc.body); err != nil {
				t.Fatal(err)
			}
			read := func() (turn Turn) {
				t.Helper()
				if err := s.View(ctx, func(r *Reader) (err error) { turn, err = r.Turn("t1"); return }); err != nil {
					t.Fatal(err)
				}
				return turn
			}
			if got := read(); got.TokensPartial != tc.partial {
				t.Fatalf("partial = %v, want %v", got.TokensPartial, tc.partial)
			}
			if err := s.Update(ctx, func(tx *Tx) error {
				turn, err := tx.Reader().Turn("t1")
				if err != nil {
					return err
				}
				turn.Tokens = turn.Tokens.Add(Usage{Input: 3, Sessions: 1})
				return tx.SaveTurn(turn, TurnQueued)
			}); err != nil {
				t.Fatal(err)
			}
			if got := read(); got.TokensPartial != tc.partial || !got.Tokens.Reported() {
				t.Fatalf("after a save, partial = %v with tokens %+v, want partial %v with the saved tokens", got.TokensPartial, got.Tokens, tc.partial)
			}
		})
	}
}
