package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

type fixture struct {
	t       *testing.T
	store   *store.Store
	core    *Core
	now     time.Time
	ran     []string
	settled bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, now: time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC), settled: true}
	s, err := store.Open(context.Background(), t.TempDir(), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f.store = s
	f.core = New(machine.Spine())
	record := func(name machine.Entry) Effect {
		return func(_ *store.Tx, in Entered) error {
			f.ran = append(f.ran, string(name)+":"+in.Note)
			return nil
		}
	}
	for _, m := range f.core.Table.Moves() {
		if m.Entry != "" {
			f.core.On(m.Entry, record(m.Entry))
		}
		for _, r := range m.Requires {
			f.core.Require(r, func(*store.Reader, store.Subject) (bool, string, error) { return true, "", nil })
		}
	}
	for _, kind := range f.core.Table.DecisionKinds() {
		spec, _ := f.core.Table.Decision(kind)
		for _, o := range spec.Options {
			if o.Effect.Run != "" {
				f.core.On(o.Effect.Run, record(o.Effect.Run))
			}
		}
	}
	f.core.Require(machine.BuildSettled, func(*store.Reader, store.Subject) (bool, string, error) {
		return f.settled, "two units are still in flight", nil
	})
	if err := f.core.Ready(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) update(fn func(*store.Tx) error) error {
	f.t.Helper()
	return f.store.Update(context.Background(), fn)
}

func (f *fixture) must(fn func(*store.Tx) error) {
	f.t.Helper()
	if err := f.update(fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) workstream(state machine.State) store.Subject {
	f.t.Helper()
	var s store.Subject
	path := map[machine.State][]machine.State{
		machine.Handed:    nil,
		machine.InShed:    {machine.Sketched, machine.InShed},
		machine.Building:  {machine.Sketched, machine.InShed, machine.Ratified, machine.Building},
		machine.Assembled: {machine.Sketched, machine.InShed, machine.Ratified, machine.Building, machine.Assembled},
	}[state]
	f.must(func(tx *store.Tx) error {
		id := NewID("w")
		var err error
		s, err = f.core.Create(tx, store.Subject{ID: id, Kind: string(machine.Workstream), Project: "p_one", Workgroup: "g_one", Workstream: id, Name: "resumable uploads", State: string(machine.Handed)}, nil, OwnerActor, "")
		if err != nil {
			return err
		}
		for _, to := range path {
			actor := ServiceActor("test")
			if to == machine.Ratified {
				actor = OwnerActor
			}
			if s, err = f.core.Transition(tx, s.ID, to, actor, ""); err != nil {
				return err
			}
		}
		return nil
	})
	f.ran = nil
	return s
}

func (f *fixture) subject(id string) store.Subject {
	f.t.Helper()
	var s store.Subject
	if err := f.store.View(context.Background(), func(r *store.Reader) (err error) { s, err = r.Subject(id); return }); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) open() []store.Decision {
	f.t.Helper()
	var out []store.Decision
	if err := f.store.View(context.Background(), func(r *store.Reader) (err error) { out, err = r.OpenDecisions(); return }); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) blocked(s store.Subject) string {
	f.t.Helper()
	var why string
	if err := f.store.View(context.Background(), func(r *store.Reader) (err error) { why, err = f.core.Blocked(r, s); return }); err != nil {
		f.t.Fatal(err)
	}
	return why
}

func (f *fixture) history(scope string) []store.Event {
	f.t.Helper()
	var out []store.Event
	if err := f.store.View(context.Background(), func(r *store.Reader) (err error) { out, err = r.History(scope, 0, 0); return }); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestABlockedSubjectHasACardUntilItIsAnswered(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.Building)
	var d store.Decision
	f.must(func(tx *store.Tx) (err error) {
		d, err = f.core.Open(tx, Ask{Kind: machine.Question, Subject: w.ID, Question: "Should resumed uploads keep the original chunk size?", Asker: "builder-upload"})
		return
	})
	if why := f.blocked(w); !strings.Contains(why, "manager") {
		t.Fatalf("blocked = %q", why)
	}
	if open := f.open(); len(open) != 1 || open[0].ID != d.ID || open[0].Answerer != "manager" {
		t.Fatalf("open decisions %+v", open)
	}
	f.must(func(tx *store.Tx) error {
		_, err := f.core.Pass(tx, d.ID, machine.AnswerManager, "this changes the upload contract", "Keep the original size", "")
		return err
	})
	open := f.open()
	if len(open) != 1 || open[0].Answerer != "owner" || open[0].Recommendation != "Keep the original size" {
		t.Fatalf("passed decision %+v", open)
	}
	if f.blocked(w) == "" {
		t.Fatal("a passed decision still blocks its subject")
	}
	f.must(func(tx *store.Tx) error {
		return f.core.Answer(tx, d.ID, machine.AnswerOwner, "answer", "Keep the original size.", 0)
	})
	if why := f.blocked(w); why != "" {
		t.Fatalf("still blocked: %s", why)
	}
	if len(f.open()) != 0 || len(f.ran) != 1 || f.ran[0] != "answer-asker:Keep the original size." {
		t.Fatalf("open %v effects %v", f.open(), f.ran)
	}
}

func TestOpeningTheSameQuestionTwiceKeepsOneCard(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.Building)
	ask := Ask{Kind: machine.Question, Subject: w.ID, Question: "Which bucket?", Asker: "builder-upload"}
	f.must(func(tx *store.Tx) error {
		first, err := f.core.Open(tx, ask)
		if err != nil {
			return err
		}
		second, err := f.core.Open(tx, ask)
		if err == nil && second.ID != first.ID {
			t.Fatalf("second card %s beside %s", second.ID, first.ID)
		}
		return err
	})
	if len(f.open()) != 1 {
		t.Fatalf("open decisions %+v", f.open())
	}
}

func TestARefusedMoveChangesNothingAndSaysWhy(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.InShed)
	before := len(f.history(w.ID))
	err := f.update(func(tx *store.Tx) error {
		_, err := f.core.Transition(tx, w.ID, machine.Ratified, ManagerActor, "looks fine")
		return err
	})
	var refused *Refused
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "not open to the manager") {
		t.Fatalf("ratify by the manager = %v", err)
	}
	if got := f.subject(w.ID); got.State != string(machine.InShed) || got.Version != w.Version {
		t.Fatalf("subject changed: %+v", got)
	}
	if len(f.history(w.ID)) != before || len(f.ran) != 0 {
		t.Fatal("a refused move left a history row or ran an effect")
	}

	built := f.workstream(machine.Building)
	f.settled = false
	err = f.update(func(tx *store.Tx) error {
		_, err := f.core.Transition(tx, built.ID, machine.Assembled, ManagerActor, "")
		return err
	})
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "stays building") || !strings.Contains(refused.Reason, "two units are still in flight") {
		t.Fatalf("assemble with units in flight = %v", err)
	}
}

