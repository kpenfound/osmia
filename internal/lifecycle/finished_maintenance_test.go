package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/followup"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func maintenanceDependent(t *testing.T) (*journey.PublicationFixture, *trace.Repository, config.WorkstreamID) {
	t.Helper()
	f, stream, repo, report, upstreamRepo, upstream := newCrossRepoEdgeDependent(t)
	p := &journey.PublicationFixture{ShedFixture: f, Stream: stream, Repository: repo, Report: report}
	p.Fork, p.Pulls = fixturekit.PublicationFork(t, f.Clone, func() string { tip, _ := p.ForkBranch(t); return tip })
	fixturekit.ConfigureDeliverySigner(t, f.Clone)
	f.S.Options.PullRequests = p.Pulls
	service.InspectForTest(f.S.Core()).SetStoppedPullRequests(p.Pulls)
	journey.RecordUpstreamOwnPullRequest(t, f.S, upstreamRepo, upstream, delivery.DeliveryPublication{Status: delivery.PublicationOpened, Upstream: "owner/other", Fork: "owner/other-fork", Branch: intake.FeatureBranch(upstream), Commit: "upstream-head", PullRequest: 77, URL: "https://example.invalid/pull/77"})
	fixturekit.Must(t, f.S.Lifecycle().EdgeResolverPass(context.Background(), repo))
	p.PublishDraft(t)
	p.Approve(t, nil)
	if result := journey.SettleOperation(t, p.S, repo, stream, p.Request(t), p.Publisher()); result.Outcome != "succeeded" {
		t.Fatal(result)
	}
	return p, upstreamRepo, upstream
}

func mergeMaintenanceUpstream(t *testing.T, p *journey.PublicationFixture, upstreamRepo *trace.Repository, upstream config.WorkstreamID) {
	t.Helper()
	ctx := context.Background()
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "upstream-delivered", Revision: 1, Project: upstreamRepo.Project(), Workstream: upstream, At: p.S.Now(), Actor: intake.OwnerActor, Cause: "fixture"}
	_, err := upstreamRepo.SetFeatureState(ctx, h, intake.DeliveredState, "fixture delivery")
	fixturekit.Must(t, err)
	journey.ResolutionDocument(t, upstreamRepo, upstream, delivery.MergeDocument, delivery.MergePath, delivery.DeliveryMerge{Branch: intake.FeatureBranch(upstream), Commit: "upstream-head", Upstream: seal.Base{Remote: "upstream", Branch: "main", Commit: "upstream-head"}})
	fixturekit.Jump(p.Clock, p.S.Now().Add(11*time.Minute))
	fixturekit.Must(t, p.S.Lifecycle().EdgeResolverPass(ctx, p.Repository))
}

func finishMaintenancePull(t *testing.T, p *journey.PublicationFixture, merged bool, recorded bool) {
	t.Helper()
	p.Pulls.Mu.Lock()
	p.Pulls.Prs[0].State = "closed"
	p.Pulls.Prs[0].Merged = merged
	p.Pulls.Prs[0].MergeCommit = "own-merge"
	number := p.Pulls.Prs[0].Number
	p.Pulls.Mu.Unlock()
	if recorded {
		outcome := delivery.OwnPullRequestOutcomeClosed
		if merged {
			outcome = delivery.OwnPullRequestOutcomeMerged
		}
		fixturekit.Must(t, delivery.RecordOwnPullRequestOutcome(context.Background(), p.Repository, p.S.Now(), p.Stream, "fixture", number, outcome))
	}
}

