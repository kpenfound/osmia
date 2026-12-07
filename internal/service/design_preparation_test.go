package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kb"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type designPreparedRun func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error)

func (f designPreparedRun) Run(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return f(ctx, p)
}

type designSnapshotFunc func(context.Context, config.Project) (intake.DesignSnapshot, error)

func (f designSnapshotFunc) Resolve(ctx context.Context, p config.Project) (intake.DesignSnapshot, error) {
	return f(ctx, p)
}

func designPreparationFixture(t *testing.T) (*Service, *Client, snapshotFixture, *trace.Repository) {
	t.Helper()
	opts, _ := projectFixture(t)
	s, c := start(t, opts)
	f := newSnapshotFixture(t)
	added, err := c.AddProject(context.Background(), api.ProjectAddRequest{Name: "widgets", Upstream: f.project.Upstream, Clone: f.project.Clone, BaseBranch: "main"})
	fixturekit.Must(t, err)
	f.project = s.current().For(added.Project.ID).Project
	intakefixture.WriteCharter(t, c, f.project.ID, "1. The trace charter is authoritative.\n")
	repo, err := s.repository(f.project.ID)
	fixturekit.Must(t, err)
	return s, c, f, repo
}

func prepareDesignMessage(t *testing.T, c *Client, repo *trace.Repository) (trace.QueuedTurn, coreadapter.Scope) {
	t.Helper()
	ctx := context.Background()
	opened, err := c.OpenDesign(ctx, repo.Project())
	fixturekit.Must(t, err)
	_, err = c.DesignMessage(ctx, opened.Design.Workstream, "Inspect the project")
	fixturekit.Must(t, err)
	th, err := repo.DesignerThread(opened.Design.Workstream)
	fixturekit.Must(t, err)
	q := th.Turns[0]
	return q, coreadapter.Scope{Project: string(repo.Project()), Workstream: string(opened.Design.Workstream), Thread: th.Identity.ThreadID, Turn: q.Request.TurnID, Role: th.Identity.Role}
}

func preparedDispatcher(t *testing.T, s *Service, repo *trace.Repository, run designPreparedRun) thread.Dispatcher {
	t.Helper()
	opts := Enforce(s.options, Enforcement{})
	opts.controls.service.Store(s)
	bound, err := opts.Threads(repo, s.current().For(repo.Project()))
	fixturekit.Must(t, err)
	d := bound.(thread.Dispatcher)
	d.Runner.Turns = run
	d.Runner.Place = nil
	return d
}

func applyPrepared(t *testing.T, d thread.Dispatcher, q trace.QueuedTurn) coreadapter.OperationResult {
	t.Helper()
	op, err := thread.TurnOperation(q.Request.Project, q.Request.ID, thread.TurnInput{Workstream: q.Request.Workstream, Agent: q.Request.AgentID, Turn: q.Request.TurnID})
	fixturekit.Must(t, err)
	result, err := d.Apply(context.Background(), op)
	fixturekit.Must(t, err)
	return result
}

