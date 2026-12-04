package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDeltaCompletionCannotFailASupersedingTask(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"phase", "attempt", "input"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f, stream, repo := journey.NewApprovedFixture(t, "delta-settlement")
			defer func() { repo.Close() }()
			f.S.SetSole(journey.RuntimeFor(repo))
			groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
			fixturekit.Must(t, err)
			g, _ := trace.WorkgroupOf(groups, stream)
			c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "superseded", Kind: "amend", Scope: "workgroup", Change: "Keep checkpoint identity."})
			if fault != nil {
				t.Fatal(fault)
			}
			c.State, c.Reviewers, c.After = "debating", 1, c.Before
			fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
			agentID := intake.CommitteeAgent(1)
			fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
			ops, err := repo.Operations(stream)
			fixturekit.Must(t, err)
			var operation coreadapter.Operation
			for _, op := range ops {
				if op.Operation.Action == lifecycle.DeltaTurnAction {
					operation = op.Operation
				}
			}
			starts := 0
			engine := &adaptertest.Engine{OnRun: func() error {
				starts++
				switch change {
				case "phase":
					c.State = "answering"
				case "attempt":
					c.Attempt++
				case "input":
					c.After.Behavior += " Preserve acknowledgement order."
				}
				return f.S.Lifecycle().SaveChange(ctx, repo, &c)
			}}
			deps := f.S.Lifecycle().Dependencies
			committee := *deps.Options.Committee
			committee.Engine = engine
			deps.Options.Committee = &committee
			d := lifecycle.DeltaRunner{S: lifecycle.New(deps)}
			result, err := d.Apply(ctx, operation)
			fixturekit.Must(t, err)
			latest := journey.CurrentChange(t, f.S, stream, c.ID)
			if result.Outcome != admission.SuppressedOutcome || !intakefixture.EqualJSONTest(latest, c) || starts != 1 {
				t.Fatalf("completed superseded turn changed current authority: outcome=%+v starts=%d state=%s want=%s revision=%d want=%d", result, starts, latest.State, c.State, latest.Revision, c.Revision)
			}
			th, err := repo.Thread(stream, agentID)
			fixturekit.Must(t, err)
			if len(th.Turns) != 1 || th.Turns[0].Response == nil || th.Turns[0].CompletedAt.IsZero() {
				t.Fatalf("superseded completion lost its recorded effects: %+v", th)
			}
			cfg := f.S.Current()
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			f.S.SetSole(journey.RuntimeFor(repo))
			for range 3 {
				result, err = d.Apply(ctx, operation)
				fixturekit.Must(t, err)
				if result.Outcome != admission.SuppressedOutcome {
					t.Fatalf("replay changed superseded settlement: %+v", result)
				}
			}
			retained, err := repo.Thread(stream, agentID)
			fixturekit.Must(t, err)
			if starts != 1 || !intakefixture.EqualJSONTest(th, retained) || !intakefixture.EqualJSONTest(c, journey.CurrentChange(t, f.S, stream, c.ID)) {
				t.Fatal("reopen repeated or rewrote the superseded completion")
			}
			c.Attempt++
			c.State = "debating"
			fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
			engine.OnRun = func() error {
				starts++
				_, err := f.S.Lifecycle().DeltaTool(repo, c, agentID, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The current proposal holds."}`))
				return err
			}
			for range 2 {
				fixturekit.Must(t, d.S.RunChangeTurn(ctx, repo, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
			}
			if starts != 2 || !lifecycle.NameRecorded(journey.CurrentChange(t, f.S, stream, c.ID), agentID, lifecycle.DeltaReviewTool) {
				t.Fatalf("later authorized contribution did not run exactly once: starts=%d", starts)
			}
		})
	}
}

func TestCapturedDeltaResponseReconcilesBeforeUnknownJournal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := journey.NewApprovedFixture(t, "delta-captured")
	defer repo.Close()
	f.S.SetSole(journey.RuntimeFor(repo))
	groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
	fixturekit.Must(t, err)
	g, _ := trace.WorkgroupOf(groups, stream)
	c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "captured", Kind: "amend", Scope: "workgroup", Change: "Retain captured acknowledgements."})
	if fault != nil {
		t.Fatal(fault)
	}
	c.State, c.Reviewers, c.After = "debating", 1, c.Before
	fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
	agentID := intake.CommitteeAgent(1)
	fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	ops, err := repo.Operations(stream)
	fixturekit.Must(t, err)
	var operation coreadapter.Operation
	for _, op := range ops {
		if op.Operation.Action == lifecycle.DeltaTurnAction {
			operation = op.Operation
		}
	}
	q, err := repo.ClaimTurn(ctx, stream, agentID, "captured-claim", t.TempDir(), f.S.Now())
	fixturekit.Must(t, err)
	_, err = f.S.Lifecycle().DeltaTool(repo, c, agentID, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The captured contract holds."}`))
	fixturekit.Must(t, err)
	c = journey.CurrentChange(t, f.S, stream, c.ID)
	h := q.Request.Header
	h.Schema, h.ID, h.Actor, h.At = "osmia.trace.turn-response", trace.EventID(q.Request.ID, "response"), intake.ServiceActor, f.S.Now()
	response := trace.TurnResponse{Header: h, AgentID: agentID, ThreadID: q.Request.ThreadID, TurnID: q.Request.TurnID, RequestID: q.Request.ID, RequestRevision: q.Request.Revision, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: q.Request.Profile.Backend, ID: "captured-session"}, SessionDirectory: q.Claim.SessionDirectory, StartedAt: q.Claim.At, FinalResponse: "The contribution is recorded."}}
	fixturekit.Must(t, repo.CaptureTurn(ctx, q.Claim.Token, response))
	c.Revision++
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: lifecycle.WorkgroupChangeDocument(c.ID), Revision: c.Revision, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.ServiceActor, Cause: "observer-unavailable"}, Path: lifecycle.WorkgroupChangePath(c.ID), Content: "{"}}))
	for range 2 {
		_, err = (lifecycle.DeltaRunner{S: f.S.Lifecycle()}).Apply(ctx, operation)
		var blocked *admission.Blocked
		if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
			t.Fatalf("unknown journal did not defer: %v", err)
		}
		th, err := repo.Thread(stream, agentID)
		fixturekit.Must(t, err)
		if len(th.Turns) != 1 || th.Turns[0].CompletedAt.IsZero() || !intakefixture.EqualJSONTest(th.Turns[0].Response, response) || len(th.Turns[0].Attempts) != 0 {
			t.Fatalf("unknown authority obstructed captured effect reconciliation: %+v", th)
		}
	}
	fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
	for range 2 {
		result, err := (lifecycle.DeltaRunner{S: f.S.Lifecycle()}).Apply(ctx, operation)
		fixturekit.Must(t, err)
		if result.Outcome != "completed" {
			t.Fatalf("restored captured contribution changed outcome: %+v", result)
		}
	}
	th, err := repo.Thread(stream, agentID)
	fixturekit.Must(t, err)
	delivery, err := repo.TaskDelivery(q.Request.Task)
	fixturekit.Must(t, err)
	if len(th.Turns) != 1 || len(delivery.Continuations) != 0 || !intakefixture.EqualJSONTest(c, journey.CurrentChange(t, f.S, stream, c.ID)) {
		t.Fatal("captured reconciliation repeated work or changed journal effects")
	}
}