func TestTheManagerRestartsAnyStageItMayLeave(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.Building)
	f.must(func(tx *store.Tx) error {
		_, err := f.core.Transition(tx, w.ID, machine.Building, ManagerActor, "the build stopped after a restart")
		return err
	})
	if got := f.subject(w.ID); got.State != string(machine.Building) || got.Version != w.Version+1 {
		t.Fatalf("restart = %+v", got)
	}
	if len(f.ran) != 1 || f.ran[0] != "build:the build stopped after a restart" {
		t.Fatalf("effects %v", f.ran)
	}
}

func TestAMoveVoidsTheSubjectsDecisionsExceptThoseThatSurvive(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.Building)
	f.must(func(tx *store.Tx) error {
		if _, err := f.core.Open(tx, Ask{Kind: machine.Question, Subject: w.ID, Question: "Which bucket?", Asker: "builder"}); err != nil {
			return err
		}
		_, err := f.core.Open(tx, Ask{Kind: machine.OwnerQuestion, Subject: w.ID, Question: "May this slip a week?"})
		return err
	})
	f.must(func(tx *store.Tx) error {
		_, err := f.core.Transition(tx, w.ID, machine.Assembled, ServiceActor("build"), "")
		return err
	})
	open := f.open()
	if len(open) != 1 || open[0].Kind != string(machine.OwnerQuestion) {
		t.Fatalf("open after the move %+v", open)
	}
}

func TestAWithdrawnDecisionIsVoidAndItsSubjectStaysWhereItIs(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.Building)
	var d store.Decision
	f.must(func(tx *store.Tx) (err error) {
		d, err = f.core.Open(tx, Ask{Kind: machine.ChecksMissing, Subject: w.ID, Question: "No check results arrived for push 2."})
		return
	})
	f.must(func(tx *store.Tx) error { return f.core.Withdraw(tx, d.ID, "the check results arrived") })
	if open := f.open(); len(open) != 0 {
		t.Fatalf("open after the withdrawal %+v", open)
	}
	if s := f.subject(w.ID); s.State != string(machine.Building) {
		t.Fatalf("the workstream moved to %s", s.State)
	}
	var void []store.Event
	for _, e := range f.history(w.ID) {
		if e.Kind == "decision-void" {
			void = append(void, e)
		}
	}
	if len(void) != 1 || !strings.Contains(void[0].Summary, "the check results arrived") || !strings.Contains(string(void[0].Body), d.ID) {
		t.Fatalf("void events %+v", void)
	}
	var refused *Refused
	if err := f.update(func(tx *store.Tx) error { return f.core.Withdraw(tx, d.ID, "again") }); !errors.As(err, &refused) || !strings.Contains(refused.Reason, "already void") {
		t.Fatalf("withdrawing a void decision = %v", err)
	}

	var answered store.Decision
	f.must(func(tx *store.Tx) (err error) {
		answered, err = f.core.Open(tx, Ask{Kind: machine.ChecksMissing, Subject: w.ID, Question: "No check results arrived for push 3."})
		return
	})
	f.must(func(tx *store.Tx) error { return f.core.Answer(tx, answered.ID, machine.AnswerManager, "wait", "", 0) })
	if err := f.update(func(tx *store.Tx) error { return f.core.Withdraw(tx, answered.ID, "moot") }); !errors.As(err, &refused) || !strings.Contains(refused.Reason, "already answered") {
		t.Fatalf("withdrawing an answered decision = %v", err)
	}
}

