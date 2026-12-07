package executionjourney

import (
	context "context"
	errors "errors"
	slog "log/slog"
	os "os"
	filepath "path/filepath"
	slices "slices"
	strings "strings"
	sync "sync"
	atomic "sync/atomic"
	testing "testing"
	time "time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"

	agent "github.com/kpenfound/agentcore/agent"
	config "github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	readview "github.com/kpenfound/osmia/internal/readview"
	runtime "github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/service"
	trace "github.com/kpenfound/osmia/internal/trace"
)

func assertDestroyedSession(t *testing.T, s *journey.Service, c *journey.Client, project config.ProjectID, stream config.WorkstreamID) {
	t.Helper()
	ctx := context.Background()
	_, err := c.Session(ctx, stream)
	fixturekit.AssertCode(t, err, api.NotFound)
	_, err = c.Design(ctx, stream)
	fixturekit.AssertCode(t, err, api.NotFound)
	_, err = c.DesignConversation(ctx, stream)
	fixturekit.AssertCode(t, err, api.NotFound)
	_, err = c.Status(ctx, stream)
	fixturekit.AssertCode(t, err, api.NotFound)
	list, err := c.Sessions(ctx, project)
	fixturekit.Must(t, err)
	for _, v := range list.Sessions {
		if v.Workstream == stream {
			t.Fatal("destroyed session listed")
		}
	}
	designs, err := c.Designs(ctx, project)
	fixturekit.Must(t, err)
	for _, v := range designs.Designs {
		if v.Workstream == stream {
			t.Fatal("destroyed design listed")
		}
	}
	root := s.Current().Root
	gone, err := trace.WorkstreamTraceGone(root, project, stream)
	fixturekit.Must(t, err)
	if !gone {
		t.Fatal("trace remains")
	}
	for _, kind := range append(slices.Clone(lifecycle.TurnDirectories), "design", service.SessionsDirectory, "session-models") {
		fixturekit.AssertGone(t, filepath.Join(root.String(), kind, string(project), string(stream)))
	}
	intents, err := trace.PendingSessionDestroys(root, project)
	fixturekit.Must(t, err)
	for _, v := range intents {
		if v.Workstream == stream {
			t.Fatal("destroy intent remains")
		}
	}
	repository, err := s.Repository(project)
	fixturekit.Must(t, err)
	groups, _, err := trace.Workgroups(repository)
	fixturekit.Must(t, err)
	if _, found := trace.WorkgroupOf(groups, stream); found {
		t.Fatal("workgroup still names the session")
	}
	cfg := s.Current().For(project)
	_, exists, err := service.SessionGit(cfg).Branch(ctx, service.SessionBranch(stream))
	fixturekit.Must(t, err)
	if exists {
		t.Fatal("local session branch remains")
	}
	for _, entry := range service.InspectForTest(s.Core()).ActivityView().Activity {
		if entry.Workstream == stream {
			t.Fatal("activity retains the session")
		}
	}
	if cached, ok := service.InspectForTest(s.Core()).StatusCache().Get(); ok {
		for _, w := range cached.Workstreams {
			if w.Workstream == stream {
				t.Fatal("status cache retains the session")
			}
		}
	}
	state, _ := s.Store.Snapshot()
	for _, a := range state.Archived {
		if a.Workstream == stream {
			t.Fatal("destroy kept an archive")
		}
	}
	for _, p := range state.Pauses {
		if p.Target.Workstream == stream {
			t.Fatal("pause remains")
		}
	}
	for _, p := range state.Priorities {
		if slices.Contains(p.Workstreams, stream) {
			t.Fatal("priority remains")
		}
	}
	fixturekit.Must(t, (&lifecycle.WorkgroupResolver{S: s.Lifecycle(), Repository: repository}).Pass(ctx))
	fixturekit.Must(t, service.InspectForTest(s.Core()).Schedule(ctx, repository))
}

