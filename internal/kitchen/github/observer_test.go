package github

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
)

type fakeGitHub struct {
	snapshots       map[string]pulls.PullObservation
	permissions     map[string]bool
	permissionError bool
	failure         bool
}

func (f *fakeGitHub) Find(_ context.Context, repo, headRepo, branch string) ([]pulls.PullRequest, error) {
	out := []pulls.PullRequest{}
	for _, s := range f.snapshots {
		if s.Pull.Head == branch && s.Pull.HeadRepository == headRepo {
			out = append(out, s.Pull)
		}
	}
	return out, nil
}
func (f *fakeGitHub) ObservePull(_ context.Context, repo string, number int) (pulls.PullObservation, error) {
	s := f.snapshots[key(repo, number)]
	if f.failure {
		return pulls.PullObservation{Pull: s.Pull}, errors.New("offline")
	}
	return s, nil
}
func (f *fakeGitHub) Login(context.Context) (string, error) { return "owner", nil }
func (f *fakeGitHub) CanWrite(_ context.Context, repo, login string) (bool, error) {
	if f.permissionError {
		return false, errors.New("permission unavailable")
	}
	return f.permissions[login], nil
}

const project config.ProjectID = "p_11111111111111111111111111111111"
const otherProject config.ProjectID = "p_22222222222222222222222222222222"