func TestFinishedDependentDoesNotScheduleMaintenance(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		t.Run(map[bool]string{false: "closed", true: "merged"}[merged], func(t *testing.T) {
			p, upstreamRepo, upstream := maintenanceDependent(t)
			finishMaintenancePull(t, p, merged, true)
			mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
			units, err := followup.Read(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if len(units) != 0 {
				t.Errorf("finished dependent received follow-ups: %+v", units)
			}
			due, err := lifecycle.DependencyUpdateDue(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			pending, err := lifecycle.WorkgroupEdgePending(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if due || pending {
				t.Errorf("finished dependent asks for maintenance: due=%v pending=%v", due, pending)
			}
			reviewer := &journey.FinalReviewer{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, reviewer.Pass(context.Background()))
			ops, err := p.Repository.Operations(p.Stream)
			fixturekit.Must(t, err)
			for _, op := range ops {
				if op.Operation.Action == lifecycle.DeliveryReviewAction {
					t.Errorf("finished dependent queued final review: %+v", op)
				}
			}
		})
	}
}

func TestQueuedDependencyUpdateStopsAtFinishedPullRequest(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		t.Run(map[bool]string{false: "live terminal", true: "recorded terminal"}[recorded], func(t *testing.T) {
			p, upstreamRepo, upstream := maintenanceDependent(t)
			mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
			build := &journey.Masons{S: p.S, Cfg: p.S.About(p.Repository), Repository: p.Repository}
			b, found, err := build.Read(p.Stream)
			fixturekit.Must(t, err)
			if !found {
				t.Fatal("open dependent cannot update dependencies")
			}
			units, err := followup.Read(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			finishMaintenancePull(t, p, true, recorded)
			before := journey.MoveFeature(t, p.ShedFixture, p.Stream, map[string]string{"UNPUBLISHED.md": "keep this work\n"})
			started, _, err := build.Start(context.Background(), b, units[0].Unit.ID)
			fixturekit.Must(t, err)
			if started {
				t.Error("queued dependency update started after own merge")
			}
			if finished, err := delivery.OwnPullRequestFinished(p.Repository, p.Stream); err != nil || !finished {
				t.Errorf("terminal evidence missing: %v %v", finished, err)
			}
			if got := journey.FeatureTip(t, p.ShedFixture, p.Stream); got != before {
				t.Errorf("unpublished work changed: %s != %s", got, before)
			}
			state, err := p.Repository.Workflow(p.Stream, trace.UnitSubject(units[0].Unit.ID))
			fixturekit.Must(t, err)
			if state.Value != execution.UnitReady {
				t.Errorf("suppression discarded or started work: %+v", state)
			}
			p.Reopen(t)
			build = &journey.Masons{S: p.S, Cfg: p.S.About(p.Repository), Repository: p.Repository}
			if _, admitted, err := build.Read(p.Stream); err != nil || admitted {
				t.Errorf("restart admitted obsolete maintenance: %v %v", admitted, err)
			}
			pending, err := lifecycle.UpstreamDeliveryPending(p.Repository, p.S.Cfg, p.Stream)
			fixturekit.Must(t, err)
			if pending {
				t.Error("restart requests update approval for finished PR")
			}
		})
	}
}

func TestQueuedMaintenanceReviewStopsAtFinishedPullRequest(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"merged", "closed", "missing", "error"} {
		t.Run(kind, func(t *testing.T) {
			p, upstreamRepo, upstream := maintenanceDependent(t)
			mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
			units, err := followup.Read(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			journey.MergeDirectly(t, p.ShedFixture, p.Repository, p.Stream, units[0].Unit.ID, map[string]string{"dependency.txt": "upstream-head\n"})
			reviewer := &journey.FinalReviewer{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, reviewer.Pass(context.Background()))
			op := fixturekit.ActionOperation(t, p.Repository, p.Stream, lifecycle.DeliveryReviewAction)
			switch kind {
			case "merged", "closed":
				finishMaintenancePull(t, p, kind == "merged", false)
			case "missing":
				p.Pulls.Prs = nil
			case "error":
				p.Pulls.FindErr = errors.New("host unavailable")
			}
			p.Reopen(t)
			reviewer = &journey.FinalReviewer{S: p.S, Repository: p.Repository}
			before := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			remote, _ := p.ForkBranch(t)
			updates, readies := p.Pulls.Updates, p.Pulls.Readies
			checks := 0
			p.Pulls.Statuses = func(context.Context, string, string) (pulls.CommitStatuses, error) {
				checks++
				return pulls.CommitStatuses{}, errors.New("obsolete checks")
			}
			result, err := reviewer.Apply(context.Background(), op)
			if kind == "missing" || kind == "error" {
				if err == nil {
					t.Errorf("unavailable observation settled review: %+v", result)
				}
				finished, e := delivery.OwnPullRequestFinished(p.Repository, p.Stream)
				fixturekit.Must(t, e)
				if finished {
					t.Error("unavailable observation manufactured terminal evidence")
				}
			} else {
				fixturekit.Must(t, err)
				if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") {
					t.Errorf("obsolete review disposition: %+v", result)
				}
				p.Reopen(t)
				reviewer = &journey.FinalReviewer{S: p.S, Repository: p.Repository}
				result = journey.SettleOperation(t, p.S, p.Repository, p.Stream, op, reviewer)
				if result.Outcome != "succeeded" {
					t.Errorf("replay: %+v", result)
				}
				if pending, e := lifecycle.UpstreamDeliveryPending(p.Repository, p.S.Cfg, p.Stream); e != nil || pending {
					t.Errorf("obsolete review requests approval: %v %v", pending, e)
				}
			}
			reports, err := delivery.FinalReports(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			if len(reports) != 1 || checks != 0 {
				t.Errorf("obsolete review/checks ran: reports=%d checks=%d", len(reports), checks)
			}
			if tip := journey.FeatureTip(t, p.ShedFixture, p.Stream); tip != before {
				t.Errorf("obsolete review moved branch: %s != %s", tip, before)
			}
			if tip, _ := p.ForkBranch(t); tip != remote || p.Pulls.Updates != updates || p.Pulls.Readies != readies {
				t.Errorf("obsolete host writes: tip=%s update=%d ready=%d", tip, p.Pulls.Updates, p.Pulls.Readies)
			}
		})
	}
}

func TestReplayedDriftStopsWhenOwnPullRequestFinishes(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"drift-replayed", "drift-moved"} {
		t.Run(boundary, func(t *testing.T) {
			p := journey.NewPublicationFixture(t, "commit-per-unit")
			p.Approve(t, nil)
			journey.SettleOperation(t, p.S, p.Repository, p.Stream, p.Request(t), p.Publisher())
			before := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			journey.AdvanceUpstream(t, p.ShedFixture, map[string]string{"UPSTREAM.md": "upstream moved\n"})
			fm := cadenceForeman(p.ShedFixture, p.Repository, "1m")
			d := journey.Drifter{Foreman: fm}
			op := journey.RequestDrift(t, d, p.Stream)
			p.S.Boundary = func(name string) error {
				if name == boundary {
					return errors.New("interrupted drift")
				}
				return nil
			}
			if _, err := d.Apply(context.Background(), op); err == nil {
				t.Fatal("drift interruption not reached")
			}
			retained := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			if boundary == "drift-replayed" && retained != before {
				t.Fatal("interruption moved branch before replay was applied")
			}
			p.S.ClearBoundary()
			finishMaintenancePull(t, p, true, false)
			p.Reopen(t)
			fm = cadenceForeman(p.ShedFixture, p.Repository, "1m")
			d = journey.Drifter{Foreman: fm}
			result := journey.SettleOperation(t, p.S, p.Repository, p.Stream, op, d)
			if boundary == "drift-moved" && strings.Contains(result.Evidence, "changed nothing") {
				t.Errorf("settlement hides an earlier branch move: %+v", result)
			}
			if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") {
				t.Errorf("obsolete drift: %+v", result)
			}
			if tip := journey.FeatureTip(t, p.ShedFixture, p.Stream); tip != retained {
				t.Errorf("finished PR's replay moved feature: %s != %s", tip, retained)
			}
			if _, err := d.Apply(context.Background(), op); err != nil {
				t.Fatal(err)
			}
			if finished, err := delivery.OwnPullRequestFinished(p.Repository, p.Stream); err != nil || !finished {
				t.Errorf("live terminal evidence lost: %v %v", finished, err)
			}
		})
	}
}