func TestOnlyTheRightAnswererPicksAnOption(t *testing.T) {
	f := newFixture(t)
	w := f.workstream(machine.Assembled)
	var d store.Decision
	f.must(func(tx *store.Tx) (err error) {
		d, err = f.core.Open(tx, Ask{Kind: machine.ChecksMissing, Subject: w.ID, Question: "No check results arrived for push 2."})
		return
	})
	var refused *Refused
	err := f.update(func(tx *store.Tx) error {
		return f.core.Answer(tx, d.ID, machine.AnswerManager, "continue", "", 0)
	})
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "owner's to pick") {
		t.Fatalf("manager continues without checks = %v", err)
	}
	err = f.update(func(tx *store.Tx) error {
		return f.core.Answer(tx, d.ID, machine.AnswerJev, "wait", "", 0.99)
	})
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "waits on the manager") {
		t.Fatalf("Jev answers a decision that waits on the manager = %v", err)
	}
	f.must(func(tx *store.Tx) error {
		return f.core.Answer(tx, d.ID, machine.AnswerOwner, "continue", "", 0)
	})
	if len(f.ran) != 1 || f.ran[0] != "continue-without-checks:" {
		t.Fatalf("effects %v", f.ran)
	}
	err = f.update(func(tx *store.Tx) error {
		return f.core.Answer(tx, d.ID, machine.AnswerOwner, "wait", "", 0)
	})
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "already answered") {
		t.Fatalf("second answer = %v", err)
	}
}

func TestAStalledSubjectGetsOneDecisionWhoseAnswerMovesIt(t *testing.T) {
	f := newFixture(t)
	idle := f.workstream(machine.Building)
	busy := f.workstream(machine.Building)
	waiting := f.workstream(machine.Building)
	f.must(func(tx *store.Tx) error {
		if _, err := tx.QueueTurn(store.Turn{ID: NewID("t"), Subject: busy.ID, Workstream: busy.ID, Type: "manage", Role: "manager", Thread: "manager"}); err != nil {
			return err
		}
		return tx.SetWait(waiting, f.now.Add(10*time.Minute), "pull request poll")
	})
	for range 2 {
		f.must(func(tx *store.Tx) error {
			_, _, err := f.core.Sweep(tx, f.now)
			return err
		})
	}
	open := f.open()
	if len(open) != 1 || open[0].Kind != string(machine.Stalled) || open[0].Subject != idle.ID || open[0].Answerer != "manager" {
		t.Fatalf("stalled decisions %+v", open)
	}
	var owner, manager []string
	for _, o := range open[0].Options {
		if o.Needs == "owner" {
			owner = append(owner, o.Move)
		} else {
			manager = append(manager, o.Move)
		}
	}
	if strings.Join(manager, ",") != "building,assembled" || strings.Join(owner, ",") != "gone" {
		t.Fatalf("manager moves %v owner moves %v", manager, owner)
	}
	f.must(func(tx *store.Tx) error {
		return f.core.Answer(tx, open[0].ID, machine.AnswerManager, "move:building", "start the build again", 0)
	})
	if got := f.subject(idle.ID); got.Version != idle.Version+1 || len(f.ran) != 1 || f.ran[0] != "build:start the build again" {
		t.Fatalf("subject %+v effects %v", got, f.ran)
	}
	if len(f.open()) != 0 {
		t.Fatalf("still open %+v", f.open())
	}
}

