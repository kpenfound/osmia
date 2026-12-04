package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDeltaDispatchIntentRefreshesAuthorityAfterEnqueue(t *testing.T) {
	t.Parallel()
	for _, unknown := range []bool{false, true} {
		name := "superseded"
		if unknown {
			name = "unavailable"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f, stream, repo := journey.NewApprovedFixture(t, "delta-intent")
			defer repo.Close()
			f.S.SetSole(journey.RuntimeFor(repo))
			groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
			fixturekit.Must(t, err)
			g, _ := trace.WorkgroupOf(groups, stream)
			c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "intent", Kind: "amend", Scope: "workgroup", Change: "Keep checkpoint identity."})
			if fault != nil {
				t.Fatal(fault)
			}
			c.State, c.Reviewers, c.After = "debating", 1, c.Before
			fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
			original := c
			deps := f.S.Lifecycle().Dependencies
			enqueue := deps.EnqueueWorkgroup
			agentID := intake.CommitteeAgent(1)
			deps.EnqueueWorkgroup = func(ctx context.Context, wt *trace.Repository, req trace.TurnRequest, task admission.Task) (trace.QueuedTurn, error) {
				q, err := enqueue(ctx, wt, req, task)
				if err != nil {
					return q, err
				}
				if unknown {
					c.Revision++
					fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: lifecycle.WorkgroupChangeDocument(c.ID), Revision: c.Revision, Project: repo.Project(), Workstream: c.Host, At: f.S.Now(), Actor: intake.ServiceActor, Cause: "observer-unavailable"}, Path: lifecycle.WorkgroupChangePath(c.ID), Content: "{"}}))
				} else {
					c.State = "presented"
					fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
				}
				return q, nil
			}
			err = lifecycle.New(deps).QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool)
			want := admission.Obsolete
			if unknown {
				want = admission.Unknown
			}
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || blocked.Assessment.Disposition != want {
				t.Fatalf("changed authority created dispatch intent: %v", err)
			}
			ops, err := repo.Operations(stream)
			fixturekit.Must(t, err)
			for _, op := range ops {
				if op.Operation.Action == lifecycle.DeltaTurnAction {
					t.Fatal("invalid authority recorded a runner dispatch")
				}
			}
			th, err := repo.Thread(stream, agentID)
			fixturekit.Must(t, err)
			root := th.Turns[0].Request
			if len(th.Turns) != 1 || th.Turns[0].Claim != nil || len(th.Turns[0].Attempts) != 0 || th.Turns[0].Response != nil {
				t.Fatal("dispatch assessment consumed a model attempt")
			}
			original.Revision = c.Revision
			if !unknown {
				original.Attempt++
			}
			c = original
			fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
			starts := 0
			engine := &adaptertest.Engine{OnRun: func() error {
				starts++
				_, err := f.S.Lifecycle().DeltaTool(repo, c, agentID, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The current contract holds."}`))
				return err
			}}
			deps = f.S.Lifecycle().Dependencies
			committee := *deps.Options.Committee
			committee.Engine = engine
			deps.Options.Committee = &committee
			controller := lifecycle.New(deps)
			for range 3 {
				fixturekit.Must(t, controller.RunChangeTurn(ctx, repo, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
			}
			th, err = repo.Thread(stream, agentID)
			fixturekit.Must(t, err)
			if starts != 1 || !lifecycle.NameRecorded(journey.CurrentChange(t, f.S, stream, c.ID), agentID, lifecycle.DeltaReviewTool) {
				t.Fatal("later valid contribution did not complete exactly once")
			}
			if unknown {
				if len(th.Turns) != 1 || !intakefixture.EqualJSONTest(th.Turns[0].Request, root) {
					t.Fatal("restored authority replaced the reserved request")
				}
			} else if len(th.Turns) != 2 || th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 0 {
				t.Fatal("obsolete queued authority acquired a synthetic response or blocked valid work")
			}
		})
	}
}
