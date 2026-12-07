package service

import (
	"context"
	"os"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func assertDesignScopeRetired(t *testing.T, s *Service, scope coreadapter.Scope, project config.Project, owner intake.DesignSnapshots) {
	t.Helper()
	ctx := context.Background()
	if owner != nil {
		if _, err := owner.Resolve(ctx, project); err == nil {
			t.Fatal("terminal design handle remained usable")
		}
	}
	if _, err := s.designSnapshots.lookup(scope); err == nil {
		t.Fatal("terminal design scope remained available")
	}
	if _, err := s.designSnapshots.restore(ctx, scope); err == nil {
		t.Fatal("terminal design scope restored")
	}
	if _, err := s.designSnapshots.acquire(scope); err == nil {
		t.Fatal("terminal design scope acquired")
	}
	restarted := designSnapshotRegistry{directory: s.designSnapshots.directory}
	defer restarted.closeAll()
	if _, err := restarted.restore(ctx, scope); err == nil {
		t.Fatal("terminal design scope restored after restart")
	}
	if _, err := restarted.acquire(scope); err == nil {
		t.Fatal("terminal design scope acquired after restart")
	}
}

func TestDesignStartupRecoveryRetiresTerminalSnapshots(t *testing.T) {
	t.Parallel()
	for _, role := range []string{trace.Designer, trace.Manager} {
		for _, state := range []string{"claimed", "unclaimed", "settled"} {
			t.Run(role+"/"+state, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				s, c, f, repo := designPreparationFixture(t)
				opened, err := c.OpenDesign(ctx, repo.Project())
				fixturekit.Must(t, err)
				th, err := repo.Thread(opened.Design.Workstream, role)
				fixturekit.Must(t, err)
				profile, err := s.current().NamedProfile("default")
				fixturekit.Must(t, err)
				q, err := repo.EnqueueTurn(ctx, trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "interrupted-request", Revision: 1, Project: repo.Project(), Workstream: opened.Design.Workstream, At: s.now(), Actor: intake.OwnerActor, Cause: "owner-message"}, AgentID: role, ThreadID: th.Identity.ThreadID, TurnID: "interrupted-turn", Profile: profile, Prompt: "inspect"})
				fixturekit.Must(t, err)
				scope := coreadapter.Scope{Project: string(repo.Project()), Workstream: string(opened.Design.Workstream), Unit: q.Request.Unit, Thread: q.Request.ThreadID, Turn: q.Request.TurnID, Role: role}
				_, err = s.intake().DesignTurnContext(ctx, repo, scope)
				fixturekit.Must(t, err)
				owner, err := s.designSnapshots.lookup(scope)
				fixturekit.Must(t, err)
				pin, err := owner.Resolve(ctx, f.project)
				fixturekit.Must(t, err)
				directory := sessionDirectories(s.current(), repo.Project(), opened.Design.Workstream, th.Identity, scope.Turn)[0]
				fixturekit.Must(t, os.MkdirAll(directory, 0700))
				if state != "unclaimed" {
					_, err = repo.ClaimTurn(ctx, opened.Design.Workstream, role, "recovery-claim", directory, s.now())
					fixturekit.Must(t, err)
				}
				fixturekit.Must(t, s.Close())
				if state == "settled" {
					r, err := trace.Open(s.current().Root, f.project)
					fixturekit.Must(t, err)
					fixturekit.Must(t, r.AbandonTurn(ctx, opened.Design.Workstream, role, scope.Turn, s.now()))
					fixturekit.Must(t, r.Close())
				}
				next := f.advance(t, "fresh continuation")
				if next == pin.Commit {
					t.Fatal("upstream did not advance")
				}
				s, _ = start(t, s.options)
				repo, err = s.repository(f.project.ID)
				fixturekit.Must(t, err)
				settled, err := repo.Thread(opened.Design.Workstream, role)
				fixturekit.Must(t, err)
				if settled.Turns[0].Status() != "interrupted" || settled.Turns[0].CompletedAt.IsZero() {
					t.Fatalf("startup did not settle interruption: %+v", settled)
				}
				assertDesignScopeRetired(t, s, scope, f.project, owner)
				fixturekit.Must(t, s.recoverManager(ctx, repo, opened.Design.Workstream, role, role, scope.Turn))
				continued, err := repo.Thread(opened.Design.Workstream, role)
				fixturekit.Must(t, err)
				continuation := continued.Turns[len(continued.Turns)-1]
				if continuation.Request.TurnID == scope.Turn || continuation.Request.ParentTurn != scope.Turn {
					t.Fatalf("continuation identity: %+v", continuation.Request)
				}
				d := preparedDispatcher(t, s, repo, func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					if p.Scope.Role != role || p.Scope.Thread != scope.Thread || p.Scope.Turn == scope.Turn {
						t.Fatalf("continuation scope: %+v", p.Scope)
					}
					owner, err := s.designSnapshots.lookup(p.Scope)
					fixturekit.Must(t, err)
					fresh, err := owner.Resolve(ctx, f.project)
					if err != nil || fresh.Commit != next {
						t.Fatalf("continuation snapshot: %+v %v", fresh, err)
					}
					return coreadapter.SessionResult{FinalResponse: "inspected"}, nil
				})
				applyPrepared(t, d, continuation)
				fixturekit.Must(t, s.Close())
				s, _ = start(t, s.options)
				assertDesignScopeRetired(t, s, scope, f.project, nil)
			})
		}
	}
}