func TestDesignPreparationRefreshesMapsAndHandsOffTurnSnapshots(t *testing.T) {
	t.Parallel()
	s, c, f, repo := designPreparationFixture(t)
	ctx := context.Background()
	other := newSnapshotFixture(t)
	other.project.Upstream = "unused/widgets"
	added, err := c.AddProject(ctx, api.ProjectAddRequest{Name: "unused", Upstream: other.project.Upstream, Clone: other.project.Clone})
	fixturekit.Must(t, err)
	intakefixture.WriteCharter(t, c, added.Project.ID, "1. Staged trace reference.\n")
	fixturekit.Must(t, os.MkdirAll(filepath.Join(f.source, "internal", "old"), 0700))
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "internal", "old", "code.go"), []byte("package old\n"), 0600))
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "charter.md"), []byte("upstream charter differs"), 0600))
	firstCommit := f.advance(t, "first")
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.project.Clone, "code"), []byte("dirty local content"), 0600))
	worktree := filepath.Join(f.home, "worktree")
	gitIn(t, f.home, f.project.Clone, "worktree", "add", "--detach", worktree, "HEAD")
	before := gitIn(t, f.home, f.project.Clone, "show-ref", "--heads")
	head := gitIn(t, f.home, f.project.Clone, "rev-parse", "HEAD")
	trees := gitIn(t, f.home, f.project.Clone, "worktree", "list", "--porcelain")
	q, scope := prepareDesignMessage(t, c, repo)
	if !strings.Contains(q.Request.Context, "internal.old") || !strings.Contains(q.Request.Context, "The trace charter is authoritative") || strings.Contains(q.Request.Context, "upstream charter differs") {
		t.Fatalf("context: %s", q.Request.Context)
	}
	owner, err := s.designSnapshots.lookup(scope)
	fixturekit.Must(t, err)
	pin, err := owner.Resolve(ctx, f.project)
	fixturekit.Must(t, err)
	if pin.Commit != firstCommit {
		t.Fatalf("pin %s, want %s", pin.Commit, firstCommit)
	}
	staging := t.TempDir()
	_, err = s.intake().StageDesignWorkspace(ctx, repo, q.Request.Workstream, staging)
	fixturekit.Must(t, err)
	staged, err := os.ReadFile(filepath.Join(staging, "projects", string(added.Project.ID), "charter.md"))
	fixturekit.Must(t, err)
	if !strings.Contains(string(staged), "Staged trace reference") {
		t.Fatalf("staged %s", staged)
	}
	fixturekit.Must(t, os.RemoveAll(filepath.Join(f.source, "internal", "old")))
	fixturekit.Must(t, os.MkdirAll(filepath.Join(f.source, "internal", "new"), 0700))
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "internal", "new", "code.go"), []byte("package newer\n"), 0600))
	secondCommit := f.advance(t, "second")
	second, secondScope := prepareDesignMessage(t, c, repo)
	if strings.Contains(second.Request.Context, "internal.old") || !strings.Contains(second.Request.Context, "internal.new") {
		t.Fatalf("context: %s", second.Request.Context)
	}
	secondOwner, err := s.designSnapshots.lookup(secondScope)
	fixturekit.Must(t, err)
	secondPin, err := secondOwner.Resolve(ctx, f.project)
	fixturekit.Must(t, err)
	if secondPin.Commit != secondCommit {
		t.Fatalf("second pin %+v", secondPin)
	}
	_, revision, err := kb.LoadRevision(repo)
	fixturekit.Must(t, err)
	_, err = s.intake().DesignTurnContext(ctx, repo, scope)
	fixturekit.Must(t, err)
	currentMap, orderedRevision, err := kb.LoadRevision(repo)
	fixturekit.Must(t, err)
	encoded, _ := kb.Encode(currentMap)
	if orderedRevision != revision || !strings.Contains(string(encoded), "internal.new") {
		t.Fatal("older preparation replaced a newer map")
	}
	d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Scope != scope || len(p.Context) != 1 || p.Context[0] != q.Request.Context {
			t.Errorf("handoff: %+v", p)
		}
		again, err := s.intake().LookupDesignSnapshots(p.Scope)
		fixturekit.Must(t, err)
		snap, err := again.Resolve(ctx, f.project)
		fixturekit.Must(t, err)
		if snap.Commit != firstCommit {
			t.Errorf("execution pin %+v", snap)
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "design-session"}, FinalResponse: "inspected"}, nil
	})
	if result := applyPrepared(t, d, q); result.Outcome != "idle" {
		t.Fatalf("result %+v", result)
	}
	if _, err := s.designSnapshots.lookup(scope); err == nil {
		t.Fatal("completed turn retained snapshots")
	}
	if _, err := owner.Resolve(ctx, f.project); err == nil {
		t.Fatal("completed handle remained usable")
	}
	if _, err := s.designSnapshots.lookup(secondScope); err != nil {
		t.Fatalf("other turn was released: %v", err)
	}
	thirdCommit := f.advance(t, "same map at another commit")
	_, err = c.DesignMessage(ctx, q.Request.Workstream, "Inspect again")
	fixturekit.Must(t, err)
	continued, err := repo.DesignerThread(q.Request.Workstream)
	fixturekit.Must(t, err)
	thirdScope := scope
	thirdScope.Turn = continued.Turns[len(continued.Turns)-1].Request.TurnID
	thirdOwner, err := s.designSnapshots.lookup(thirdScope)
	fixturekit.Must(t, err)
	thirdPin, err := thirdOwner.Resolve(ctx, f.project)
	fixturekit.Must(t, err)
	if thirdPin.Commit != thirdCommit || thirdScope.Turn == scope.Turn {
		t.Fatalf("next turn reused an earlier snapshot: %+v", thirdPin)
	}
	_, unchanged, err := kb.LoadRevision(repo)
	fixturekit.Must(t, err)
	if unchanged != revision {
		t.Fatalf("unchanged map revision %d -> %d", revision, unchanged)
	}
	s.designSnapshots.release(secondScope)
	s.designSnapshots.release(thirdScope)
	if gitIn(t, f.home, f.project.Clone, "show-ref", "--heads") != before || gitIn(t, f.home, f.project.Clone, "rev-parse", "HEAD") != head || gitIn(t, f.home, f.project.Clone, "worktree", "list", "--porcelain") != trees {
		t.Fatal("preparation changed checkout, local branches or worktrees")
	}
	dirty, err := os.ReadFile(filepath.Join(f.project.Clone, "code"))
	fixturekit.Must(t, err)
	if string(dirty) != "dirty local content" {
		t.Fatalf("working file %q", dirty)
	}
}

