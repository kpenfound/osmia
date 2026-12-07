package kitchenjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/browsertest"
	kgithub "github.com/kpenfound/osmia/internal/kitchen/github"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/kitchenfixture"
)

type retentionRemote struct {
	kitchenfixture.Remote
	mu    sync.Mutex
	pulls map[string]pulls.PullObservation
}

func (r *retentionRemote) set(repository string, p pulls.PullRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fmt.Sprintf("%s#%d", repository, p.Number)
	observation := r.pulls[key]
	if p.State == "closed" && observation.Pull.State != "closed" {
		at := time.Now().UTC()
		observation.ClosedAt = &at
	}
	observation.Pull = p
	r.pulls[key] = observation
}

func (r *retentionRemote) ObservePull(_ context.Context, repository string, number int) (pulls.PullObservation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pulls[fmt.Sprintf("%s#%d", repository, number)]
	if !ok {
		return pulls.PullObservation{}, fmt.Errorf("controlled PR unavailable")
	}
	return p, nil
}

func retained(t *testing.T, f *kitchenfixture.Rig, order state.Order) retention.Status {
	t.Helper()
	status, err := f.C.KitchenOrderRetention(context.Background(), order.ID)
	fixturekit.Must(t, err)
	return status
}

func awaitRetention(t *testing.T, f *kitchenfixture.Rig, order state.Order, matches func(retention.Status) bool) retention.Status {
	t.Helper()
	var status retention.Status
	kitchenfixture.Await(t, "retention state", func() bool {
		status = retained(t, f, order)
		return matches(status)
	}, func() string { b, _ := json.Marshal(status); return string(b) + "\n" + f.Output.String() })
	return status
}

func awaitWeek(t *testing.T, f *kitchenfixture.Rig, order state.Order) retention.Status {
	t.Helper()
	status := awaitRetention(t, f, order, func(s retention.Status) bool { return s.State == "retaining" && s.EligibleAt != nil })
	view, err := f.C.KitchenOrder(context.Background(), order.ID)
	fixturekit.Must(t, err)
	var final time.Time
	for _, entry := range view.Conversation {
		if entry.Event.ID == status.FinalTurn {
			final = entry.Event.At
		}
	}
	if final.IsZero() || !status.EligibleAt.Equal(final.Add(7*24*time.Hour)) {
		t.Fatalf("deadline must be exactly seven days after final observed turn: %+v, turn %v", status, final)
	}
	return status
}

func attachRetentionPull(t *testing.T, f *kitchenfixture.Rig, remote *retentionRemote, order state.Order, clone int, number int) (kgithub.Identity, pulls.PullRequest) {
	t.Helper()
	record := f.Record(t, order.ID)
	c := record.Workspace.Clones[clone]
	head := strings.TrimSpace(fixturekit.DemoGit(t, f.Home, "-C", c.Directory, "rev-parse", "HEAD"))
	p := pulls.PullRequest{Number: number, URL: fmt.Sprintf("https://github.com/%s/pull/%d", c.Selection.Repository, number),
		State: "open", Head: c.Branch, HeadCommit: head, HeadRepository: c.Selection.Repository}
	remote.set(c.Selection.Repository, p)
	id := kgithub.Identity{Project: c.Selection.Project, Repository: c.Selection.Repository, Number: number}
	_, err := f.C.ChangeKitchenPull(context.Background(), order.ID, kgithub.Change{Operation: fmt.Sprintf("attach-%d", number), Pull: id, Reason: "Owner confirms associated work."})
	fixturekit.Must(t, err)
	_, err = f.C.PollKitchenPulls(context.Background(), order.ID)
	fixturekit.Must(t, err)
	return id, p
}

func pollResolution(t *testing.T, f *kitchenfixture.Rig, remote *retentionRemote, order state.Order, id kgithub.Identity, p pulls.PullRequest) {
	t.Helper()
	remote.set(id.Repository, p)
	_, err := f.C.PollKitchenPulls(context.Background(), order.ID)
	fixturekit.Must(t, err)
}

