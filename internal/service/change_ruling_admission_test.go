package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestWorkgroupRulingRecoversEnqueueAndRefreshesItsJournal(t *testing.T) {
	t.Parallel()
	f, stream, repo := newReviewFixture(t, "group-ruling")
	defer func() { repo.Close() }()
	f.s.setSole(runtimeFor(repo))
	ctx := context.Background()
	groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.clock.Now(), serviceActor, "fixture")
	fixturekit.Must(t, err)
	group, _ := trace.WorkgroupOf(groups, stream)
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	state, err := repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	wait := fmt.Sprintf("%s_waiting_project_amendment_%s_1", trace.UnitSubject("resume"), group.ID)
	_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{
		Header:  trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: wait, Revision: 1, Project: repo.Project(), Workstream: stream, Unit: "resume", At: f.clock.Now(), Actor: intake.MasonActor, Cause: "project-amendment-1"},
		Subject: trace.UnitSubject("resume"), From: state.Value, To: UnitWaiting, Reason: "protected contract request",
	}})
	fixturekit.Must(t, err)
	change := lifecycle.WorkgroupChange{ID: "contract-1", Host: stream, Workgroup: group.ID, State: "failed", Attempt: 1, Failure: "delta did not return",
		Requester: &trace.ProjectAmendment{ID: "1", Workgroup: group.ID, Origin: stream, Requester: trace.Actor{Kind: "agent", ID: masonAgent("resume")}, Change: "offset type", Reason: "contract needs a revision", Citations: []string{"spec#1"}}}
	err = f.s.lifecycle().SettleChangeRequester(ctx, change)
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
		t.Fatalf("missing journal authorized a ruling: %v", err)
	}
	state, err = repo.Workflow(stream, trace.UnitSubject("resume"))
	fixturekit.Must(t, err)
	if state.Value != UnitImplementing {
		t.Fatalf("fixture did not reach the enqueue recovery boundary: %+v", state)
	}
	fixturekit.Must(t, f.s.lifecycle().SaveChange(ctx, repo, &change))
	cfg := f.s.about(repo)
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	f.s.setSole(runtimeFor(repo))
	fixturekit.Must(t, f.s.lifecycle().SettleChangeRequester(ctx, change))
	fixturekit.Must(t, f.s.lifecycle().SettleChangeRequester(ctx, change))
	th, err := repo.Thread(stream, masonAgent("resume"))
	fixturekit.Must(t, err)
	if len(th.Turns) != 2 {
		t.Fatalf("ruling enqueue after restart was lost or duplicated: %+v", th)
	}
	req := th.Turns[1].Request
	if req.TurnID != intake.AmendmentRulingTurn("group-contract-1-failed-1") || req.Task == (admission.Reference{}) {
		t.Fatalf("ruling lost its attempt or authority: %+v", req)
	}
	if observed := f.s.taskAdmission(repo).Assess(ctx, req.Task); observed.Disposition != admission.Actionable {
		t.Fatalf("recorded ruling was not actionable: %+v", observed)
	}
	delivery, err := repo.TaskDelivery(req.Task)
	fixturekit.Must(t, err)
	starts := 0
	turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		change.State, change.Attempt = "drafting", 2
		fixturekit.Must(t, f.s.lifecycle().SaveChange(ctx, repo, &change))
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		starts++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "obsolete-ruling"}, StartedAt: f.clock.Now(), FinalResponse: "Received"}, nil
	})
	runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
	q, err := runner.RunNext(ctx, stream, req.AgentID, coreadapter.PreparedTurn{Scope: coreadapter.Scope{Turn: req.TurnID}, SessionDirectory: t.TempDir()})
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || starts != 0 || q.Response != nil || q.Admission == nil || q.Request.Task != req.Task {
		t.Fatalf("retried workgroup started an obsolete ruling: %+v %v starts=%d", q, err, starts)
	}
	change.State, change.Attempt = "failed", 1
	fixturekit.Must(t, f.s.lifecycle().SaveChange(ctx, repo, &change))
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitChecking)
	intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
	if observed := f.s.observeChangeRulingTask(ctx, repo, delivery.Task); observed.Disposition != admission.Obsolete {
		t.Fatalf("an earlier ruling rebound to another implementation assignment: %+v", observed)
	}
}