func TestQueuedBaseRefreshPreservesFinishedDeliveryBase(t *testing.T) {
	t.Parallel()
	p := journey.NewPublicationFixture(t, "commit-per-unit")
	p.Approve(t, nil)
	journey.SettleOperation(t, p.S, p.Repository, p.Stream, p.Request(t), p.Publisher())
	refresh := &journey.BaseRefresher{S: p.S, Repository: p.Repository}
	in := lifecycle.BaseRefreshInput{Workstream: p.Stream, Check: 1}
	data, err := json.Marshal(in)
	fixturekit.Must(t, err)
	event := trace.EventID("base-refresh-1", "run")
	op := coreadapter.Operation{ID: trace.OperationID(p.Repository.Project(), p.Stream, event), Boundary: coreadapter.RepositoryBoundary, Action: lifecycle.BaseRefreshAction, Input: data}
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "base-refresh-1", Revision: 1, Project: p.Repository.Project(), Workstream: p.Stream, At: p.S.Now(), Actor: execution.ForemanActor, Cause: "base-integration"}
	_, err = p.Repository.Transact(context.Background(), trace.Transaction{Transition: trace.Transition{Header: h, Subject: lifecycle.BaseRefreshAction, To: "checking", Reason: "Check dependency integration"}, Events: []trace.Event{{ID: event, Kind: lifecycle.BaseRefreshAction, Body: "Check dependency integration", Operation: &op}}})
	fixturekit.Must(t, err)

	before, rev, err := lifecycle.BaseObservationAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	finishMaintenancePull(t, p, true, true)
	p.Reopen(t)
	refresh = &journey.BaseRefresher{S: p.S, Repository: p.Repository}
	result := journey.SettleOperation(t, p.S, p.Repository, p.Stream, op, refresh)
	if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") {
		t.Errorf("obsolete base refresh: %+v", result)
	}
	after, next, err := lifecycle.BaseObservationAt(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if after != before || next != rev {
		t.Errorf("finished delivery base changed: %+v revision %d -> %+v revision %d", before, rev, after, next)
	}
}

