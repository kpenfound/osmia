package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/projectstore"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type designRehostHost struct {
	coreadapter.MCPHosts
	fail atomic.Bool
}

func (h *designRehostHost) Host(ctx context.Context, req coreadapter.HostRequest) (coreadapter.HostedMCP, error) {
	if h.fail.Load() {
		return coreadapter.HostedMCP{}, errors.New("hosting unavailable")
	}
	return h.MCPHosts.Host(ctx, req)
}

func restartDesignTools(t *testing.T, s *Service, repo *trace.Repository, host coreadapter.MCPHosts) *isolation.Turns {
	t.Helper()
	opts := Enforce(s.options, Enforcement{Hosts: host})
	opts.controls.service.Store(s)
	bound, err := opts.Threads(repo, s.current().For(repo.Project()))
	fixturekit.Must(t, err)
	return bound.(thread.Dispatcher).Runner.Turns.(*questions.Turns).Turns.(*verdictTurns).Turns.(*reportingTurns).Turns.(*retriedTurns).Turns.(*isolation.Turns)
}

func TestDesignRemoteAdoptionRestoresPreparedAndLazySnapshots(t *testing.T) {
	runDesignRemoteAdoption(t, "result")
}

func TestDesignExpiredRemoteAdoptionRetiresSnapshots(t *testing.T) {
	runDesignRemoteAdoption(t, "expired")
}

func TestDesignUnattachedRemoteTurnRetiresSnapshotsAfterStartupHold(t *testing.T) {
	runDesignRemoteAdoption(t, "unattached")
}

