package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSharedDeltaRecoveryRetainsOriginalDeliveryAndBound(t *testing.T) {
	t.Parallel()
	for _, exhausted := range []bool{false, true} {
		name := "contribution"
		if exhausted {
			name = "exhausted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f, stream, repo := journey.NewApprovedFixture(t, "shared-recovery")
			defer func() { repo.Close() }()
			f.S.SetSole(journey.RuntimeFor(repo))
			groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
			fixturekit.Must(t, err)
			g, _ := trace.WorkgroupOf(groups, stream)
			c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "recovery", Kind: "amend", Scope: "workgroup", Change: "Retain checkpoint identity."})
			if fault != nil {
				t.Fatal(fault)
			}
			c.State, c.Reviewers, c.After = "debating", 1, c.Before
			fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
			agentID := intake.CommitteeAgent(1)
			fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
			th, err := repo.Thread(stream, agentID)
			fixturekit.Must(t, err)
			root := th.Turns[0].Request
			delivery, err := repo.TaskDelivery(root.Task)
			fixturekit.Must(t, err)
			interruptions := 1
			if exhausted {
				interruptions = execution.MaxRecoveries
			}
			for n := 1; n <= interruptions; n++ {
				q, err := repo.ClaimTurn(ctx, stream, agentID, fmt.Sprintf("interruption-%d", n), t.TempDir(), f.S.Now())
				fixturekit.Must(t, err)
				cfg := f.S.Current()
				fixturekit.Must(t, repo.Close())
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
				f.S.SetSole(journey.RuntimeFor(repo))
				fixturekit.Must(t, repo.AbandonTurn(ctx, stream, agentID, q.Request.TurnID, f.S.Now()))
				th, err = repo.Thread(stream, agentID)
				fixturekit.Must(t, err)
				if execution.InterruptedInARow(th) != n {
					t.Fatalf("shared recovery reset the interruption count: %+v", th)
				}
				if n < interruptions {
					next, err := f.S.Lifecycle().RecoverWorkgroup(ctx, repo, stream, agentID, q.Request.TurnID, root.Profile)
					fixturekit.Must(t, err)
					if next == "" || next == root.TurnID {
						t.Fatal("bounded recovery did not retain a distinct producer")
					}
				}
			}
			starts := 0
			engine := &adaptertest.Engine{OnRun: func() error {
				starts++
				_, err := f.S.Lifecycle().DeltaTool(repo, c, agentID, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The recovered contract holds."}`))
				return err
			}}
			deps := f.S.Lifecycle().Dependencies
			committee := *deps.Options.Committee
			committee.Engine = engine
			deps.Options.Committee = &committee
			controller := lifecycle.New(deps)
			for range 3 {
				err := controller.RunChangeTurn(ctx, repo, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool)
				var blocked *admission.Blocked
				if err != nil && (!exhausted || !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete) {
					t.Fatal(err)
				}
			}
			th, err = repo.Thread(stream, agentID)
			fixturekit.Must(t, err)
			current, err := repo.TaskDelivery(root.Task)
			fixturekit.Must(t, err)
			wantStarts, wantRequests := 1, 2
			if exhausted {
				wantStarts, wantRequests = 0, execution.MaxRecoveries
			}
			if starts != wantStarts || len(th.Turns) != wantRequests || len(current.Requests()) != wantRequests || !intakefixture.EqualJSONTest(current.Request, delivery.Request) || !intakefixture.EqualJSONTest(current.Task, delivery.Task) {
				t.Fatalf("shared recovery changed authority or repeated work: starts=%d turns=%d requests=%d", starts, len(th.Turns), len(current.Requests()))
			}
			for i, q := range th.Turns {
				if q.Request.Task != root.Task || q.Response == nil || q.CompletedAt.IsZero() {
					t.Fatalf("shared recovery lost original delivery or completed effects: %+v", q)
				}
				if i > 0 && (q.Request.TurnID == root.TurnID || q.Request.Cause != th.Turns[i-1].Response.ID || q.Request.ParentTurn != th.Turns[i-1].Request.TurnID) {
					t.Fatalf("recovery has mismatched immediate ancestry: %+v", q.Request)
				}
				for _, a := range q.Attempts {
					if a.FailureClass != "" {
						t.Fatalf("shared recovery consumed infrastructure retries: %+v", a)
					}
				}
			}
			latest := journey.CurrentChange(t, f.S, stream, c.ID)
			if exhausted && latest.State != "failed" || !exhausted && !lifecycle.NameRecorded(latest, agentID, lifecycle.DeltaReviewTool) {
				t.Fatalf("shared recovery lost its contribution or exhaustion: %+v", latest)
			}
			deliveries, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			deliveries = slices.DeleteFunc(deliveries, func(d trace.TaskDelivery) bool { return d.Task.Family != lifecycle.WorkgroupTaskFamily })
			if len(deliveries) != 1 || current.Reference == (admission.Reference{}) {
				t.Fatal("shared recovery reserved another reason")
			}
		})
	}
}