func keepFile(t *testing.T, path, text string) {
	t.Helper()
	b, err := os.ReadFile(path)
	fixturekit.Must(t, err)
	if string(b) != text {
		t.Fatalf("cleanup changed retained file %s: %q", path, b)
	}
}

func localProcess(t *testing.T, directory string) *kr.Child {
	t.Helper()
	command := exec.Command("sleep", "300")
	command.Dir = directory
	child, _, err := kr.StartProcess(command, t.TempDir())
	fixturekit.Must(t, err)
	t.Cleanup(func() { _, _ = kr.Interrupt(child.Process); _ = child.Wait() })
	return child
}

func TestKitchenResolutionWakeAndProtectedClientCleanup(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var offset atomic.Int64
			remote := &retentionRemote{pulls: map[string]pulls.PullObservation{}}
			f := kitchenfixture.New(t, backend, func(o *service.Options) {
				o.Reconciliation.Now = func() time.Time { return time.Now().UTC().Add(time.Duration(offset.Load())) }
				o.KitchenPulls = remote
			})
			remote.Remote.Home = f.Home
			gitPath := filepath.Join(f.Bin, "git")
			script, err := os.ReadFile(gitPath)
			fixturekit.Must(t, err)
			gate := filepath.Join(filepath.Dir(f.Directory), "cleanup-fetch")
			quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
			block := "if [ -f " + quote(gate) + " ]; then\nfor arg in \"$@\"; do\nif [ \"$arg\" = fetch ]; then\ntouch " + quote(gate+".entered") + "\nwhile [ ! -f " + quote(gate+".release") + " ]; do sleep 0.02; done\nfi\ndone\nfi\n"
			kitchenfixture.Put(t, gitPath, strings.Replace(string(script), "#!/bin/sh\n", "#!/bin/sh\n"+block, 1), 0700)
			f.Start(t)
			f.Connected(t)
			f.ReleaseSupplier(t)
			order := pinDesign(t, f)
			awaitTurn(t, f, order, 1)
			initial := f.Record(t, order.ID)
			id1, p1 := attachRetentionPull(t, f, remote, order, 0, 7)
			id2, p2 := attachRetentionPull(t, f, remote, order, 1, 8)
			p1.State, p1.Merged = "closed", true
			pollResolution(t, f, remote, order, id1, p1)
			awaitTurn(t, f, order, 2)
			if s := retained(t, f, order); s.Unresolved != 1 || s.EligibleAt != nil {
				t.Fatalf("one resolved PR started final cleanup: %+v", s)
			}
			turnGate := filepath.Join(f.Home, "turn-gate")
			kitchenfixture.Put(t, turnGate, "hold final turn", 0600)
			t.Cleanup(func() { kitchenfixture.Put(t, turnGate+".release", "release", 0600) })
			p2.State = "closed"
			pollResolution(t, f, remote, order, id2, p2)
			kitchenfixture.Await(t, "final resolution news reached CLI", func() bool { _, err := os.Stat(turnGate + ".entered"); return err == nil }, f.Output.String)
			if s := retained(t, f, order); s.State != "waiting-final-turn" || s.Unresolved != 0 || s.EligibleAt != nil {
				t.Fatalf("all PRs resolved but final conversation work was bypassed: %+v", s)
			}
			kitchenfixture.Put(t, turnGate+".release", "release", 0600)
			awaitTurn(t, f, order, 3)
			first := awaitWeek(t, f, order)
			_, err = f.C.PollKitchenPulls(ctx, order.ID)
			fixturekit.Must(t, err)
			if s := retained(t, f, order); !s.EligibleAt.Equal(*first.EligibleAt) || s.FinalTurn != first.FinalTurn {
				t.Fatal("repeated resolution observation moved the deadline")
			}

			kitchenfixture.Put(t, gate, "block", 0600)
			t.Cleanup(func() { kitchenfixture.Put(t, gate+".release", "release", 0600) })
			offset.Store(int64(8 * 24 * time.Hour))
			kitchenfixture.Await(t, "client cleanup inspecting Git", func() bool { _, err := os.Stat(gate + ".entered"); return err == nil }, f.Output.String)
			wake, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "retention-wake", Conversation: order.Conversation, Kind: "message", Text: "Record the final review lesson."})
			fixturekit.Must(t, err)
			if s := retained(t, f, order); s.EligibleAt != nil || s.State != "waiting-final-turn" {
				t.Fatalf("accepted concurrent wake did not cancel cleanup: %+v", s)
			}
			offset.Store(0)
			kitchenfixture.Put(t, gate+".release", "release", 0600)
			awaitTurn(t, f, order, 4)
			next := awaitWeek(t, f, order)
			after := f.Record(t, order.ID)
			if after.RemovalStarted || after.NativeSession != initial.NativeSession || after.Workspace.Directory != initial.Workspace.Directory || !next.EligibleAt.After(*first.EligibleAt) {
				t.Fatalf("retention wake failed to preserve chef and restart full week: %+v", next)
			}
			deliveries, err := f.C.KitchenDelivery(ctx, order.ID)
			fixturekit.Must(t, err)
			if !slices.ContainsFunc(deliveries.Deliveries, func(d recovery.Delivery) bool {
				return d.Event == wake.Entry.Event.ID && d.SubmittedAt != nil && d.UncertainAt == nil
			}) {
				t.Fatal("retention wake did not reach the conversation")
			}

			p2.State = "open"
			pollResolution(t, f, remote, order, id2, p2)
			awaitTurn(t, f, order, 5)
			if s := retained(t, f, order); s.EligibleAt != nil || s.Unresolved != 1 {
				t.Fatalf("reopened PR permitted removal: %+v", s)
			}
			p2.State = "closed"
			pollResolution(t, f, remote, order, id2, p2)
			awaitWeek(t, f, order)
			id3, p3 := attachRetentionPull(t, f, remote, order, 1, 9)
			if s := retained(t, f, order); s.EligibleAt != nil || s.Unresolved != 1 {
				t.Fatalf("new unresolved PR permitted removal: %+v", s)
			}
			p3.State = "closed"
			pollResolution(t, f, remote, order, id3, p3)
			awaitWeek(t, f, order)

			record := f.Record(t, order.ID)
			dirty := filepath.Join(record.Workspace.Clones[1].Directory, "unpublished.txt")
			kitchenfixture.Put(t, dirty, "owner work\n", 0600)
			note := filepath.Join(f.Home, "notes", "cleanup-lesson.md")
			kitchenfixture.Put(t, note, "shared lesson\n", 0600)
			unrelated := localProcess(t, t.TempDir())
			unknown := localProcess(t, record.Workspace.Directory)
			offset.Store(int64(8 * 24 * time.Hour))
			awaitRetention(t, f, order, func(s retention.Status) bool {
				return s.State == "deferred" && strings.Contains(s.Reason, "unverified process")
			})
			if kr.Inspect(unknown.Process) != kr.Owned || kr.Inspect(unrelated.Process) != kr.Owned {
				t.Fatal("uncertain cleanup signalled a process")
			}
			_, err = kr.Interrupt(unknown.Process)
			fixturekit.Must(t, err)
			unknown.Wait()
			metadata := filepath.Join(record.Workspace.Clones[1].Directory, ".git")
			fixturekit.Must(t, os.Rename(metadata, metadata+".unavailable"))
			awaitRetention(t, f, order, func(s retention.Status) bool {
				return s.State == "deferred" && strings.Contains(s.Reason, "clone is unavailable or uninspectable")
			})
			keepFile(t, dirty, "owner work\n")
			fixturekit.Must(t, os.Rename(metadata+".unavailable", metadata))
			permission := awaitRetention(t, f, order, func(s retention.Status) bool { return s.State == "permission-required" && s.Inspection != "" })
			keepFile(t, dirty, "owner work\n")
			if f.Record(t, order.ID).RemovalStarted {
				t.Fatal("client began deleting unpublished work without consent")
			}
			f.Stop(t)
			kitchenfixture.Put(t, dirty, "owner work edited after inspection\n", 0600)
			_, err = f.C.RetainKitchenOrder(ctx, order.ID, retention.Change{Operation: "stale-discard-permission", Action: "allow-unpublished", Inspection: permission.Inspection})
			fixturekit.Must(t, err)
			f.Start(t)
			fresh := awaitRetention(t, f, order, func(s retention.Status) bool {
				return s.State == "permission-required" && s.Inspection != permission.Inspection
			})
			keepFile(t, dirty, "owner work edited after inspection\n")
			_, err = f.C.RetainKitchenOrder(ctx, order.ID, retention.Change{Operation: "discard-inspected-work", Action: "allow-unpublished", Inspection: fresh.Inspection})
			fixturekit.Must(t, err)
			awaitRetention(t, f, order, func(s retention.Status) bool { return s.State == "removed" })
			if _, err := os.Stat(record.Workspace.Directory); !os.IsNotExist(err) || !f.Record(t, order.ID).Removed {
				t.Fatal("server removal did not correspond to confirmed local removal")
			}
			keepFile(t, note, "shared lesson\n")
			if kr.Inspect(unrelated.Process) != kr.Owned {
				t.Fatal("eligible cleanup interrupted unrelated work")
			}
			view, err := f.C.KitchenOrder(ctx, order.ID)
			fixturekit.Must(t, err)
			if countTurns(view) < 7 || len(view.Conversation) == 0 {
				t.Fatal("cleanup removed the server conversation")
			}
			f.Stop(t)
			_, err = f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "removed-reply", Conversation: order.Conversation, Kind: "message", Text: "Continue."})
			if err == nil {
				t.Fatal("removed workspace accepted a native-resume reply")
			}
			follow := retention.FollowUp{Operation: "after-removal", Kitchen: order.Kitchen, Text: "Build on the published result."}
			linked, err := f.C.FollowUpKitchenOrder(ctx, order.ID, follow)
			fixturekit.Must(t, err)
			retry, err := f.C.FollowUpKitchenOrder(ctx, order.ID, follow)
			fixturekit.Must(t, err)
			if linked.ID == order.ID || retry.ID != linked.ID || linked.Conversation == order.Conversation || linked.Request.Parent == nil || linked.Request.Parent.Order != order.ID || linked.Request.Parent.Reason != state.FollowUp || !reflect.DeepEqual(linked.Request.Projects, order.Request.Projects) {
				t.Fatal("post-removal follow-up lost its explicit new identity, link or project selection")
			}
		})
	}
}

