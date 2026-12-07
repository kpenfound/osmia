package retention_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type rig struct {
	root   config.Root
	t      *testing.T
	ctx    context.Context
	store  *state.Store
	server retention.Server
	order  state.Order
	now    time.Time
	seq    int
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	root, err := config.ResolveRoot(t.TempDir(), "")
	must(t, err)
	store, err := state.Open(ctx, root)
	must(t, err)

	_, err = store.Register(ctx, "ki_test", "test")
	must(t, err)
	order, err := store.CreateOrder(ctx, "order", "ki_test", state.Request{Text: "Explore the apps", Projects: []state.ProjectSelection{{Project: "p_web", Repository: "owner/web", SettingsRevision: 1}, {Project: "p_api", Repository: "owner/api", SettingsRevision: 1}}})
	must(t, err)
	r := &rig{root: root, t: t, ctx: ctx, store: store, order: order, now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	r.server = retention.Server{Store: store, Now: func() time.Time { return r.now }}
	t.Cleanup(func() { must(t, r.store.Close()) })
	return r
}

func (r *rig) append(e state.Event) state.Entry {
	r.t.Helper()
	r.seq++
	if e.ID == "" {
		e.ID = state.EventID(fmt.Sprint(r.seq))
	}
	e.At = r.now
	out, err := r.store.Append(r.ctx, r.order.ID, e)
	must(r.t, err)
	return out
}

func (r *rig) fact(number int, status string) {
	r.append(state.Event{Observation: &state.ExecutionObservation{Kind: "kitchen-pr-observed", Source: state.Provenance{Source: "test-github", ObservedAt: r.now}, PullRequest: &state.PullRequestFact{Repository: "owner/web", Number: number, State: status, Confirmed: true}}})
}

func (r *rig) turn() {
	r.append(state.Event{Observation: &state.ExecutionObservation{Kind: state.TurnEnded, Conversation: r.order.Conversation, Invocation: "turn", Source: state.Provenance{Source: "test-cli", ObservedAt: r.now}}})
}

func (r *rig) view() retention.Status {
	r.t.Helper()
	out, err := r.server.View(r.ctx, r.order.ID)
	must(r.t, err)
	return out
}

type cleaner struct {
	before     func()
	inspection workspace.Inspection
	failure    error
	removed    bool
}

func (c *cleaner) Cleanup(_ context.Context, _ state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	if c.before != nil {
		c.before()
	}
	if c.failure != nil {
		return c.failure
	}
	return authorize(c.inspection, func(allow bool) error {
		if c.inspection.Unpublished && !allow {
			return errors.New("discard without permission")
		}
		c.removed = true
		return nil
	})
}

func TestRetentionWaitsForAllPRsAndFinalConversation(t *testing.T) {
	r := setup(t)
	r.fact(1, "open")
	r.fact(2, "open")
	r.turn()
	r.fact(1, "merged")
	if got := r.view(); got.EligibleAt != nil || got.Unresolved != 1 {
		t.Fatalf("one PR cannot resolve order: %+v", got)
	}
	r.now = r.now.Add(time.Hour)
	r.fact(2, "closed")
	if got := r.view(); got.State != "waiting-final-turn" || got.EligibleAt != nil {
		t.Fatalf("final news lost its turn: %+v", got)
	}
	r.now = r.now.Add(time.Hour)
	r.turn()
	due := r.now.Add(7 * 24 * time.Hour)
	if got := r.view(); got.EligibleAt == nil || !got.EligibleAt.Equal(due) {
		t.Fatalf("want full week after final turn: %+v", got)
	}
	r.now = due.Add(-time.Nanosecond)
	c := &cleaner{}
	_, err := r.server.Cleanup(r.ctx, r.order.ID, c)
	if !errors.Is(err, retention.ErrHeld) || c.removed {
		t.Fatal("workspace removed before full week")
	}
	r.now = due
	c.before = func() { r.fact(1, "open") }
	got, err := r.server.Cleanup(r.ctx, r.order.ID, c)
	if !errors.Is(err, retention.ErrHeld) || c.removed || got.Unresolved != 1 {
		t.Fatalf("reopened PR raced cleanup: %+v %v", got, err)
	}
}

func TestNoPRDismissalAndWakeRestartTheFullWeek(t *testing.T) {
	r := setup(t)
	r.turn()
	r.now = r.now.Add(30 * 24 * time.Hour)
	if got := r.view(); got.EligibleAt != nil {
		t.Fatal("no-PR setup order expired")
	}
	got, err := r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "dismiss", Action: "dismiss"})
	must(t, err)
	due := r.now.Add(retention.Week)
	if got.EligibleAt == nil || !got.EligibleAt.Equal(due) {
		t.Fatalf("dismissal did not retain a full week: %+v", got)
	}
	r.now = due
	c := &cleaner{before: func() {
		r.append(state.Event{Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "One more change"}})
	}}
	got, err = r.server.Cleanup(r.ctx, r.order.ID, c)
	if !errors.Is(err, retention.ErrHeld) || c.removed || got.State != "waiting-final-turn" {
		t.Fatalf("accepted wake did not cancel cleanup: %+v %v", got, err)
	}
	entries, err := r.store.Entries(r.ctx, r.order.ID, 0)
	must(t, err)
	wake := entries[len(entries)-1].Event.ID
	r.append(state.Event{Receipt: &state.ClientReceipt{Event: wake, Conversation: r.order.Conversation, Stage: state.Submitted, Invocation: "turn", Evidence: "Observed CLI input"}})
	r.now = r.now.Add(3 * time.Hour)
	r.turn()
	got = r.view()
	if got.EligibleAt == nil || !got.EligibleAt.Equal(r.now.Add(retention.Week)) {
		t.Fatalf("wake did not restart full week: %+v", got)
	}
	if got.FinalTurn == "" {
		t.Fatal("final turn provenance absent")
	}
}