func TestQueuedDependencyStagesPreserveWorkAfterOwnMerge(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"checks", "review", "landing", "rebase"} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			p, upstreamRepo, upstream := maintenanceDependent(t)
			mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
			units, err := followup.Read(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			unit := units[0].Unit.ID
			checks := &fixturekit.FakeChecks{Outcomes: fixturekit.Passing()}
			p.S.Options.ReviewChecks = checks
			if stage == "landing" || stage == "review" {
				journey.SeedReview(t, p.ShedFixture, p.Repository, p.Stream, unit, journey.ResumeReport)
			} else {
				journey.SeedChecking(t, p.ShedFixture, p.Repository, p.Stream, unit, journey.ResumeReport)
			}
			build := &journey.Masons{S: p.S, Cfg: p.S.About(p.Repository), Repository: p.Repository}
			foreman := &journey.Foreman{Masons: build}
			var op coreadapter.Operation
			switch stage {
			case "checks":
				fixturekit.Must(t, (&journey.Checkers{Masons: build}).Pass(ctx))
				op = fixturekit.ActionOperation(t, p.Repository, p.Stream, execution.CheckAction)
			case "landing":
				journey.ApproveDirectly(t, p.S, p.Repository, p.Stream, unit, units[0].Criterion)
				fixturekit.Must(t, foreman.Pass(ctx))
				op = fixturekit.ActionOperation(t, p.Repository, p.Stream, execution.LandAction)
			case "rebase":
				onto := journey.MoveFeature(t, p.ShedFixture, p.Stream, map[string]string{"FEATURE.md": "retain feature work\n"})
				fixturekit.Must(t, foreman.Driver().RequestRebase(ctx, p.Stream, unit, onto))
				op = fixturekit.ActionOperation(t, p.Repository, p.Stream, execution.RebaseAction)
			}
			feature := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			g, err := journey.NewUnitWorkspaces(p.S.About(p.Repository), p.Repository).Of(p.Stream)
			fixturekit.Must(t, err)
			candidate, _, err := g.Branch(ctx, execution.UnitBranch(p.Stream, unit))
			fixturekit.Must(t, err)
			state, err := p.Repository.Workflow(p.Stream, trace.UnitSubject(unit))
			fixturekit.Must(t, err)
			runs := len(checks.Runs())
			finishMaintenancePull(t, p, true, false)
			p.Reopen(t)
			build = &journey.Masons{S: p.S, Cfg: p.S.About(p.Repository), Repository: p.Repository}
			foreman = &journey.Foreman{Masons: build}
			switch stage {
			case "checks":
				result := journey.SettleOperation(t, p.S, p.Repository, p.Stream, op, &journey.Checkers{Masons: build})
				if !strings.Contains(result.Evidence, "obsolete") {
					t.Errorf("queued checks: %+v", result)
				}
			case "landing", "rebase":
				var adapter coreadapter.Reconciler = foreman
				if stage == "rebase" {
					adapter = journey.Rebaser{Foreman: foreman}
				}
				result := journey.SettleOperation(t, p.S, p.Repository, p.Stream, op, adapter)
				if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") {
					t.Errorf("queued %s: %+v", stage, result)
				}
			case "review":
				fixturekit.Must(t, (&journey.Reviewers{Masons: build}).One(ctx, p.Stream, unit, state, false))
			}
			if len(checks.Runs()) != runs {
				t.Error("obsolete candidate checks ran")
			}
			if tip := journey.FeatureTip(t, p.ShedFixture, p.Stream); tip != feature {
				t.Errorf("finished delivery changed: %s != %s", tip, feature)
			}
			g, err = journey.NewUnitWorkspaces(p.S.About(p.Repository), p.Repository).Of(p.Stream)
			fixturekit.Must(t, err)
			if tip, _, err := g.Branch(ctx, execution.UnitBranch(p.Stream, unit)); err != nil || tip != candidate {
				t.Errorf("unpublished candidate changed: %s != %s: %v", tip, candidate, err)
			}
			now, err := p.Repository.Workflow(p.Stream, trace.UnitSubject(unit))
			fixturekit.Must(t, err)
			if now.Value != state.Value {
				t.Errorf("suppression changed unit state: %s -> %s", state.Value, now.Value)
			}
			if finished, err := delivery.OwnPullRequestFinished(p.Repository, p.Stream); err != nil || !finished {
				t.Errorf("terminal evidence missing: %v %v", finished, err)
			}
		})
	}
}