func seedSessionState(t *testing.T, s *journey.Service, project config.ProjectID, stream config.WorkstreamID) {
	t.Helper()
	fixturekit.Must(t, s.RefreshRuntime())
	s.StartActivity("historical-session-failure", api.ActivityAgentTurn, project, stream, "previous turn").Finish(errors.New("old failure"))
	service.InspectForTest(s.Core()).StatusCache().Set(s.StatusList())
	for _, kind := range append(slices.Clone(lifecycle.TurnDirectories), "design", "session-models") {
		dir := filepath.Join(s.Current().Root.String(), kind, string(project), string(stream))
		fixturekit.Must(t, os.MkdirAll(dir, 0700))
		fixturekit.Must(t, os.WriteFile(filepath.Join(dir, "state"), []byte("private history"), 0600))
	}
	fixturekit.Must(t, s.Store.SetPriority(runtime.Priority{Project: project, Workstreams: []config.WorkstreamID{stream}}))
	fixturekit.Must(t, s.Store.SetPause(runtime.Pause{Target: runtime.Target{Scope: "workstream", Project: project, Workstream: stream}, Mode: "soft", Source: runtime.PauseOwner, Reason: "owner pause"}))
}

func TestDestroySessionRemovesOpenAndEndedSessionsAndKeepsRemote(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		t.Run(map[bool]string{false: "open", true: "ended"}[ended], func(t *testing.T) {
			t.Parallel()
			s, c, _, project, stream, _, clone := newSessionControlsFixture(t)
			ctx := context.Background()
			worktree := sessionWorktreePath(s.Current().Root.String(), project, stream)
			fixturekit.Must(t, os.WriteFile(filepath.Join(worktree, "note.txt"), []byte("pushed work"), 0600))
			_, err := c.SessionCommit(ctx, stream, "pushed change", "pushed")
			fixturekit.Must(t, err)

			pushed, err := c.SessionPush(ctx, stream)
			fixturekit.Must(t, err)
			fixturekit.Must(t, os.WriteFile(filepath.Join(worktree, "note.txt"), []byte("unpushed work"), 0600))
			_, err = c.SessionCommit(ctx, stream, "unpushed change", "unpushed")
			fixturekit.Must(t, err)

			if ended {
				_, err = c.SessionEnd(ctx, stream)
				fixturekit.Must(t, err)
			}
			seedSessionState(t, s, project, stream)
			result, err := c.DestroySession(ctx, stream)
			fixturekit.Must(t, err)
			if !result.Destroyed || result.Project != project || result.Workstream != stream {
				t.Fatalf("response: %+v", result)
			}
			assertDestroyedSession(t, s, c, project, stream)
			bare := filepath.Join(filepath.Dir(clone), "remotes", "dagger", "dagger.git")
			if tip := strings.TrimSpace(fixturekit.DemoGit(t, filepath.Dir(clone), "--git-dir", bare, "rev-parse", pushed.Branch)); tip != pushed.Commit {
				t.Fatal("remote branch changed")
			}
			_, err = c.DestroySession(ctx, stream)
			fixturekit.AssertCode(t, err, api.NotFound)
		})
	}
}

func TestDestroyDesignRemovesWorkgroupAndLeavesNeighbors(t *testing.T) {
	t.Parallel()
	s, c, _, project, session, _, _ := newSessionControlsFixture(t)
	ctx := context.Background()
	opened, err := c.OpenDesign(ctx, project)
	fixturekit.Must(t, err)
	neighbor, err := c.OpenDesign(ctx, project)
	fixturekit.Must(t, err)
	seedSessionState(t, s, project, opened.Design.Workstream)
	result, err := c.DestroyDesign(ctx, opened.Design.Workstream)
	fixturekit.Must(t, err)
	if !result.Destroyed {
		t.Fatal("destroy not acknowledged")
	}
	assertDestroyedSession(t, s, c, project, opened.Design.Workstream)
	_, err = c.Design(ctx, neighbor.Design.Workstream)
	fixturekit.Must(t, err)
	_, err = c.Session(ctx, session)
	fixturekit.Must(t, err)

	cfg, projects := s.Runtimes()
	fixturekit.Must(t, ensureWorkgroups(s, ctx, cfg, projects, nil))
	assertDestroyedSession(t, s, c, project, opened.Design.Workstream)
}

