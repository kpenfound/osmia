package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/kb"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type designReadHost struct{ tools []coreadapter.Tool }

func (h *designReadHost) Host(_ context.Context, r coreadapter.HostRequest) (coreadapter.HostedMCP, error) {
	h.tools = r.Tools
	return coreadapter.HostedMCP{Endpoint: coreadapter.Endpoint{URL: "http://local", Token: "token", BearerTokenEnvironment: coreadapter.TokenEnvironment}, Lease: stableLease{}}, nil
}

func scopedDesignTurns(t *testing.T, s *Service, r *trace.Repository) *isolation.Turns {
	t.Helper()
	opts := Enforce(s.options, Enforcement{})
	opts.controls.service.Store(s)
	bound, err := opts.Threads(r, s.current().For(r.Project()))
	fixturekit.Must(t, err)
	return bound.(thread.Dispatcher).Runner.Turns.(*questions.Turns).Turns.(*verdictTurns).Turns.(*reportingTurns).Turns.(*retriedTurns).Turns.(*isolation.Turns)
}

func designReadTool(t *testing.T, turns *isolation.Turns, scope coreadapter.Scope) coreadapter.Tool {
	t.Helper()
	tools, err := turns.Scoped(context.Background(), scope)
	fixturekit.Must(t, err)
	for _, tool := range tools {
		if tool.Name == intake.DesignReadRepoToolName {
			return tool
		}
	}
	t.Fatal("read_repo missing")
	return coreadapter.Tool{}
}