func setup(t *testing.T) (Observer, *fakeGitHub, state.Order) {
	t.Helper()
	ctx := context.Background()
	root, err := config.ResolveRoot(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if _, err := store.Register(ctx, "ki_test", "Kitchen"); err != nil {
		t.Fatal(err)
	}
	order, err := store.CreateOrder(ctx, "order", "ki_test", state.Request{Text: "Build both apps", Projects: []state.ProjectSelection{
		{Project: project, Repository: "https://github.com/example/web", SettingsRevision: 1},
		{Project: otherProject, Repository: "example/api", SettingsRevision: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGitHub{snapshots: map[string]pulls.PullObservation{}, permissions: map[string]bool{"writer": true}}
	for _, repo := range []string{"example/web", "example/api"} {
		f.snapshots[key(repo, 1)] = pulls.PullObservation{Pull: pulls.PullRequest{Number: 1, Head: "feature", HeadCommit: "first", HeadRepository: repo, State: "open", Draft: true}}
	}
	dir, _ := root.Kitchens()
	return Observer{Directory: dir, Store: store, GitHub: f, Now: func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }}, f, order
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func attach(t *testing.T, o Observer, order state.Order, p config.ProjectID, repo string, number int, operation string) {
	t.Helper()
	_, err := o.Change(context.Background(), order.ID, Change{Operation: operation, Pull: Identity{p, repo, number}, Reason: "This is the order's PR"})
	must(t, err)
}
func wakes(t *testing.T, o Observer, order state.Order) []state.Entry {
	t.Helper()
	entries, err := o.Store.Entries(context.Background(), order.ID, 0)
	must(t, err)
	out := []state.Entry{}
	for _, e := range entries {
		if e.Event.Wake != nil {
			out = append(out, e)
		}
	}
	return out
}
func TestKitchenPRSuggestionsCorrectionAndMultiProjectFacts(t *testing.T) {
	t.Parallel()
	o, f, order := setup(t)
	ctx := context.Background()
	_, err := o.Store.Append(ctx, order.ID, state.Event{ID: "output", At: o.now(), Message: &state.Message{Conversation: order.Conversation, Author: state.Chef, Text: "See https://github.com/example/web/pull/1 and https://github.com/stranger/other/pull/9"}})
	must(t, err)
	view, err := o.Poll(ctx, order.ID)
	must(t, err)
	if len(view.Pulls) != 1 || view.Pulls[0].Confirmed || view.Pulls[0].Head != "first" || view.Uncertain != 1 || len(wakes(t, o, order)) != 0 {
		t.Fatalf("URL established ownership: %+v", view)
	}
	suggestions, err := o.CloneSuggestions(ctx, order.Request.Projects[1], "example/api", "feature", "local-head")
	must(t, err)
	if len(suggestions) != 1 || suggestions[0].Confirmed || suggestions[0].Association.Revision != "local-head" {
		t.Fatalf("clone suggestion lost provenance: %+v", suggestions)
	}
	attach(t, o, order, project, "example/web", 1, "confirm")
	attach(t, o, order, otherProject, "example/api", 1, "manual")
	view, err = o.Poll(ctx, order.ID)
	must(t, err)
	if view.Unresolved != 2 || view.Uncertain != 0 {
		t.Fatalf("multi-project identity lost: %+v", view)
	}
	f.snapshots["example/web#2"] = pulls.PullObservation{Pull: pulls.PullRequest{Number: 2, Head: "correct", HeadCommit: "second", State: "open"}}
	change := Change{Operation: "correct", Pull: Identity{project, "example/web", 2}, Replaces: &Identity{project, "example/web", 1}, Reason: "Correct mistaken PR"}
	_, err = o.Change(ctx, order.ID, change)
	must(t, err)
	_, err = o.Change(ctx, order.ID, change)
	must(t, err)
	view, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(view.Pulls) != 3 || view.Unresolved != 2 {
		t.Fatalf("correction changed other work: %+v", view)
	}
	for _, p := range view.Pulls {
		if p.Repository == "example/web" && p.Number == 1 && !p.Detached {
			t.Fatal("old association not detached")
		}
	}
	if _, err := o.Change(ctx, order.ID, Change{Operation: "stranger", Pull: Identity{project, "stranger/other", 9}, Reason: "url"}); !errors.Is(err, ErrValidation) {
		t.Fatal("foreign repository attached")
	}
	change.Reason = "rewrite operation"
	if _, err := o.Change(ctx, order.ID, change); !errors.Is(err, state.ErrConflict) {
		t.Fatal("retry intent rewritten")
	}
}

func TestKitchenPRAuthorizedNewsDeduplicatesAcrossPollsAndReconnect(t *testing.T) {
	t.Parallel()
	o, f, order := setup(t)
	ctx := context.Background()
	attach(t, o, order, project, "example/web", 1, "attach")
	conflict := true
	snapshot := f.snapshots["example/web#1"]
	snapshot.Conflicting = &conflict
	snapshot.Checks = []pulls.Check{{ID: "run:1", Head: "first", Name: "tests", State: "failure"}, {ID: "stale", Head: "old", State: "failure"}}
	snapshot.Comments = []pulls.Comment{
		{ID: "review:writer", Author: "writer", Kind: "review", Head: "first", Text: "Fix the test", State: "CHANGES_REQUESTED"},
		{ID: "review:reader", Author: "reader", Kind: "review", Head: "first", Text: "Please change the color"},
		{ID: "owner", Author: "owner", Kind: "comment", Text: "Keep the endpoint"},
		{ID: "writer-comment", Author: "writer", Kind: "comment", Text: "General comment"},
		{ID: "old-review", Author: "writer", Kind: "review", Head: "old", Text: "For the old head"},
	}
	f.snapshots["example/web#1"] = snapshot
	_, err := o.Poll(ctx, order.ID)
	must(t, err)
	if got := len(wakes(t, o, order)); got != 4 {
		t.Fatalf("want CI, conflicts, writer review and owner message; got %d", got)
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			_, err := o.Poll(ctx, order.ID)
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	reopened := Observer{Directory: o.Directory, Store: o.Store, GitHub: f, Now: o.Now}
	view, err := reopened.Poll(ctx, order.ID)
	must(t, err)
	if len(wakes(t, o, order)) != 4 {
		t.Fatal("poll/reconnect duplicated news")
	}
	var reader state.EventID
	for _, e := range view.News {
		if e.Event.Observation.Source.Artifact == "review:reader" {
			reader = e.Event.ID
		}
	}
	if reader == "" {
		t.Fatal("reader review invisible")
	}
	request := Forward{Operation: "forward", News: reader}
	_, err = o.Forward(ctx, order.ID, request)
	must(t, err)
	_, err = o.Forward(ctx, order.ID, request)
	must(t, err)
	if len(wakes(t, o, order)) != 5 {
		t.Fatal("explicit forwarding was lost or duplicated")
	}
	for _, e := range wakes(t, o, order) {
		if e.Event.Wake.Conversation != order.Conversation {
			t.Fatal("wake replaced the chef")
		}
	}
}

func TestKitchenPRNewHeadRequiresFreshCIEvidenceAndPermission(t *testing.T) {
	t.Parallel()
	o, f, order := setup(t)
	ctx := context.Background()
	attach(t, o, order, project, "example/web", 1, "attach")
	snapshot := f.snapshots["example/web#1"]
	snapshot.Checks = []pulls.Check{{ID: "failed", Head: "first", Name: "test", State: "failure"}}
	f.snapshots["example/web#1"] = snapshot
	_, err := o.Poll(ctx, order.ID)
	must(t, err)
	snapshot.Pull.HeadCommit = "next"
	f.snapshots["example/web#1"] = snapshot
	f.failure = true
	view, err := o.Poll(ctx, order.ID)
	must(t, err)
	if view.Pulls[0].Head != "next" || view.Pulls[0].Details != nil || view.Uncertain != 1 || len(wakes(t, o, order)) != 1 {
		t.Fatalf("stale CI survived changed head: %+v", view)
	}
	f.failure = false
	snapshot.Comments = []pulls.Comment{{ID: "unknown-permission", Author: "writer", Kind: "review", Head: "next", Text: "Fix", State: "CHANGES_REQUESTED"}}
	f.snapshots["example/web#1"] = snapshot
	f.permissionError = true
	view, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(view.Pulls[0].Details.Checks) != 0 || len(wakes(t, o, order)) != 1 || view.Pulls[0].Authorization["unknown-permission"] != "unknown" {
		t.Fatal("stale CI or unknown authority woke chef")
	}
	f.permissionError = false
	_, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(wakes(t, o, order)) != 2 {
		t.Fatal("authorized review not retried")
	}
	snapshot.Checks = []pulls.Check{{ID: "fresh", Head: "next", State: "failure", Name: "tests"}}
	f.snapshots["example/web#1"] = snapshot
	_, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(wakes(t, o, order)) != 3 {
		t.Fatal("fresh-head failure not delivered")
	}
}

func TestKitchenPRResolutionKeepsOtherWorkAndConversationActive(t *testing.T) {
	t.Parallel()
	o, f, order := setup(t)
	ctx := context.Background()
	attach(t, o, order, project, "example/web", 1, "web")
	attach(t, o, order, otherProject, "example/api", 1, "api")
	snapshot := f.snapshots["example/web#1"]
	snapshot.Comments = []pulls.Comment{{ID: "approved", Author: "writer", Kind: "review", Head: "first", Text: "Done, everything is complete", State: "APPROVED"}}
	snapshot.Pull.Draft = false
	f.snapshots["example/web#1"] = snapshot
	view, err := o.Poll(ctx, order.ID)
	must(t, err)
	if view.Unresolved != 2 {
		t.Fatal("ready or review text resolved work")
	}
	snapshot.Pull.State, snapshot.Pull.Merged = "closed", true
	f.snapshots["example/web#1"] = snapshot
	view, err = o.Poll(ctx, order.ID)
	must(t, err)
	if view.Unresolved != 1 {
		t.Fatal("one resolution ended all associated work")
	}
	retained, err := o.Store.View(ctx, order.ID)
	must(t, err)
	if len(retained.Conversations) != 1 || len(retained.Retention) != 0 {
		t.Fatal("observation retired chef")
	}
	count := len(wakes(t, o, order))
	_, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(wakes(t, o, order)) != count {
		t.Fatal("resolution duplicated")
	}
	snapshot.Pull.State, snapshot.Pull.Merged = "open", false
	f.snapshots["example/web#1"] = snapshot
	view, err = o.Poll(ctx, order.ID)
	must(t, err)
	if view.Unresolved != 2 {
		t.Fatal("reopen lost unresolved work")
	}
}

func TestKitchenPRPendingNewsReconcilesAgainstCurrentAssociationAndHead(t *testing.T) {
	t.Parallel()
	o, f, order := setup(t)
	ctx := context.Background()
	attach(t, o, order, project, "example/web", 1, "attach")
	snapshot := f.snapshots["example/web#1"]
	snapshot.Checks = []pulls.Check{{ID: "old-run", Head: "first", State: "failure"}}
	f.snapshots["example/web#1"] = snapshot
	view, err := o.View(ctx, order.ID)
	must(t, err)
	must(t, o.pollPull(ctx, order.ID, view.Pulls[0]))
	if len(wakes(t, o, order)) != 0 {
		t.Fatal("test must interrupt before enqueue")
	}
	snapshot.Pull.HeadCommit = "next"
	f.snapshots["example/web#1"] = snapshot
	_, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(wakes(t, o, order)) != 0 {
		t.Fatal("interrupted stale CI woke new head")
	}
	snapshot.Checks = []pulls.Check{{ID: "next-run", Head: "next", State: "failure"}}
	f.snapshots["example/web#1"] = snapshot
	view, err = o.View(ctx, order.ID)
	must(t, err)
	must(t, o.pollPull(ctx, order.ID, view.Pulls[0]))
	_, err = o.Change(ctx, order.ID, Change{Operation: "detach", Pull: Identity{project, "example/web", 1}, Detach: true, Reason: "This PR belongs to another order"})
	must(t, err)
	_, err = o.Poll(ctx, order.ID)
	must(t, err)
	if len(wakes(t, o, order)) != 0 {
		t.Fatal("interrupted news ignored owner correction")
	}
}