func TestDestroySessionDoesNotRestoreStatusCache(t *testing.T) {
	t.Parallel()
	s, c, _, project, stream, _, _ := newSessionControlsFixture(t)
	seedSessionState(t, s, project, stream)
	snapshot := s.StatusList()
	if !slices.ContainsFunc(snapshot.Workstreams, func(w api.WorkstreamStatus) bool { return w.Workstream == stream }) {
		t.Fatal("status snapshot does not include the session")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	finished := make(chan struct{})
	go func() {
		readview.Bounded(context.Background(), service.InspectForTest(s.Core()).StatusCache(), time.Minute, func() api.StatusResponse {
			close(entered)
			<-release
			return snapshot
		})
		close(finished)
	}()
	<-entered
	_, err := c.DestroySession(context.Background(), stream)
	fixturekit.Must(t, err)
	unblock()
	select {
	case <-finished:
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("status read did not finish")
	}
	assertDestroyedSession(t, s, c, project, stream)
}

func TestDestroySessionRecoveryAtEveryRemovalBoundary(t *testing.T) {
	t.Parallel()
	for _, design := range []bool{false, true} {
		for _, stage := range []string{"session-destroy-recorded", "session-destroy-released", "session-destroy-trace-moved"} {
			name := map[bool]string{false: "session", true: "design"}[design] + "/" + stage
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var interrupt atomic.Bool
				s, c, opts, project, stream, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
					opts.Boundary = func(_ context.Context, step string) error {
						if interrupt.Load() && step == stage {
							return errors.New("interrupted destroy")
						}
						return nil
					}
				})
				ctx := context.Background()
				if design {
					opened, err := c.OpenDesign(ctx, project)
					fixturekit.Must(t, err)
					stream = opened.Design.Workstream
				}
				neighbor, err := c.OpenDesign(ctx, project)
				fixturekit.Must(t, err)
				seedSessionState(t, s, project, stream)
				if !design {
					view, err := c.Session(ctx, stream)
					fixturekit.Must(t, err)
					v := view.Session
					fixturekit.Must(t, service.InspectForTest(s.Core()).WritePendingSession(service.PendingSession{Version: 1, Project: project, Workstream: stream, Profile: v.Profile, Base: v.Base, Branch: v.Branch}))
				}
				interrupt.Store(true)
				if design {
					_, err = c.DestroyDesign(ctx, stream)
				} else {
					_, err = c.DestroySession(ctx, stream)
				}
				fixturekit.AssertCode(t, err, api.Internal)
				pending, err := trace.SessionDestroyPending(s.Current().Root, project, stream)
				fixturekit.Must(t, err)
				if !pending {
					t.Fatal("interruption lost destroy intent")
				}
				if cached, ok := service.InspectForTest(s.Core()).StatusCache().Get(); ok && slices.ContainsFunc(cached.Workstreams, func(w api.WorkstreamStatus) bool { return w.Workstream == stream }) {
					t.Fatal("pending destroy remains in the status cache")
				}
				if stage == "session-destroy-recorded" {
					repo := s.Sole().Repository
					h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: "late-document", Revision: 1, Project: project, Workstream: stream, At: s.Now(), Actor: intake.OwnerActor, Cause: "late-document"}
					err := repo.Append(ctx, trace.Document{Header: h, Path: "tools/late.json", Content: "must not be saved"})
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("late document write was not fenced: %v", err)
					}
					_, err = repo.RecordDocumentsWith(ctx, []trace.Document{{Header: h, Path: "tools/late.json", Content: "must not be saved"}})
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("late document batch was not fenced: %v", err)
					}
				}

				_, err = c.Session(ctx, stream)
				fixturekit.AssertCode(t, err, api.NotFound)
				_, err = c.Design(ctx, stream)
				fixturekit.AssertCode(t, err, api.NotFound)
				fixturekit.Must(t, (&lifecycle.WorkgroupResolver{S: s.Lifecycle(), Repository: s.Sole().Repository}).Pass(ctx))
				fixturekit.Must(t, s.Close())
				interrupt.Store(false)
				s, c = journey.StartT(t, opts)
				assertDestroyedSession(t, s, c, project, stream)
				_, err = c.Design(ctx, neighbor.Design.Workstream)
				fixturekit.Must(t, err)

				fixturekit.Must(t, s.Close())
				s, c = journey.StartT(t, opts)
				assertDestroyedSession(t, s, c, project, stream)
			})
		}
	}
}