func TestMaintenanceReviewResultCannotReviveFinishedDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, upstreamRepo, upstream := maintenanceDependent(t)
	mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
	units, err := followup.Read(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	journey.MergeDirectly(t, p.ShedFixture, p.Repository, p.Stream, units[0].Unit.ID, map[string]string{"dependency.txt": "upstream-head\n"})
	reviewer := (&journey.FinalReviewer{S: p.S, Repository: p.Repository}).Driver()
	fixturekit.Must(t, reviewer.Pass(ctx))
	op := fixturekit.ActionOperation(t, p.Repository, p.Stream, lifecycle.DeliveryReviewAction)
	in, err := delivery.DecodeFinalReview(op)
	fixturekit.Must(t, err)
	finishMaintenancePull(t, p, true, false)
	report := delivery.FinalReport{Maintenance: true, Review: in.Review, Operation: op.ID, Commit: in.Commit, Seal: in.Seal, Spec: in.Spec, Plan: in.Plan, Charter: in.Charter, Branch: intake.FeatureBranch(p.Stream), EdgeResolved: in.EdgeResolved, Outcome: delivery.FinalReviewed, Summary: "Repair is required", Findings: []delivery.FinalFinding{{Severity: delivery.FindingBlocking, Criteria: []string{"spec#2"}, Finding: "Dependency repair is required"}}}
	result, err := reviewer.Record(ctx, p.Stream, report)
	fixturekit.Must(t, err)
	if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") {
		t.Errorf("finished review result: %+v", result)
	}
	reports, err := delivery.FinalReports(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	if len(reports) != 1 {
		t.Errorf("finished delivery received another final report: %+v", reports)
	}
	pending, err := lifecycle.UpstreamDeliveryPending(p.Repository, p.S.Cfg, p.Stream)
	fixturekit.Must(t, err)
	if pending {
		t.Error("finished review result asks for update approval")
	}
	outbox, err := p.Repository.Outbox(p.Stream)
	fixturekit.Must(t, err)
	found := false
	for _, entry := range outbox {
		if strings.Contains(entry.Event.Body, "current work is not confirmed delivered") {
			found = true
		}
	}
	if !found {
		t.Error("unpublished dependency work has no visible discrepancy")
	}
}