func TestDesignPreparationRequiresUpstreamAndReleasesFailedSetup(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"fetch", "remote", "enqueue"} {
		t.Run(failure, func(t *testing.T) {
			s, c, f, repo := designPreparationFixture(t)
			ctx := context.Background()
			opened, err := c.OpenDesign(ctx, repo.Project())
			fixturekit.Must(t, err)
			controller := s.intake()
			var scope coreadapter.Scope
			acquire := controller.AcquireDesignSnapshots
			controller.AcquireDesignSnapshots = func(in coreadapter.Scope) (intake.DesignSnapshots, error) { scope = in; return acquire(in) }
			switch failure {
			case "fetch":
				fixturekit.Must(t, os.Rename(f.upstream, f.upstream+"-gone"))
			case "remote":
				gitIn(t, f.home, f.project.Clone, "remote", "remove", "upstream")
			case "enqueue":
				controller.EnqueueOwner = func(context.Context, *trace.Repository, trace.TurnRequest) (trace.QueuedTurn, error) {
					return trace.QueuedTurn{}, errors.New("queue unavailable")
				}
			}
			_, apiErr := controller.DesignMessage(ctx, string(opened.Design.Workstream), api.DesignMessageRequest{Text: "inspect"})
			if apiErr == nil {
				t.Fatal("preparation succeeded")
			}
			if failure != "enqueue" {
				for _, detail := range []string{string(f.project.ID), f.project.Upstream, f.project.BaseBranch} {
					if !strings.Contains(apiErr.Message, detail) {
						t.Errorf("error lacks %s: %v", detail, apiErr)
					}
				}
			}
			if scope.Turn == "" {
				t.Fatal("preparation had no turn identity")
			}
			if _, err := s.designSnapshots.lookup(scope); err == nil {
				t.Fatal("failed preparation retained owner")
			}
			th, err := repo.DesignerThread(opened.Design.Workstream)
			fixturekit.Must(t, err)
			if len(th.Turns) != 0 {
				t.Fatalf("failed setup queued %+v", th.Turns)
			}
		})
	}
}