func TestDestroySessionFencesInterruptedOpen(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	closeRelease := sync.OnceFunc(func() { close(release) })
	defer closeRelease()
	var interrupt atomic.Bool
	s, c, opts, project, _, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
		opts.Boundary = func(ctx context.Context, step string) error {
			if interrupt.Load() && step == "session-recorded" {
				close(entered)
				select {
				case <-release:
					return errors.New("interrupted session open")
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
	})
	interrupt.Store(true)
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, err := c.OpenSession(ctx, api.SessionOpenRequest{Project: project, Profile: "default"})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("session open never recorded its trace")
	}
	pending, err := service.InspectForTest(s.Core()).ReadPendingSession()
	fixturekit.Must(t, err)
	if pending == nil {
		t.Fatal("session open has no recovery journal")
	}
	_, err = c.DestroySession(ctx, pending.Workstream)
	fixturekit.AssertCode(t, err, api.Conflict)
	_, err = c.Session(ctx, pending.Workstream)
	fixturekit.Must(t, err)
	closeRelease()
	select {
	case err := <-done:
		fixturekit.AssertCode(t, err, api.Internal)
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("interrupted open did not return")
	}
	interrupt.Store(false)
	_, err = c.DestroySession(ctx, pending.Workstream)
	fixturekit.Must(t, err)

	_, err = service.InspectForTest(s.Core()).CompleteSessionOpen(ctx, *pending)
	if !errors.Is(err, service.ErrSessionDiscarded) {
		t.Fatalf("stale open replay was not refused: %v", err)
	}
	journal, err := s.Current().Root.PendingSessionOpen()
	fixturekit.Must(t, err)
	fixturekit.AssertGone(t, journal)
	assertDestroyedSession(t, s, c, project, pending.Workstream)
	fixturekit.Must(t, s.Close())
	s, c = journey.StartT(t, opts)
	assertDestroyedSession(t, s, c, project, pending.Workstream)
}

func TestDestroySessionRefusesInFlightCheckAndPush(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"check", "push"} {
		t.Run(control, func(t *testing.T) {
			t.Parallel()
			entered, release := make(chan struct{}), make(chan struct{})
			s, c, _, project, stream, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
				opts.Boundary = func(ctx context.Context, step string) error {
					if control == "push" && step == "session-push-admitted" {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
			})
			if control == "check" {
				service.InspectForTest(s.Core()).SetReviewChecks(fixturekit.CheckFunc(func(ctx context.Context, _ string) (api.CheckResult, error) {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return api.CheckResult{}, ctx.Err()
					}
					return api.CheckResult{Output: fixturekit.PassedReport}, nil
				}))
			}
			done := make(chan error, 1)
			go func() {
				var err error
				if control == "check" {
					_, err = c.SessionCheck(context.Background(), stream)
				} else {
					_, err = c.SessionPush(context.Background(), stream)
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("control never entered")
			}
			_, err := c.DestroySession(context.Background(), stream)
			fixturekit.AssertCode(t, err, api.Conflict)
			_, err = c.Session(context.Background(), stream)
			fixturekit.Must(t, err)
			if _, found, err := service.SessionGit(s.Current().For(project)).Workspace(context.Background(), string(stream)); err != nil || !found {
				t.Fatalf("worktree changed: %v", err)
			}
			close(release)
			select {
			case err := <-done:
				fixturekit.Must(t, err)
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("control did not finish")
			}
			_, err = c.DestroySession(context.Background(), stream)
			fixturekit.Must(t, err)
			assertDestroyedSession(t, s, c, project, stream)
		})
	}
}