func TestAStalledDecisionIsWithdrawnOnceSomethingMovesItsSubjectAgain(t *testing.T) {
	f := newFixture(t)
	dependent := ""
	f.core.Liveness(machine.Workstream, func(_ *store.Reader, s store.Subject) (machine.Liveness, error) {
		return machine.Liveness{Dependency: s.ID == dependent}, nil
	})
	waiter := f.workstream(machine.Building)
	resumed := f.workstream(machine.Building)
	stuck := f.workstream(machine.Building)
	sweep := func() {
		f.must(func(tx *store.Tx) error {
			_, _, err := f.core.Sweep(tx, f.now)
			return err
		})
	}
	sweep()
	if open := f.open(); len(open) != 3 {
		t.Fatalf("three idle workstreams have %d stalled decisions: %+v", len(open), open)
	}
	dependent = waiter.ID
	f.must(func(tx *store.Tx) error {
		_, err := tx.QueueTurn(store.Turn{ID: NewID("t"), Subject: resumed.ID, Workstream: resumed.ID, Type: "manage", Role: "manager", Thread: "manager"})
		return err
	})
	sweep()
	sweep()
	open := f.open()
	if len(open) != 1 || open[0].Subject != stuck.ID || open[0].Kind != string(machine.Stalled) {
		t.Fatalf("after two workstreams moved again, open decisions are %+v, want the stuck one's alone", open)
	}
}

func TestADecisionTheManagerLeavesReachesTheOwner(t *testing.T) {
	f := newFixture(t)
	f.core.StallAfter = 45 * time.Minute
	w := f.workstream(machine.Building)
	f.must(func(tx *store.Tx) error {
		_, err := f.core.Open(tx, Ask{Kind: machine.Question, Subject: w.ID, Question: "Which bucket?", Asker: "builder"})
		return err
	})
	sweep := func() (passed int) {
		f.must(func(tx *store.Tx) (err error) { _, passed, err = f.core.Sweep(tx, f.now); return })
		return
	}
	f.now = f.now.Add(44 * time.Minute)
	if sweep() != 0 || f.open()[0].Answerer != "manager" {
		t.Fatal("passed before the window ended")
	}
	f.now = f.now.Add(2 * time.Minute)
	if sweep() != 1 || f.open()[0].Answerer != "owner" {
		t.Fatalf("after the window: %+v", f.open())
	}
	f.now = f.now.Add(2 * time.Hour)
	if sweep() != 0 || len(f.open()) != 1 {
		t.Fatal("a decision that waits on the owner stays where it is")
	}
}

func TestForgettingAWorkstreamLeavesOnlyItsQueuedPosts(t *testing.T) {
	f := newFixture(t)
	gone := f.workstream(machine.Building)
	kept := f.workstream(machine.Building)
	ref, err := f.store.PutBlob(gone.ID, []byte("the builder's prompt"))
	if err != nil {
		t.Fatal(err)
	}
	f.must(func(tx *store.Tx) error {
		if _, err := f.core.Open(tx, Ask{Kind: machine.Question, Subject: gone.ID, Question: "Which bucket?", Asker: "builder"}); err != nil {
			return err
		}
		if _, err := tx.QueueTurn(store.Turn{ID: NewID("t"), Subject: gone.ID, Workstream: gone.ID, Type: "implement", Role: "builder", Thread: "builder-a", Request: ref}); err != nil {
			return err
		}
		if _, err := tx.PutDocument(gone.ID, "spec.md", "# Spec", "architect", 0); err != nil {
			return err
		}
		return tx.Enqueue("p_one", "owner", map[string]string{"ruling": "Keep the original size."})
	})
	f.must(func(tx *store.Tx) error {
		_, err := f.core.Transition(tx, gone.ID, machine.Gone, OwnerActor, "")
		if err != nil {
			return err
		}
		return tx.Forget(gone.ID)
	})
	if err := f.store.RemoveBlobs(gone.ID); err != nil {
		t.Fatal(err)
	}
	err = f.store.View(context.Background(), func(r *store.Reader) error {
		if _, err := r.Subject(gone.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("subject after forget: %v", err)
		}
		if _, err := r.Document(gone.ID, "spec.md", 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("document after forget: %v", err)
		}
		turns, _ := r.ActiveTurns()
		history, _ := r.History(gone.ID, 0, 0)
		decisions, _ := r.OpenDecisions()
		if len(turns)+len(history)+len(decisions) != 0 {
			t.Fatalf("left behind: %d turns, %d history rows, %d decisions", len(turns), len(history), len(decisions))
		}
		posts, err := r.DuePosts(f.now, 10)
		if err != nil || len(posts) != 1 || !strings.Contains(string(posts[0].Payload), "Keep the original size.") {
			t.Fatalf("queued posts %+v %v", posts, err)
		}
		if _, err := r.Subject(kept.ID); err != nil {
			t.Fatalf("another workstream was removed: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Blob(ref); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("blob after forget: %v", err)
	}
}