func TestDesignPreparationRetainsRecordedMapOnRefreshFailure(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"generation", "recording"} {
		t.Run(failure, func(t *testing.T) {
			s, c, f, repo := designPreparationFixture(t)
			ctx := context.Background()
			opened, err := c.OpenDesign(ctx, repo.Project())
			fixturekit.Must(t, err)
			previous, revision, err := kb.LoadRevision(repo)
			fixturekit.Must(t, err)
			fixturekit.Must(t, os.MkdirAll(filepath.Join(f.source, "internal", "new"), 0700))
			fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "internal", "new", "code.go"), []byte("package newer\n"), 0600))
			commit := f.advance(t, "map changed")
			warnings := make(chan string, 4)
			s.reseeders.Store(repo.Project(), &kb.Reseeder{Log: func(reason string) { warnings <- reason }})
			controller := s.intake()
			if failure == "recording" {
				controller.Now = func() time.Time { return time.Time{} }
			} else {
				missingClone := filepath.Join(t.TempDir(), "missing-object-store")
				acquire := controller.AcquireDesignSnapshots
				controller.AcquireDesignSnapshots = func(scope coreadapter.Scope) (intake.DesignSnapshots, error) {
					owner, err := acquire(scope)
					return designSnapshotFunc(func(ctx context.Context, p config.Project) (intake.DesignSnapshot, error) {
						snap, err := owner.Resolve(ctx, p)
						if err == nil {
							snap.Clone = missingClone
						}
						return snap, err
					}), err
				}
			}
			scope := coreadapter.Scope{Project: string(repo.Project()), Workstream: string(opened.Design.Workstream), Thread: trace.Designer, Turn: "refresh", Role: trace.Designer}
			defer s.designSnapshots.release(scope)
			for range 2 {
				current, err := controller.DesignTurnContext(ctx, repo, scope)
				fixturekit.Must(t, err)
				if !strings.Contains(current, "- repo (") || strings.Contains(current, "internal.new") {
					t.Fatalf("context did not retain map: %s", current)
				}
			}
			got, next, err := kb.LoadRevision(repo)
			fixturekit.Must(t, err)
			a, _ := kb.Encode(previous)
			b, _ := kb.Encode(got)
			if string(a) != string(b) || revision != next {
				t.Fatalf("map revision changed %d -> %d", revision, next)
			}
			if len(warnings) != 1 {
				t.Fatalf("warnings %d", len(warnings))
			}
			if reason := <-warnings; !strings.Contains(reason, commit) {
				t.Fatalf("warning %s", reason)
			}
		})
	}
}

func TestDesignTurnLifecycleReleasesSetupAndExecutionFailures(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"directory", "execution"} {
		t.Run(failure, func(t *testing.T) {
			s, c, f, repo := designPreparationFixture(t)
			q, scope := prepareDesignMessage(t, c, repo)
			owner, err := s.designSnapshots.lookup(scope)
			fixturekit.Must(t, err)
			d := preparedDispatcher(t, s, repo, func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				return coreadapter.SessionResult{}, errors.New("execution unavailable")
			})
			d.Runner.MaxRetries = 0
			if failure == "directory" {
				d.Prepare = func(context.Context, thread.TurnInput) (coreadapter.PreparedTurn, error) {
					return coreadapter.PreparedTurn{}, errors.New("directory unavailable")
				}
				op, err := thread.TurnOperation(repo.Project(), q.Request.ID, thread.TurnInput{Workstream: q.Request.Workstream, Agent: q.Request.AgentID, Turn: q.Request.TurnID})
				fixturekit.Must(t, err)
				if _, err := d.Apply(context.Background(), op); err == nil {
					t.Fatal("setup succeeded")
				}
			} else if result := applyPrepared(t, d, q); result.Outcome != "failed" {
				t.Fatalf("result %+v", result)
			}
			if _, err := s.designSnapshots.lookup(scope); err == nil {
				t.Fatal("failure retained owner")
			}
			if _, err := owner.Resolve(context.Background(), f.project); err == nil {
				t.Fatal("failure retained live handle")
			}
		})
	}
}