func TestDestroySessionFencesControlsWithStaleLookups(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"commit", "check", "push", "end", "message"} {
		t.Run(control, func(t *testing.T) {
			t.Parallel()
			entered, release := make(chan struct{}), make(chan struct{})
			var logs fixturekit.SyncBuffer
			var passes atomic.Int64
			s, c, _, project, stream, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
				opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
				opts.SchedulePassed = func() { passes.Add(1) }
				opts.Boundary = func(ctx context.Context, step string) error {
					if step == "session-"+control+"-looked-up" {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
			})
			done := make(chan error, 1)
			go func() {
				ctx := context.Background()
				var err error
				switch control {
				case "commit":
					_, err = c.SessionCommit(ctx, stream, "commit", "stale")
				case "check":
					_, err = c.SessionCheck(ctx, stream)
				case "push":
					_, err = c.SessionPush(ctx, stream)
				case "end":
					_, err = c.SessionEnd(ctx, stream)
				case "message":
					_, err = c.SessionMessage(ctx, stream, "hello")
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("lookup never entered")
			}
			_, err := c.DestroySession(context.Background(), stream)
			fixturekit.Must(t, err)
			close(release)
			select {
			case err := <-done:
				fixturekit.AssertCode(t, err, api.NotFound)
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("control did not finish")
			}
			assertDestroyedSession(t, s, c, project, stream)
			intakefixture.AwaitFurtherPasses(t, &passes, 2)
			if strings.Contains(logs.String(), `"level":"ERROR"`) {
				t.Fatalf("background error: %s", logs.String())
			}
		})
	}
}

func TestDestroySessionKeepsNeighborScheduling(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"base", "edge", "workgroup-resolution", "workgroup-resolution-groups-discovered", "workgroup-resolution-discovered", "workgroup-resolution-edges-discovered"} {
		for _, design := range []bool{false, true} {
			t.Run(stage+"/"+map[bool]string{false: "exploratory", true: "design"}[design], func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				entered, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				var armed atomic.Bool
				var passes atomic.Int64
				var logs fixturekit.SyncBuffer
				s, c, _, project, stream, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
					opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
					opts.SchedulePassed = func() { passes.Add(1) }
					opts.Boundary = func(ctx context.Context, step string) error {
						if (step == "schedule:"+stage || step == stage) && armed.CompareAndSwap(true, false) {
							close(entered)
							select {
							case <-release:
							case <-ctx.Done():
								return ctx.Err()
							}
						}
						return nil
					}
				})
				if design {
					opened, err := c.OpenDesign(ctx, project)
					fixturekit.Must(t, err)
					stream = opened.Design.Workstream
				}
				if stage == "workgroup-resolution-edges-discovered" {
					repo, err := s.Repository(project)
					fixturekit.Must(t, err)
					archived := config.WorkstreamID("w_00000000000000000000000000000903")
					fixturekit.Must(t, repo.CreateWorkstream(ctx, archived, s.Now(), intake.OwnerActor))
					h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "archived-cancelled", Revision: 1, Project: project, Workstream: archived, At: s.Now(), Actor: intake.OwnerActor, Cause: "fixture"}
					_, err = repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: trace.FeatureSubject, To: intake.AbandonedState, Reason: "cancelled archive"}})
					fixturekit.Must(t, err)
					fixturekit.Must(t, s.RefreshRuntime())
					fixturekit.Must(t, s.Store.SetArchived(runtime.Archive{Project: project, Workstream: archived, Title: "Cancelled archive", State: intake.AbandonedState, ArchivedAt: s.Now(), CleanedAt: s.Now(), Resolved: true, ResolutionEvidence: "cancelled"}))
				}
				armed.Store(true)
				select {
				case <-entered:
				case <-time.After(fixturekit.DemoTimeout):
					t.Fatal("scheduling did not reach its boundary")
				}
				repo, err := s.Repository(project)
				fixturekit.Must(t, err)
				neighbor := config.WorkstreamID("w_00000000000000000000000000000901")
				fixturekit.Must(t, repo.CreateWorkstream(ctx, neighbor, s.Now(), intake.OwnerActor))
				h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "neighbor-waiting", Revision: 1, Project: project, Workstream: neighbor, At: s.Now(), Actor: intake.OwnerActor, Cause: "fixture"}
				_, err = repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: lifecycle.EdgeWaitSubject, To: "waiting", Reason: "Await edge observation"}})
				fixturekit.Must(t, err)
				var neighborGroup config.WorkgroupID
				if strings.HasPrefix(stage, "workgroup-resolution") {
					_, err = trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{neighbor}, s.Now(), intake.OwnerActor, "neighbor-group")
					fixturekit.Must(t, err)
					groups, _, err := trace.Workgroups(repo)
					fixturekit.Must(t, err)
					group, found := trace.WorkgroupOf(groups, neighbor)
					if !found {
						t.Fatal("neighbor has no workgroup")
					}
					neighborGroup = group.ID
					h.ID = "neighbor-abandoned"
					_, err = repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: trace.FeatureSubject, To: intake.AbandonedState, Reason: "neighbor is resolved"}})
					fixturekit.Must(t, err)
				}
				if design {
					_, err = c.DestroyDesign(ctx, stream)
				} else {
					_, err = c.DestroySession(ctx, stream)
				}
				fixturekit.Must(t, err)
				unblock()
				intakefixture.Eventually(t, "neighbor's edge wait clears after destroy", func() bool {
					state, err := repo.Workflow(neighbor, lifecycle.EdgeWaitSubject)
					fixturekit.Must(t, err)
					return state.Value == "available"
				})
				if neighborGroup != "" {
					intakefixture.Eventually(t, "neighbor's workgroup resolves after destroy", func() bool {
						resolved, _, err := trace.ResolvedWorkgroups(repo)
						fixturekit.Must(t, err)
						return slices.Contains(resolved, neighborGroup)
					})
				}
				assertDestroyedSession(t, s, c, project, stream)
				intakefixture.AwaitFurtherPasses(t, &passes, 2)
				if strings.Contains(logs.String(), `"level":"ERROR"`) {
					t.Fatalf("background error: %s", logs.String())
				}
			})
		}
	}
}