func runDesignRemoteAdoption(t *testing.T, terminal string) {
	t.Helper()
	interrupted := terminal != "result"
	var elapsed atomic.Int64
	at := time.Now().UTC()
	ctx := context.Background()
	rig := newTransferRigWith(t, func(opts *Options) {
		opts.Workstreams = nil
		opts.Reconciliation.Now = func() time.Time { return at.Add(time.Duration(elapsed.Load())) }
		cfg, err := projectstore.LoadConfig(opts.Config)
		fixturekit.Must(t, err)
		repo, err := trace.Create(ctx, cfg.Root, cfg.Project, fixturekit.DemoStart, ownerActor)
		fixturekit.Must(t, err)
		fixturekit.Must(t, repo.Close())
		opts.ClientIdentity = func(r *http.Request) (fleet.Identity, error) {
			id := r.Header.Get(testNodeHeader)
			return fleet.Identity{ID: id, Name: id}, nil
		}
	})
	s := rig.s
	c := NewClient(s.Socket())
	defer c.Close()
	intakefixture.WriteCharter(t, c, fixturekit.Project, "1. Retain reference documents.\n")
	f, lazy := newSnapshotFixture(t), newSnapshotFixture(t)
	for _, project := range []*snapshotFixture{&f, &lazy} {
		added, err := c.AddProject(ctx, api.ProjectAddRequest{Name: string(project.project.ID), Upstream: project.project.Upstream, Clone: project.project.Clone, BaseBranch: "main"})
		fixturekit.Must(t, err)
		project.project = s.current().For(added.Project.ID).Project
	}
	intakefixture.WriteCharter(t, c, f.project.ID, "1. Preserve turn consistency.\n")
	intakefixture.WriteCharter(t, c, lazy.project.ID, "1. Preserve lazy pins.\n")
	repo, err := s.repository(f.project.ID)
	fixturekit.Must(t, err)
	first, lazyFirst := f.advance(t, "brief A"), lazy.advance(t, "lazy A")
	realGit, err := exec.LookPath("git")
	fixturekit.Must(t, err)
	calls := filepath.Join(t.TempDir(), "fetches")
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n*' fetch '*) printf '%s\\n' \"$*\" >> '" + calls + "';;\nesac\nexec " + realGit + " \"$@\"\n"
	fixturekit.Must(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	count := func(project config.Project) int {
		data, err := os.ReadFile(calls)
		fixturekit.Must(t, err)
		n := 0
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, project.Clone) {
				n++
			}
		}
		return n
	}
	q, scope := prepareDesignMessage(t, c, repo)
	if count(f.project) != 1 || count(lazy.project) != 0 {
		t.Fatal("preparation fetched outside the brief")
	}
	host := newCTUpstream(t)
	turns := restartDesignTools(t, s, repo, host)
	r := &ctRig{transferRig: rig, fr: &fleetRig{s: s, base: rig.base}, up: host}
	client := r.client(t, "design-node")
	s.clients.SetChooser(func(context.Context, coreadapter.Scope, coreadapter.Profile) (fleet.Identity, bool) {
		return fleet.Identity{ID: "design-node", Name: "design-node"}, true
	})
	authority := preparedDispatcher(t, s, repo, nil).Runner.StartRefresh(q.Request)
	session := t.TempDir()
	_, err = repo.ClaimTurn(ctx, q.Request.Workstream, q.Request.AgentID, "design-claim", session, s.now())
	fixturekit.Must(t, err)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := turns.Run(runCtx, coreadapter.PreparedTurn{Scope: scope, Task: q.Request.Task, BeforeStart: authority, Profile: q.Request.Profile, SessionDirectory: session, Context: []string{q.Request.Context}, Prompt: q.Request.Prompt})
		finished <- err
	}()
	var offer api.TurnOffer
	select {
	case offer = <-client.offers:
	case err := <-finished:
		t.Fatalf("execution before offer: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("no design offer")
	}
	client.claim(offer)
	status, body := client.post(api.ClientRoute(client.lease, "turns/"+scope.Turn+"/claim"), api.ClaimRequest{Start: &offer.Task, Token: offer.ToolToken})
	if status != http.StatusOK || !strings.Contains(string(body), api.ClaimTaken) {
		t.Fatalf("final-start authorization: %d %s", status, body)
	}
	check := func(client *ctClient, token string, project config.Project, commit, content string) {
		t.Helper()
		for _, path := range []string{"code", "."} {
			raw, err := json.Marshal(map[string]any{"repo": project.ID, "path": path})
			fixturekit.Must(t, err)
			status, body := client.tool(scope.Turn, token, intake.DesignReadRepoToolName, string(raw))
			if status != http.StatusOK {
				t.Fatalf("read %s: %d %s", path, status, body)
			}
			var out map[string]any
			fixturekit.Must(t, json.Unmarshal([]byte(body), &out))
			if out["repo"] != string(project.ID) || out["upstream"] != project.Upstream || out["branch"] != "main" || out["commit"] != commit {
				t.Fatalf("provenance: %s", body)
			}
			if path == "code" && out["content"] != content {
				t.Fatalf("content: %s", body)
			}
			if path == "." && !strings.Contains(body, "code") {
				t.Fatalf("directory: %s", body)
			}
		}
	}
	check(client, offer.ToolToken, f.project, first, "brief A")
	check(client, offer.ToolToken, lazy.project, lazyFirst, "lazy A")
	owner, err := s.designSnapshots.lookup(scope)
	fixturekit.Must(t, err)
	fixturekit.Must(t, s.Close())
	cancel()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("old tool execution did not close")
	}
	if _, err := owner.Resolve(ctx, f.project); err == nil {
		t.Fatal("shutdown retained local handle")
	}
	next, lazyNext := f.advance(t, "brief B"), lazy.advance(t, "lazy B")
	fixturekit.Must(t, os.Rename(f.upstream, f.upstream+"-away"))
	fixturekit.Must(t, os.Rename(lazy.upstream, lazy.upstream+"-away"))
	s, _ = start(t, s.options)
	repo, err = s.repository(f.project.ID)
	fixturekit.Must(t, err)
	if !s.clients.Held(scope.Turn) {
		t.Fatal("startup did not hold the remote design turn")
	}
	var back *ctClient
	var restoredOwner intake.DesignSnapshots
	if terminal == "unattached" {
		restartDesignTools(t, s, repo, host)
	} else {
		retryHost := &designRehostHost{MCPHosts: host}
		retryHost.fail.Store(true)
		restartDesignTools(t, s, repo, retryHost)
		backRig := &ctRig{transferRig: &transferRig{s: s, base: "http://" + s.TailnetAddr()}, fr: &fleetRig{s: s, base: "http://" + s.TailnetAddr()}, up: host}
		back = backRig.client(t, "design-node")
		reconnect := hello(2)
		reconnect.Lease = back.lease
		reconnect.Running = []string{scope.Turn}
		recordPath := s.designSnapshots.path(scope)
		record, err := os.ReadFile(recordPath)
		fixturekit.Must(t, err)
		fixturekit.Must(t, os.WriteFile(recordPath, []byte("{"), 0600))
		failed, reply := backRig.fr.connect(t, "design-node", reconnect)
		if reply.status != http.StatusOK || len(failed.Turns) != 1 || failed.Turns[0].Answer == api.TurnReattached {
			t.Fatalf("invalid snapshots reattached: %d %s", reply.status, reply.body)
		}
		if _, err := s.designSnapshots.lookup(scope); err == nil {
			t.Fatal("invalid snapshots published an owner")
		}
		fixturekit.Must(t, os.WriteFile(recordPath, record, 0600))
		failed, reply = backRig.fr.connect(t, "design-node", reconnect)
		if reply.status != http.StatusOK || len(failed.Turns) != 1 || failed.Turns[0].Answer == api.TurnReattached {
			t.Fatalf("failed hosting reattached: %d %s", reply.status, reply.body)
		}
		if _, err := s.designSnapshots.lookup(scope); err != nil {
			t.Fatalf("hosting failure retired snapshots: %v", err)
		}
		retryHost.fail.Store(false)
		response, reply := backRig.fr.connect(t, "design-node", reconnect)
		if reply.status != http.StatusOK || len(response.Turns) != 1 || response.Turns[0].Answer != api.TurnReattached {
			t.Fatalf("reattach: %d %s", reply.status, reply.body)
		}
		token := response.Turns[0].Token
		check(back, token, f.project, first, "brief A")
		check(back, token, lazy.project, lazyFirst, "lazy A")
		if count(f.project) != 1 || count(lazy.project) != 1 {
			t.Fatal("adoption or reads refetched snapshots")
		}
		if _, err := s.designSnapshots.lookup(scope); err != nil {
			t.Fatal(err)
		}
		restoredOwner, err = s.designSnapshots.lookup(scope)
		fixturekit.Must(t, err)
	}
	if interrupted {
		elapsed.Add(int64(10 * time.Minute))
		s.fleet.Expire()
		s.recoverExpiredHolds(ctx)
		elapsed.Add(int64(10 * time.Minute))
		s.recoverExpiredHolds(ctx)
		settled, err := repo.Thread(q.Request.Workstream, q.Request.AgentID)
		fixturekit.Must(t, err)
		if settled.Turns[0].Status() != "interrupted" || settled.Turns[0].CompletedAt.IsZero() {
			t.Fatalf("expired design turn did not settle: %+v", settled)
		}
		assertDesignScopeRetired(t, s, scope, f.project, restoredOwner)
	} else {
		if answer := back.result(scope.Turn, coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: q.Request.Profile.Backend, ID: "design-session"}, FinalResponse: "inspected"}); answer != api.ViewAccepted {
			t.Fatalf("result: %s", answer)
		}
	}
	deadline := time.After(10 * time.Second)
	wait, closeChanges := serviceChanges(t, s)
	defer closeChanges()
	for {
		if _, err := s.designSnapshots.lookup(scope); err != nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("terminal adoption retained pins")
		default:
			wait()
		}
	}
	restarted := designSnapshotRegistry{directory: s.designSnapshots.directory}
	if _, err := restarted.restore(ctx, scope); err == nil {
		t.Fatal("terminal turn restored")
	}
	if _, err := restarted.acquire(scope); err == nil {
		t.Fatal("terminal turn acquired")
	}
	fixturekit.Must(t, os.Rename(f.upstream+"-away", f.upstream))
	fixturekit.Must(t, os.Rename(lazy.upstream+"-away", lazy.upstream))
	if interrupted {
		fixturekit.Must(t, s.Close())
		s, _ = start(t, s.options)
		repo, err = s.repository(f.project.ID)
		fixturekit.Must(t, err)
		assertDesignScopeRetired(t, s, scope, f.project, nil)
		fixturekit.Must(t, s.recoverManager(ctx, repo, q.Request.Workstream, scope.Role, q.Request.AgentID, scope.Turn))
		continued, err := repo.Thread(q.Request.Workstream, q.Request.AgentID)
		fixturekit.Must(t, err)
		continuation := continued.Turns[len(continued.Turns)-1]
		if continuation.Request.ParentTurn != scope.Turn || continuation.Request.TurnID == scope.Turn {
			t.Fatalf("continuation identity: %+v", continuation.Request)
		}
		d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			owner, err := s.designSnapshots.lookup(p.Scope)
			fixturekit.Must(t, err)
			for _, want := range []struct {
				project config.Project
				commit  string
			}{{f.project, next}, {lazy.project, lazyNext}} {
				pin, err := owner.Resolve(ctx, want.project)
				if err != nil || pin.Commit != want.commit {
					t.Fatalf("continuation pin %+v: %v", pin, err)
				}
			}
			return coreadapter.SessionResult{FinalResponse: "inspected"}, nil
		})
		applyPrepared(t, d, continuation)
		if count(f.project) != 2 || count(lazy.project) != 2 {
			t.Fatal("continuation did not fetch each project afresh")
		}
		return
	}
	c2 := NewClient(s.Socket())
	defer c2.Close()
	_, scope2 := prepareDesignMessage(t, c2, repo)
	_, err = repo.ClaimTurn(ctx, config.WorkstreamID(scope2.Workstream), q.Request.AgentID, "next-claim", session, s.now())
	fixturekit.Must(t, err)
	tool := designReadTool(t, restartDesignTools(t, s, repo, host), scope2)
	owner2, err := s.designSnapshots.lookup(scope2)
	fixturekit.Must(t, err)
	for _, want := range []struct {
		project config.Project
		commit  string
	}{{f.project, next}, {lazy.project, lazyNext}} {
		raw, err := json.Marshal(map[string]any{"repo": want.project.ID, "path": "code"})
		fixturekit.Must(t, err)
		out, err := tool.Handle(ctx, raw)
		fixturekit.Must(t, err)
		if !strings.Contains(string(out), want.commit) {
			t.Fatalf("new turn read: %s", out)
		}
		pin, err := owner2.Resolve(ctx, want.project)
		if err != nil || pin.Commit != want.commit {
			t.Fatalf("new turn snapshot %+v: %v", pin, err)
		}
	}
	if count(f.project) != 2 || count(lazy.project) != 2 {
		t.Fatal("new turn did not fetch each project once")
	}
	s.designSnapshots.release(scope2)
}