func TestMaintenanceReviewRechecksOwnPullRequestBeforeReader(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"final-rebase-recorded", "final-rebase-moved"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			p, upstreamRepo, upstream := maintenanceDependent(t)
			mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
			units, err := followup.Read(p.Repository, p.Stream)
			fixturekit.Must(t, err)
			journey.MergeDirectly(t, p.ShedFixture, p.Repository, p.Stream, units[0].Unit.ID, map[string]string{"dependency.txt": "upstream-head\n"})
			reviewer := &journey.FinalReviewer{S: p.S, Repository: p.Repository}
			fixturekit.Must(t, reviewer.Pass(ctx))
			op := fixturekit.ActionOperation(t, p.Repository, p.Stream, lifecycle.DeliveryReviewAction)
			in, err := delivery.DecodeFinalReview(op)
			fixturekit.Must(t, err)
			readers := 0
			p.FinalTurn(in.Review, 1, func(context.Context, *mcp.ClientSession) error {
				readers++
				return errors.New("obsolete reader started")
			})
			p.S.Boundary = func(name string) error {
				if name == boundary {
					finishMaintenancePull(t, p, true, false)
				}
				return nil
			}
			before := journey.FeatureTip(t, p.ShedFixture, p.Stream)
			result, err := reviewer.Apply(ctx, op)
			fixturekit.Must(t, err)
			if result.Outcome != "succeeded" || !strings.Contains(result.Evidence, "obsolete") || readers != 0 {
				t.Errorf("finished before reader: %+v readers=%d", result, readers)
			}
			if boundary == "final-rebase-recorded" {
				if after := journey.FeatureTip(t, p.ShedFixture, p.Stream); after != before {
					t.Errorf("prepared rebase changed finished delivery: %s != %s", after, before)
				}
			}
		})
	}
}

func TestQueuedDependencyMasonRemainsHeldAfterFinishedEvidenceAndRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, upstreamRepo, upstream := maintenanceDependent(t)
	mergeMaintenanceUpstream(t, p, upstreamRepo, upstream)
	units, err := followup.Read(p.Repository, p.Stream)
	fixturekit.Must(t, err)
	unit := units[0].Unit.ID
	build := &journey.Masons{S: p.S, Cfg: p.S.About(p.Repository), Repository: p.Repository}
	b, found, err := build.Read(p.Stream)
	fixturekit.Must(t, err)
	if !found {
		t.Fatal("open dependent cannot update dependencies")
	}
	started, _, err := build.Start(ctx, b, unit)
	fixturekit.Must(t, err)
	if !started {
		t.Fatal("dependency mason did not queue")
	}
	finishMaintenancePull(t, p, true, false)
	_, err = p.S.Delivery().MaintenanceBoundary(ctx, p.Repository, p.Stream)
	fixturekit.Must(t, err)
	p.Reopen(t)
	th, err := p.Repository.Thread(p.Stream, intake.MasonAgent(unit))
	fixturekit.Must(t, err)
	before := p.Pulls.Finds
	held, err := p.S.Holds(p.Repository.Project(), p.Repository, scheduler.Candidate{Workstream: p.Stream, Thread: th, Turn: th.Turns[0]})
	fixturekit.Must(t, err)
	if !held || p.Pulls.Finds != before {
		t.Errorf("finished delivery admits queued worker or calls host from a state reader: held=%v finds=%d -> %d", held, before, p.Pulls.Finds)
	}
}