func TestDestroyRefusesTurnsAndConcurrentDesignStart(t *testing.T) {
	t.Parallel()
	s, c, project := journey.NewDesignFixture(t)
	ctx := context.Background()
	opened, err := c.OpenDesign(ctx, project)
	fixturekit.Must(t, err)
	stream := opened.Design.Workstream

	lock := intake.DesignLock(s.Sole().Repository, stream)
	lock.Lock()
	_, err = c.DestroyDesign(ctx, stream)
	fixturekit.AssertCode(t, err, api.Conflict)
	lock.Unlock()
	_, err = c.DesignMessage(ctx, stream, "discuss")
	fixturekit.Must(t, err)
	_, err = c.DestroyDesign(ctx, stream)
	fixturekit.AssertCode(t, err, api.Conflict)
	_, err = c.Design(ctx, stream)
	fixturekit.Must(t, err)
}

func destroyRefusalChangesNothing(t *testing.T, c *journey.Client, repo *trace.Repository, id config.WorkstreamID) {
	t.Helper()
	ctx := context.Background()
	before, err := repo.WorkflowStates(id)
	fixturekit.Must(t, err)
	_, err = c.DestroySession(ctx, id)
	fixturekit.AssertCode(t, err, api.Conflict)
	_, err = c.DestroyDesign(ctx, id)
	fixturekit.AssertCode(t, err, api.Conflict)
	after, err := repo.WorkflowStates(id)
	fixturekit.Must(t, err)
	if len(before) != len(after) {
		t.Fatal("refusal changed workflow")
	}
}

func TestDestroyRefusesAnOrdinaryWorkstream(t *testing.T) {
	t.Parallel()
	s, c, project := journey.NewDesignFixture(t)
	input := "ordinary feature"
	ordinary, err := c.HandIn(context.Background(), api.HandInRequest{Project: project, Stdin: &input, Key: "ordinary-destroy-refusal"})
	fixturekit.Must(t, err)
	destroyRefusalChangesNothing(t, c, s.Sole().Repository, ordinary.Workstream)
}