func TestDesignQueuedTurnRetainsSnapshotsAfterServiceRestart(t *testing.T) {
	t.Parallel()
	s, c, f, repo := designPreparationFixture(t)
	q, scope := prepareDesignMessage(t, c, repo)
	commit := gitIn(t, f.home, f.source, "rev-parse", "HEAD")
	oldOwner, err := s.designSnapshots.lookup(scope)
	fixturekit.Must(t, err)
	c.Close()
	fixturekit.Must(t, s.Close())
	if _, err := oldOwner.Resolve(context.Background(), f.project); err == nil {
		t.Fatal("stopped service retained turn handle")
	}
	f.advance(t, "after restart")
	s, c = start(t, s.options)
	_ = c
	repo, err = s.repository(f.project.ID)
	fixturekit.Must(t, err)
	d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if p.Scope != scope {
			t.Errorf("recovered scope %+v", p.Scope)
		}
		owner, err := s.designSnapshots.lookup(scope)
		fixturekit.Must(t, err)
		pin, err := owner.Resolve(ctx, f.project)
		fixturekit.Must(t, err)
		if pin.Commit != commit {
			t.Errorf("recovered commit %s, want %s", pin.Commit, commit)
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "design-session"}, FinalResponse: "recovered"}, nil
	})
	applyPrepared(t, d, q)
	if _, err := s.designSnapshots.lookup(scope); err == nil {
		t.Fatal("recovered turn retained snapshots")
	}
}

func TestLegacyDesignTurnUsesItsManagerScopeAndReleasesSnapshots(t *testing.T) {
	t.Parallel()
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "fetch failure"}[failure], func(t *testing.T) {
			s, c, f, repo := designPreparationFixture(t)
			ctx := context.Background()
			opened, err := c.OpenDesign(ctx, repo.Project())
			fixturekit.Must(t, err)
			manager, err := repo.ManagerThread(opened.Design.Workstream)
			fixturekit.Must(t, err)
			profile, err := s.current().NamedProfile("default")
			fixturekit.Must(t, err)
			q, err := repo.EnqueueTurn(ctx, trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "legacy-request", Revision: 1, Project: repo.Project(), Workstream: opened.Design.Workstream, At: s.now(), Actor: intake.OwnerActor, Cause: "owner-message"}, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "legacy-turn", Profile: profile, Context: "stale context", SystemPrompt: "retained legacy system prompt", Prompt: "inspect"})
			fixturekit.Must(t, err)
			scope := coreadapter.Scope{Project: string(repo.Project()), Workstream: string(opened.Design.Workstream), Thread: manager.Identity.ThreadID, Turn: q.Request.TurnID, Role: trace.Manager}
			commit := f.advance(t, "legacy upstream")
			if failure {
				fixturekit.Must(t, os.Rename(f.upstream, f.upstream+"-gone"))
			}
			calls := 0
			d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				calls++
				if p.Scope != scope || len(p.Context) != 1 || !strings.Contains(p.Context[0], "The trace charter is authoritative") {
					t.Errorf("legacy handoff %+v", p)
				}
				owner, err := s.designSnapshots.lookup(scope)
				fixturekit.Must(t, err)
				pin, err := owner.Resolve(ctx, f.project)
				fixturekit.Must(t, err)
				if pin.Commit != commit {
					t.Errorf("legacy pin %+v", pin)
				}
				if p.SystemPrompt != "retained legacy system prompt" || !strings.Contains(p.Context[0], "one commit for this turn") {
					t.Errorf("legacy prompt or current guidance: %+v", p)
				}
				out, err := designReadTool(t, scopedDesignTurns(t, s, repo), p.Scope).Handle(ctx, json.RawMessage(`{"path":"code"}`))
				if err != nil || !strings.Contains(string(out), commit) || !strings.Contains(string(out), "legacy upstream") {
					t.Errorf("legacy upstream read: %s %v", out, err)
				}
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "design-session"}, FinalResponse: "inspected"}, nil
			})
			result := applyPrepared(t, d, q)
			want := "idle"
			if failure {
				want = "failed"
			}
			if result.Outcome != want || calls != map[bool]int{false: 1, true: 0}[failure] {
				t.Fatalf("result %+v calls %d", result, calls)
			}
			if _, err := s.designSnapshots.lookup(scope); err == nil {
				t.Fatal("legacy turn retained owner")
			}
		})
	}
}