func TestCleanupRequiresExactPermissionAndDefersUninspectableWork(t *testing.T) {
	r := setup(t)
	_, err := r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "dismiss", Action: "dismiss"})
	must(t, err)
	r.now = r.now.Add(retention.Week)
	c := &cleaner{inspection: workspace.Inspection{Unpublished: true, Fingerprint: "contents-a"}}
	got, err := r.server.Cleanup(r.ctx, r.order.ID, c)
	must(t, err)
	if c.removed || got.State != "permission-required" || got.Inspection == "" {
		t.Fatalf("unpublished work lost: %+v", got)
	}
	_, err = r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "permit", Action: "allow-unpublished", Inspection: got.Inspection})
	must(t, err)
	c.inspection.Fingerprint = "contents-b"
	got, err = r.server.Cleanup(r.ctx, r.order.ID, c)
	must(t, err)
	if c.removed || got.State != "permission-required" {
		t.Fatal("stale permission discarded new work")
	}
	c.failure = errors.New("process incarnation cannot be verified")
	got, err = r.server.Cleanup(r.ctx, r.order.ID, c)
	must(t, err)
	if got.State != "deferred" || got.Reason != c.failure.Error() || c.removed {
		t.Fatalf("uncertainty not visible: %+v", got)
	}
	_, err = r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "repair", Action: "repair"})
	must(t, err)
	c.failure = nil
	_, err = r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "permit-b", Action: "allow-unpublished", Inspection: got.Inspection})
	must(t, err)
	got, err = r.server.Cleanup(r.ctx, r.order.ID, c)
	must(t, err)
	if !c.removed || got.State != "removed" {
		t.Fatalf("authorized cleanup failed: %+v", got)
	}
	view, err := r.store.View(r.ctx, r.order.ID)
	must(t, err)
	if view.Order.Request.Text != "Explore the apps" || len(view.Conversations) != 1 {
		t.Fatal("server history deleted")
	}
}

func TestRemovalInterlockSurvivesRestartAndLinksExplicitFollowUps(t *testing.T) {
	r := setup(t)
	_, err := r.server.Change(r.ctx, r.order.ID, retention.Change{Operation: "dismiss", Action: "dismiss"})
	must(t, err)
	r.now = r.now.Add(retention.Week)
	started := make(chan struct{})
	release := make(chan struct{})
	c := blockingCleaner{started: started, release: release}
	var cleanupErr error
	var wg sync.WaitGroup
	wg.Go(func() { _, cleanupErr = r.server.Cleanup(r.ctx, r.order.ID, c) })
	<-started
	accepted := make(chan error, 1)
	wg.Go(func() {
		_, err := r.store.Append(r.ctx, r.order.ID, state.Event{ID: "late-wake", At: r.now, Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "after removal"}})
		accepted <- err
	})
	close(release)
	wg.Wait()
	must(t, cleanupErr)
	if err := <-accepted; !errors.Is(err, state.ErrLocalUnavailable) {
		t.Fatalf("late wake claimed native continuation: %v", err)
	}
	next, err := r.server.FollowUp(r.ctx, r.order.ID, retention.FollowUp{Operation: "follow", Kitchen: r.order.Kitchen, Text: "Continue published work"})
	must(t, err)
	again, err := r.server.FollowUp(r.ctx, r.order.ID, retention.FollowUp{Operation: "follow", Kitchen: r.order.Kitchen, Text: "Continue published work"})
	must(t, err)
	if next.ID != again.ID || next.Request.Parent.Order != r.order.ID || next.Request.Parent.Reason != state.FollowUp || next.Conversation == r.order.Conversation {
		t.Fatal("follow-up lost its explicit provenance")
	}
}

type blockingCleaner struct {
	started chan struct{}
	release chan struct{}
}

func (c blockingCleaner) Cleanup(_ context.Context, _ state.OrderID, authorize func(workspace.Inspection, func(bool) error) error) error {
	return authorize(workspace.Inspection{Fingerprint: "clean"}, func(bool) error { close(c.started); <-c.release; return nil })
}

func TestLostDiskKeepsTranscriptPrefixAndRequiresLinkedReplacement(t *testing.T) {
	r := setup(t)
	r.append(state.Event{Message: &state.Message{Conversation: r.order.Conversation, Author: state.Chef, Text: "Uploaded response"}})
	r.fact(1, "open")
	r.append(state.Event{Retention: &state.Retention{Kind: "local-state", LocalState: "unavailable", Reason: "Local disk was lost"}})
	status := r.view()
	if status.State != "unavailable" || status.TranscriptThrough != 1 || status.Notice == "" {
		t.Fatalf("lost work called recovery: %+v", status)
	}
	_, err := r.store.Append(r.ctx, r.order.ID, state.Event{ID: "wake-lost", At: r.now, Wake: &state.Wake{Conversation: r.order.Conversation, Reason: "resume"}})
	if !errors.Is(err, state.ErrLocalUnavailable) {
		t.Fatalf("lost disk resumed: %v", err)
	}
	next, err := r.server.FollowUp(r.ctx, r.order.ID, retention.FollowUp{Operation: "replacement", Kitchen: r.order.Kitchen, Text: "Reconstruct published work"})
	must(t, err)
	if next.Request.Parent.Reason != state.LostMachine {
		t.Fatal("replacement presented as resume")
	}
	view, err := r.store.View(r.ctx, r.order.ID)
	must(t, err)
	if len(view.Conversation) != 1 || len(view.Activity) != 1 {
		t.Fatal("loss removed server evidence")
	}
}