func TestDestroyRefusesADesignWhoseWorkgroupStarted(t *testing.T) {
	t.Parallel()
	s, c, project := journey.NewDesignFixture(t)
	ctx := context.Background()
	opened, err := c.OpenDesign(ctx, project)
	fixturekit.Must(t, err)
	repo := s.Sole().Repository
	state, err := repo.Workflow(opened.Design.Workstream, intake.DesignSessionSubject)
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "started-test", Revision: 1, Project: project, Workstream: opened.Design.Workstream, At: s.Now(), Actor: intake.OwnerActor, Cause: "started-test"}
	_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: intake.DesignSessionSubject, From: intake.DesignOpenValue, To: intake.DesignClosedValue, Reason: "owner started workgroup"}})
	fixturekit.Must(t, err)
	destroyRefusalChangesNothing(t, c, repo, opened.Design.Workstream)
	groups, revision, err := trace.Workgroups(repo)
	fixturekit.Must(t, err)
	for _, route := range []string{"design", "sessions"} {
		var out api.SessionDestroyResponse
		err = c.Do(ctx, "POST", service.Prefix+"/"+route+"/"+string(groups[0].ID)+"/destroy", nil, &out)
		fixturekit.AssertCode(t, err, api.Conflict)
	}
	_, afterRevision, err := trace.Workgroups(repo)
	fixturekit.Must(t, err)
	if afterRevision != revision {
		t.Fatal("refusal changed the workgroup")
	}
}

func TestDestroySessionRefusesRunningTurn(t *testing.T) {
	t.Parallel()
	s, c, _, project, stream, engine, _ := newSessionControlsFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	engine.Turn = func(ctx context.Context, _ agent.Request) (*agent.Result, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &agent.Result{ClaudeID: "session", ResultText: "done"}, nil
	}
	_, err := c.SessionMessage(context.Background(), stream, "work")
	fixturekit.Must(t, err)
	select {
	case <-entered:
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("turn did not start")
	}
	_, err = c.DestroySession(context.Background(), stream)
	fixturekit.AssertCode(t, err, api.Conflict)
	_, err = c.Session(context.Background(), stream)
	fixturekit.Must(t, err)
	if _, found, err := service.SessionGit(s.Current().For(project)).Workspace(context.Background(), string(stream)); err != nil || !found {
		t.Fatalf("worktree changed: %v", err)
	}
	close(release)
	fixturekit.AwaitSession(t, c, stream, func(v api.SessionView) bool { return v.State == trace.SessionIdle })
}

func TestDestroyDesignRefusesWorkgroupStartInProgress(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	s, c, _, project, _, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
		opts.Boundary = func(ctx context.Context, step string) error {
			if step == "design-brief-handed" {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
	})
	opened, err := c.OpenDesign(context.Background(), project)
	fixturekit.Must(t, err)
	fixturekit.Must(t, intakefixture.RecordDesignDraft(t, s.Sole().Repository, opened.Design.Workstream, "Ship a small change."))
	finished := make(chan error, 1)
	go func() { _, err := c.DesignStart(context.Background(), opened.Design.Workstream); finished <- err }()
	select {
	case <-entered:
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("start did not reach handoff")
	}
	_, err = c.DestroyDesign(context.Background(), opened.Design.Workstream)
	fixturekit.AssertCode(t, err, api.Conflict)
	_, err = c.Design(context.Background(), opened.Design.Workstream)
	fixturekit.Must(t, err)
	close(release)
	select {
	case err := <-finished:
		fixturekit.Must(t, err)
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("start did not finish")
	}
	_, err = c.DestroyDesign(context.Background(), opened.Design.Workstream)
	fixturekit.Must(t, err)
	_, err = c.Status(context.Background(), intake.DesignWorkgroupStream(project, opened.Design.Workstream))
	fixturekit.Must(t, err)
}