func TestDesignDeferredTurnRetainsItsPinsUntilTerminalAdmission(t *testing.T) {
	t.Parallel()
	for _, terminal := range []admission.Disposition{admission.Actionable, admission.Obsolete} {
		t.Run(string(terminal), func(t *testing.T) {
			s, c, f, repo := designPreparationFixture(t)
			q, scope := prepareDesignMessage(t, c, repo)
			owner, err := s.designSnapshots.lookup(scope)
			fixturekit.Must(t, err)
			first, err := owner.Resolve(context.Background(), f.project)
			fixturekit.Must(t, err)
			f.advance(t, "while deferred")
			calls := 0
			d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				calls++
				pin, err := owner.Resolve(ctx, f.project)
				fixturekit.Must(t, err)
				if pin.Commit != first.Commit {
					t.Errorf("deferred pin %+v", pin)
				}
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "resumed"}}, nil
			})
			state := admission.Pending
			now := s.now()
			d.Runner.Now = func() time.Time { return now }
			d.Runner.Assess = func(context.Context, trace.TurnRequest) admission.Assessment {
				return admission.Assessment{Disposition: state, Complete: true, Explanation: "test admission", Evidence: []admission.Evidence{{Ref: "owner", Version: "1"}}}
			}
			op, err := thread.TurnOperation(repo.Project(), q.Request.ID, thread.TurnInput{Workstream: q.Request.Workstream, Agent: q.Request.AgentID, Turn: q.Request.TurnID})
			fixturekit.Must(t, err)
			var blocked *admission.Blocked
			if _, err := d.Apply(context.Background(), op); !errors.As(err, &blocked) {
				t.Fatalf("deferral %v", err)
			}
			if _, err := s.designSnapshots.lookup(scope); err != nil {
				t.Fatalf("deferred turn lost owner: %v", err)
			}
			state = terminal
			now = now.Add(time.Hour)
			result, err := d.Apply(context.Background(), op)
			fixturekit.Must(t, err)
			want, callsWant := "idle", 1
			if terminal == admission.Obsolete {
				want, callsWant = "suppressed", 0
			}
			if result.Outcome != want || calls != callsWant {
				t.Fatalf("result %+v calls %d", result, calls)
			}
			if _, err := s.designSnapshots.lookup(scope); err == nil {
				t.Fatal("terminal admission retained owner")
			}
		})
	}
}

func TestDesignAdoptedResultReleasesTurnSnapshots(t *testing.T) {
	t.Parallel()
	s, c, _, repo := designPreparationFixture(t)
	q, scope := prepareDesignMessage(t, c, repo)
	_, err := repo.ClaimTurn(context.Background(), q.Request.Workstream, q.Request.AgentID, "client-claim", "/client/design", s.now())
	fixturekit.Must(t, err)
	d := preparedDispatcher(t, s, repo, func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		t.Fatal("adoption executed a new turn")
		return coreadapter.SessionResult{}, nil
	})
	_, err = d.Runner.Adopt(context.Background(), q.Request.Workstream, q.Request.AgentID, q.Request.TurnID, coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: q.Request.Profile.Backend, ID: "client-session"}, FinalResponse: "done"}, nil)
	fixturekit.Must(t, err)
	if _, err := s.designSnapshots.lookup(scope); err == nil {
		t.Fatal("adopted result retained snapshots")
	}
}