func TestDesignPreparedReadsRetainPinsAcrossScopesAndRehosting(t *testing.T) {
	ctx := context.Background()
	realGit, err := exec.LookPath("git")
	fixturekit.Must(t, err)
	counter := t.TempDir()
	calls := filepath.Join(counter, "calls")
	fixturekit.Must(t, os.WriteFile(filepath.Join(counter, "git"), []byte("#!/bin/sh\ncase \" $* \" in\n*' fetch '*) echo \"$2\" >> '"+calls+"';;\nesac\nexec '"+realGit+"' \"$@\"\n"), 0700))
	t.Setenv("PATH", counter+string(os.PathListSeparator)+os.Getenv("PATH"))
	count := func(clone string) int {
		data, err := os.ReadFile(calls)
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		fixturekit.Must(t, err)
		n := 0
		for _, line := range strings.Split(string(data), "\n") {
			if line == clone {
				n++
			}
		}
		return n
	}
	s, c, f, repo := designPreparationFixture(t)
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "lines"), []byte(strings.Repeat("line\n", 1100)), 0600))
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "large"), []byte(strings.Repeat("x", 65537)), 0600))
	fixturekit.Must(t, os.Symlink("code", filepath.Join(f.source, "link")))
	first := f.advance(t, "first upstream")
	lazy := newSnapshotFixture(t)
	lazy.project.Upstream = "acme/widgets"
	added, err := c.AddProject(ctx, api.ProjectAddRequest{Name: "lazy", Upstream: lazy.project.Upstream, Clone: lazy.project.Clone, BaseBranch: "main"})
	fixturekit.Must(t, err)
	lazy.project = s.current().For(added.Project.ID).Project
	lazyCommit := lazy.advance(t, "lazy upstream")
	unused := newSnapshotFixture(t)
	added, err = c.AddProject(ctx, api.ProjectAddRequest{Name: "unused", Upstream: unused.project.Upstream, Clone: unused.project.Clone, BaseBranch: "main"})
	fixturekit.Must(t, err)
	_ = added
	fixturekit.Must(t, os.Rename(unused.upstream, unused.upstream+"-gone"))
	baseCount, lazyCount, unusedCount := count(f.project.Clone), count(lazy.project.Clone), count(unused.project.Clone)
	q, scope := prepareDesignMessage(t, c, repo)
	if count(f.project.Clone) != baseCount+1 || count(lazy.project.Clone) != lazyCount || count(unused.project.Clone) != unusedCount {
		t.Fatalf("preparation fetch counts: brief %d (base %d), lazy %d (base %d), unused %d (base %d)", count(f.project.Clone), baseCount, count(lazy.project.Clone), lazyCount, count(unused.project.Clone), unusedCount)
	}
	secondCommit := f.advance(t, "second upstream")
	q2, scope2 := prepareDesignMessage(t, c, repo)
	turns := scopedDesignTurns(t, s, repo)
	var late coreadapter.Tool
	read := func(tool coreadapter.Tool, in string, wantProject config.Project, wantCommit, wantContent string) map[string]any {
		t.Helper()
		out, err := tool.Handle(ctx, json.RawMessage(in))
		fixturekit.Must(t, err)
		var got map[string]any
		fixturekit.Must(t, json.Unmarshal(out, &got))
		if got["repo"] != string(wantProject.ID) || got["upstream"] != wantProject.Upstream || got["branch"] != wantProject.BaseBranch || got["commit"] != wantCommit {
			t.Fatalf("provenance: %s", out)
		}
		if wantContent != "" && got["content"] != wantContent {
			t.Fatalf("content: %s", out)
		}
		return got
	}
	d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		tool := designReadTool(t, turns, p.Scope)
		late = tool
		read(tool, `{"path":"code"}`, f.project, first, "first upstream")
		concurrent := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			read(designReadTool(t, scopedDesignTurns(t, s, repo), p.Scope), `{"path":"code"}`, f.project, secondCommit, "second upstream")
			return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "other"}, FinalResponse: "read"}, nil
		})
		applyPrepared(t, concurrent, q2)
		if _, err := s.designSnapshots.lookup(scope2); err == nil {
			t.Fatal("second execution retained pins")
		}
		rebuilt := designReadTool(t, scopedDesignTurns(t, s, repo), p.Scope)
		read(rebuilt, `{"path":"code"}`, f.project, first, "first upstream")
		host := &designReadHost{}
		turns.Hosts = host
		_, lease, err := s.designToolRehost(repo, turns)(ctx, p.Scope, isolation.Files{}, coreadapter.Capabilities{Tools: []string{intake.DesignReadRepoToolName}})
		fixturekit.Must(t, err)
		if len(host.tools) != 1 {
			t.Fatalf("hosted tools %+v", host.tools)
		}
		read(host.tools[0], `{"path":"code"}`, f.project, first, "first upstream")
		fixturekit.Must(t, lease.Release(ctx))
		read(tool, `{"path":"code"}`, f.project, first, "first upstream")
		got := read(tool, `{"path":".","start":2,"lines":2}`, f.project, first, "")
		if got["total"] != float64(3) || len(got["files"].([]any)) != 2 || got["files"].([]any)[0] != "large" || got["files"].([]any)[1] != "lines" {
			t.Fatalf("directory pagination: %+v", got)
		}
		got = read(tool, `{"path":"lines"}`, f.project, first, "")
		if strings.Count(got["content"].(string), "\n") != 199 {
			t.Fatal("default line count")
		}
		got = read(tool, `{"path":"lines","start":2,"lines":1000}`, f.project, first, "")
		if strings.Count(got["content"].(string), "\n") != 999 {
			t.Fatal("maximum line count")
		}
		for _, in := range []string{`{"path":"../code"}`, `{"path":"/code"}`, `{"path":"link"}`, `{"path":"large"}`, `{"lines":1001}`, `{"start":-1}`, `{"other":1}`, `{"repo":"missing"}`} {
			if out, err := tool.Handle(ctx, json.RawMessage(in)); err == nil || len(out) != 0 {
				t.Fatalf("invalid read %s: %s %v", in, out, err)
			}
		}
		forged := p.Scope
		forged.Unit = "foreign"
		if _, err := designReadTool(t, turns, forged).Handle(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("foreign scope read code")
		}
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				out, err := tool.Handle(ctx, json.RawMessage(`{"repo":"`+string(lazy.project.ID)+`","path":"code"}`))
				if err != nil || !strings.Contains(string(out), lazyCommit) || !strings.Contains(string(out), "lazy upstream") {
					t.Errorf("concurrent lazy read: %s %v", out, err)
				}
			})
		}
		group.Wait()
		fixturekit.Must(t, os.Rename(lazy.upstream, lazy.upstream+"-gone"))
		read(rebuilt, `{"repo":"`+string(lazy.project.ID)+`","path":"code"}`, lazy.project, lazyCommit, "lazy upstream")
		if count(f.project.Clone) != baseCount+2 || count(lazy.project.Clone) != lazyCount+1 || count(unused.project.Clone) != unusedCount {
			t.Fatal("read or reconstruction fetched again")
		}
		_, err = c.RemoveProject(ctx, lazy.project.ID)
		fixturekit.Must(t, err)
		if out, err := rebuilt.Handle(ctx, json.RawMessage(`{"repo":"`+string(lazy.project.ID)+`","path":"code"}`)); err == nil || len(out) != 0 || !strings.Contains(err.Error(), "not an active project") {
			t.Fatalf("inactive project read: %s %v", out, err)
		}
		s.designSnapshots.release(p.Scope)
		if _, err := tool.Handle(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("released owner recreated")
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "design"}, FinalResponse: "read"}, nil
	})
	applyPrepared(t, d, q)
	if _, err := s.designSnapshots.lookup(scope); err == nil {
		t.Fatal("completed execution retained pins")
	}
	if _, err := late.Handle(ctx, json.RawMessage(`{}`)); err == nil {
		t.Fatal("completed turn still reads")
	}
}