func TestDestroySessionWaitsForDiscoverySnapshot(t *testing.T) {
	t.Parallel()
	for _, design := range []bool{false, true} {
		t.Run(map[bool]string{false: "exploratory", true: "design"}[design], func(t *testing.T) {
			t.Parallel()
			listed, release, destroying := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			reachedDestroy := sync.OnceFunc(func() { close(destroying) })
			var logs fixturekit.SyncBuffer
			var passes atomic.Int64
			s, c, _, project, stream, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
				opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
				opts.SchedulePassed = func() { passes.Add(1) }
				opts.Boundary = func(_ context.Context, step string) error {
					if step == "session-destroy-released" {
						reachedDestroy()
					}
					return nil
				}
			})
			ctx := context.Background()
			if design {
				opened, err := c.OpenDesign(ctx, project)
				fixturekit.Must(t, err)
				stream = opened.Design.Workstream
			}
			repo, err := s.Repository(project)
			fixturekit.Must(t, err)
			type snapshot struct {
				streams []config.WorkstreamID
				err     error
			}
			scanned := make(chan snapshot, 1)
			go func() {
				streams, err := intake.NonSessionWorkstreamsForTest(repo, func(streams []config.WorkstreamID) error {
					if !slices.Contains(streams, stream) {
						return errors.New("discovery did not list the session")
					}
					close(listed)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				scanned <- snapshot{streams, err}
			}()
			select {
			case <-listed:
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("discovery did not enumerate the session")
			}
			neighbor := config.WorkstreamID("w_00000000000000000000000000000904")
			fixturekit.Must(t, repo.CreateWorkstream(ctx, neighbor, s.Now(), intake.OwnerActor))
			groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{neighbor}, s.Now(), intake.OwnerActor, "neighbor-group")
			fixturekit.Must(t, err)
			group, found := trace.WorkgroupOf(groups, neighbor)
			if !found {
				t.Fatal("neighbor has no workgroup")
			}
			h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "neighbor-cancelled", Revision: 1, Project: project, Workstream: neighbor, At: s.Now(), Actor: intake.OwnerActor, Cause: "fixture"}
			_, err = repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: trace.FeatureSubject, To: intake.AbandonedState, Reason: "neighbor is resolved"}})
			fixturekit.Must(t, err)
			destroyed := make(chan error, 1)
			go func() {
				var err error
				if design {
					_, err = c.DestroyDesign(ctx, stream)
				} else {
					_, err = c.DestroySession(ctx, stream)
				}
				destroyed <- err
			}()
			select {
			case <-destroying:
			case err := <-destroyed:
				t.Fatalf("destroy returned before reaching trace removal: %v", err)
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("destroy did not reach trace removal")
			}
			pending, err := trace.SessionDestroyPending(s.Current().Root, project, stream)
			fixturekit.Must(t, err)
			if !pending {
				t.Fatal("destroy has no durable intent")
			}
			gone, err := trace.WorkstreamTraceGone(s.Current().Root, project, stream)
			fixturekit.Must(t, err)
			if gone {
				t.Fatal("destroy removed the trace during classification")
			}
			if _, err := repo.Kind(stream); err != nil {
				t.Fatalf("listed trace became unreadable under the guard: %v", err)
			}
			select {
			case err := <-destroyed:
				t.Fatalf("destroy passed an active discovery snapshot: %v", err)
			default:
			}
			unblock()
			select {
			case result := <-scanned:
				fixturekit.Must(t, result.err)
				if slices.Contains(result.streams, stream) {
					t.Fatal("snapshot retained a removable session")
				}
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("discovery did not finish")
			}
			select {
			case err := <-destroyed:
				fixturekit.Must(t, err)
			case <-time.After(fixturekit.DemoTimeout):
				t.Fatal("destroy did not finish after the snapshot released its guard")
			}
			intakefixture.Eventually(t, "neighbor workgroup resolves", func() bool {
				resolved, _, err := trace.ResolvedWorkgroups(repo)
				fixturekit.Must(t, err)
				return slices.Contains(resolved, group.ID)
			})
			assertDestroyedSession(t, s, c, project, stream)
			intakefixture.AwaitFurtherPasses(t, &passes, 2)
			if strings.Contains(logs.String(), `"level":"ERROR"`) {
				t.Fatalf("background error: %s", logs.String())
			}
		})
	}
}