func TestCrossProjectDeltaRecoveryKeepsSharedHostAcrossServiceRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := resolutionApprovedFixture(t, journey.ProductionDesignConfiguration{Wait: journey.LifecycleAwait, Options: func(opts *journey.Options) {
		limit := opts.Reconciliation.Limit
		opts.Reconciliation.Limit = func(op coreadapter.Operation) (func(), bool) {
			if op.Action == lifecycle.DeltaTurnAction {
				return nil, false
			}
			if limit != nil {
				return limit(op)
			}
			return nil, true
		}
	}}, "", nil)
	defer f.Stop(t)
	c, fault := f.S.Lifecycle().RequestChange(ctx, string(f.Origin), lifecycle.ChangeRequest{Key: "shared-restart", Kind: "amend", Scope: "workgroup", Change: "Preserve the shared recovery history."})
	if fault != nil {
		t.Fatal(fault)
	}
	wt, g, _, closeAuthority, err := f.S.Lifecycle().ChangeContext(ctx, string(f.Origin))
	fixturekit.Must(t, err)
	c.State, c.Reviewers, c.After = "debating", 2, c.Before
	fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, wt, &c))
	agentID := intake.CommitteeAgent(1)
	fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, wt, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	th, err := wt.Thread(c.Host, agentID)
	fixturekit.Must(t, err)
	root := th.Turns[0].Request
	delivery, err := wt.TaskDelivery(root.Task)
	fixturekit.Must(t, err)
	q, err := wt.ClaimTurn(ctx, c.Host, agentID, "shared-interrupted-claim", t.TempDir(), f.S.Now())
	fixturekit.Must(t, err)
	closeAuthority()
	f.Stop(t)
	f.Start(t)
	wt, _, _, closeAuthority, err = f.S.Lifecycle().ChangeContext(ctx, string(f.Origin))
	fixturekit.Must(t, err)
	defer func() { closeAuthority() }()
	fixturekit.Must(t, wt.AbandonTurn(ctx, c.Host, agentID, q.Request.TurnID, f.S.Now()))
	th, err = wt.Thread(c.Host, agentID)
	fixturekit.Must(t, err)
	parent := th.Turns[0]
	recovery := fmt.Sprintf("%s-recover-%d", agentID, parent.Sequence)
	f.Engine.Mu.Lock()
	f.Engine.Turns[recovery] = func(ctx context.Context, req agent.Request, _ *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		_, err := fixturekit.CallTool(ctx, tools, lifecycle.DeltaReviewTool, map[string]any{"objections": []string{}, "note": "The shared contract holds after recovery."})
		return intakefixture.QuestionResult(req, "shared-recovered-session", "The contribution is recorded."), err
	}
	f.Engine.Mu.Unlock()
	for range 3 {
		fixturekit.Must(t, f.S.Lifecycle().RunChangeTurn(ctx, wt, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	}
	th, err = wt.Thread(c.Host, agentID)
	fixturekit.Must(t, err)
	retained, err := wt.TaskDelivery(root.Task)
	fixturekit.Must(t, err)
	if len(th.Turns) != 2 || len(retained.Continuations) != 1 || !intakefixture.EqualJSONTest(delivery.Task, retained.Task) || !intakefixture.EqualJSONTest(delivery.Request, retained.Request) {
		t.Fatalf("cross-project recovery changed its original task or root: %+v", retained)
	}
	next := th.Turns[1]
	if root.Task.Project != string(wt.Project()) || root.Task.Workstream != string(c.Host) || next.Request.Task != root.Task || next.Request.ParentTurn != root.TurnID || next.Request.Cause != parent.Response.ID || next.Request.TurnID != recovery || next.Request.ID == root.ID || next.Response == nil || len(next.Attempts) != 1 {
		t.Fatalf("cross-project continuation lost shared ownership or ancestry: %+v", next)
	}
	before := th
	beforeChange := journey.CurrentChange(t, f.S, f.Origin, c.ID)
	closeAuthority()
	f.Stop(t)
	f.Start(t)
	wt, _, _, closeAuthority, err = f.S.Lifecycle().ChangeContext(ctx, string(f.Origin))
	fixturekit.Must(t, err)
	for range 3 {
		fixturekit.Must(t, f.S.Lifecycle().RunChangeTurn(ctx, wt, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	}
	th, err = wt.Thread(c.Host, agentID)
	fixturekit.Must(t, err)
	retained, err = wt.TaskDelivery(root.Task)
	fixturekit.Must(t, err)
	if !intakefixture.EqualJSONTest(before, th) || !intakefixture.EqualJSONTest(beforeChange, journey.CurrentChange(t, f.S, f.Origin, c.ID)) || len(retained.Continuations) != 1 {
		t.Fatal("restart changed completed shared effects or reserved another descendant")
	}
	f.Engine.Mu.Lock()
	defer f.Engine.Mu.Unlock()
	starts := 0
	for _, turn := range f.Engine.Runs {
		if turn == root.TurnID {
			t.Fatal("the interrupted root was executed again")
		}
		if turn == recovery {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("recovery started %d times, want one", starts)
	}
}