func TestDesignReadsUseFetchedCommitWhenMapRecordingFails(t *testing.T) {
	t.Parallel()
	s, c, f, repo := designPreparationFixture(t)
	ctx := context.Background()
	opened, err := c.OpenDesign(ctx, repo.Project())
	fixturekit.Must(t, err)
	_, revision, err := kb.LoadRevision(repo)
	fixturekit.Must(t, err)
	fixturekit.Must(t, os.MkdirAll(filepath.Join(f.source, "internal", "new"), 0700))
	fixturekit.Must(t, os.WriteFile(filepath.Join(f.source, "internal", "new", "code.go"), []byte("package newer"), 0600))
	commit := f.advance(t, "map recording failure")
	warnings := make(chan string, 2)
	s.reseeders.Store(repo.Project(), &kb.Reseeder{Log: func(reason string) { warnings <- reason }})
	controller := s.intake()
	controller.Now = func() time.Time { return time.Time{} }
	scope := coreadapter.Scope{Project: string(repo.Project()), Workstream: string(opened.Design.Workstream), Thread: trace.Designer, Turn: "map-read", Role: trace.Designer}
	current, err := controller.DesignTurnContext(ctx, repo, scope)
	fixturekit.Must(t, err)
	if len(warnings) != 1 {
		t.Fatalf("map warnings %d", len(warnings))
	}
	if strings.Contains(current, "internal.new") {
		t.Fatal("failed recording changed context map")
	}
	_, gotRevision, err := kb.LoadRevision(repo)
	fixturekit.Must(t, err)
	if gotRevision != revision {
		t.Fatal("failed map recording changed revision")
	}
	profile, err := s.current().NamedProfile("default")
	fixturekit.Must(t, err)
	q, err := repo.EnqueueTurn(ctx, trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "map-read-request", Revision: 1, Project: repo.Project(), Workstream: opened.Design.Workstream, At: s.now(), Actor: intake.OwnerActor, Cause: "owner-message"}, AgentID: trace.Designer, ThreadID: scope.Thread, TurnID: scope.Turn, Profile: profile, Context: current, Prompt: "inspect"})
	fixturekit.Must(t, err)
	d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		out, err := designReadTool(t, scopedDesignTurns(t, s, repo), p.Scope).Handle(ctx, json.RawMessage(`{"path":"internal/new/code.go"}`))
		if err != nil || !strings.Contains(string(out), commit) || !strings.Contains(string(out), "package newer") {
			t.Errorf("read with retained map: %s %v", out, err)
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "map"}, FinalResponse: "read"}, nil
	})
	applyPrepared(t, d, q)
}