func TestKitchenNoPRDismissalAndUnavailableDiskFollowUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var offset atomic.Int64
	f := kitchenfixture.New(t, "codex", func(o *service.Options) {
		o.Reconciliation.Now = func() time.Time { return time.Now().UTC().Add(time.Duration(offset.Load())) }
	})
	f.Start(t)
	f.Connected(t)
	f.ReleaseSupplier(t)
	noPR := filepath.Join(f.Home, "no-pr")
	kitchenfixture.Put(t, noPR, "no PR output", 0600)
	out, err := f.C.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "no-pr-setup", Kitchen: kitchenfixture.KitchenID(), Projects: f.Projects, Text: "Explore the applications and record startup lessons."})
	fixturekit.Must(t, err)
	order := out.Order
	awaitTurn(t, f, order, 1)
	polls, err := f.C.PollKitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(polls.Pulls) != 0 {
		t.Fatal("setup scenario must have no associated PRs")
	}
	offset.Store(int64(30 * 24 * time.Hour))
	if s := retained(t, f, order); s.EligibleAt != nil || s.State != "retained" {
		t.Fatalf("no-PR order expired without dismissal: %+v", s)
	}
	if _, err := os.Stat(f.Record(t, order.ID).Workspace.Directory); err != nil {
		t.Fatal("no-PR workspace disappeared")
	}
	offset.Store(0)
	dismissed, err := f.C.RetainKitchenOrder(ctx, order.ID, retention.Change{Operation: "dismiss-setup", Action: "dismiss"})
	fixturekit.Must(t, err)
	if dismissed.EligibleAt == nil || dismissed.EligibleAt.Before(time.Now().Add(7*24*time.Hour-time.Minute)) {
		t.Fatalf("dismissal did not grant a full week: %+v", dismissed)
	}
	offset.Store(int64(8 * 24 * time.Hour))
	permission := awaitRetention(t, f, order, func(s retention.Status) bool { return s.State == "permission-required" })
	_, err = f.C.RetainKitchenOrder(ctx, order.ID, retention.Change{Operation: "discard-setup", Action: "allow-unpublished", Inspection: permission.Inspection})
	fixturekit.Must(t, err)
	awaitRetention(t, f, order, func(s retention.Status) bool { return s.State == "removed" })
	offset.Store(0)
	fixturekit.Must(t, os.Remove(noPR))

	lost, err := f.C.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "lost-local-disk", Kitchen: order.Kitchen, Projects: f.Projects, Text: "Inspect published application behavior."})
	fixturekit.Must(t, err)
	awaitTurn(t, f, lost.Order, 1)
	record := f.Record(t, lost.Order.ID)
	_, err = f.C.ChangeKitchenPull(ctx, lost.Order.ID, kgithub.Change{Operation: "loss-pr-evidence", Pull: kgithub.Identity{Project: f.Projects[0], Repository: "owner/client", Number: 7}, Reason: "Retain the observed published PR identity."})
	fixturekit.Must(t, err)
	observed, err := f.C.PollKitchenPulls(ctx, lost.Order.ID)
	fixturekit.Must(t, err)
	if len(observed.Pulls) != 1 || observed.Pulls[0].Head == "" {
		t.Fatal("loss scenario has no server PR evidence")
	}
	f.Stop(t)
	fixturekit.Must(t, os.Rename(record.Workspace.Directory, record.Workspace.Directory+".lost-disk"))
	f.Start(t)
	status := awaitRetention(t, f, lost.Order, func(s retention.Status) bool { return s.LocalState == "unavailable" })
	if status.State != "unavailable" || status.TranscriptThrough == 0 || !strings.Contains(status.Notice, "unpublished") {
		t.Fatalf("missing disk presented as successful resume: %+v", status)
	}
	view, err := f.C.KitchenOrder(ctx, lost.Order.ID)
	fixturekit.Must(t, err)
	if countTurns(view) != 1 {
		t.Fatal("missing disk launched a replacement chef")
	}
	p := browsertest.OpenBrowser(t)
	p.Run(chromedp.Navigate("http://" + f.S.WebAddr() + "/#kitchen-order=" + string(lost.Order.ID)))
	p.AwaitText("#kitchen-order-retention", "This is not a successful resume")
	p.AwaitText("#kitchen-order-retention", "linked new order")
	p.AwaitText("#kitchen-order-pulls", observed.Pulls[0].Head)
	p.AwaitText("#kitchen-order-retention", fmt.Sprint(status.TranscriptThrough))
	f.Stop(t)
	follow, err := f.C.FollowUpKitchenOrder(ctx, lost.Order.ID, retention.FollowUp{Operation: "explicit-loss-follow-up", Kitchen: order.Kitchen, Text: "Reconstruct only published work."})
	fixturekit.Must(t, err)
	if follow.Request.Parent == nil || follow.Request.Parent.Order != lost.Order.ID || follow.Request.Parent.Reason != state.LostMachine || follow.Conversation == lost.Order.Conversation || !reflect.DeepEqual(follow.Request.Projects, lost.Order.Request.Projects) {
		t.Fatal("disk loss did not require an explicit linked new order")
	}
}
