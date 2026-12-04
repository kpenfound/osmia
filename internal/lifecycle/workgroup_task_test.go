package lifecycle_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func assertWorkgroupTask(t *testing.T, controller *lifecycle.Controller, repo *trace.Repository, task admission.Task, want admission.Disposition) {
	t.Helper()
	got := controller.AssessWorkgroupTask(context.Background(), repo, task).Normalize(controller.Now())
	if got.Disposition != want || got.Complete == (want == admission.Unknown) {
		t.Fatalf("task %s: got %+v, want %s", task.Key, got, want)
	}
}

func TestDeltaTaskTracksMissingContributionAndPhaseInput(t *testing.T) {
	t.Parallel()
	f, stream, repo := journey.NewApprovedFixture(t, "delta-authority")
	defer repo.Close()
	f.S.SetSole(journey.RuntimeFor(repo))
	ctx := context.Background()
	_, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
	fixturekit.Must(t, err)
	c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "delta-task", Kind: "amend", Scope: "workgroup", Change: "Resume from checkpoints"})
	if fault != nil {
		t.Fatal(fault)
	}
	controller := f.S.Lifecycle()
	draft, err := lifecycle.DeltaTask(repo, c, intake.ArchitectAgent, lifecycle.DeltaDraftTool)
	fixturekit.Must(t, err)
	assertWorkgroupTask(t, controller, repo, draft, admission.Actionable)

	deps := controller.Dependencies
	deps.ConversationTrace = func(string) (config.ProjectID, config.WorkstreamID, *trace.Repository, *lifecycle.APIError) {
		return "", "", nil, &lifecycle.APIError{Code: api.Conflict, Message: "member observer is unavailable"}
	}
	assertWorkgroupTask(t, lifecycle.New(deps), repo, draft, admission.Unknown)
	assertWorkgroupTask(t, controller, repo, draft, admission.Actionable)

	c.State, c.Reviewers, c.After = "debating", 2, c.Before
	fixturekit.Must(t, controller.SaveChange(ctx, repo, &c))
	assertWorkgroupTask(t, controller, repo, draft, admission.Obsolete)
	first, err := lifecycle.DeltaTask(repo, c, intake.CommitteeAgent(1), lifecycle.DeltaReviewTool)
	fixturekit.Must(t, err)
	second, err := lifecycle.DeltaTask(repo, c, intake.CommitteeAgent(2), lifecycle.DeltaReviewTool)
	fixturekit.Must(t, err)
	assertWorkgroupTask(t, controller, repo, first, admission.Actionable)
	assertWorkgroupTask(t, controller, repo, second, admission.Actionable)
	review := controller.DeltaTool(repo, c, intake.CommitteeAgent(1), lifecycle.DeltaReviewTool)
	_, err = review.Handle(ctx, json.RawMessage(`{"objections":[],"note":"The shared contract is consistent."}`))
	fixturekit.Must(t, err)
	c = journey.CurrentChange(t, f.S, stream, c.ID)
	assertWorkgroupTask(t, controller, repo, first, admission.Obsolete)
	assertWorkgroupTask(t, controller, repo, second, admission.Actionable)
	remaining, err := lifecycle.DeltaTask(repo, c, intake.CommitteeAgent(2), lifecycle.DeltaReviewTool)
	fixturekit.Must(t, err)
	if second.Identity() != remaining.Identity() {
		t.Fatal("a sibling contribution changed the outstanding decision's identity")
	}

	c.State = "answering"
	fixturekit.Must(t, controller.SaveChange(ctx, repo, &c))
	assertWorkgroupTask(t, controller, repo, second, admission.Obsolete)
	reply, err := lifecycle.DeltaTask(repo, c, intake.ArchitectAgent, lifecycle.DeltaReplyTool)
	fixturekit.Must(t, err)
	assertWorkgroupTask(t, controller, repo, reply, admission.Actionable)
	staleReply := controller.DeltaTool(repo, c, intake.ArchitectAgent, lifecycle.DeltaReplyTool)
	c.Attempt++
	c.State, c.Debate = "drafting", nil
	fixturekit.Must(t, controller.SaveChange(ctx, repo, &c))
	refused, err := staleReply.Handle(ctx, json.RawMessage(`{"reply":"A superseded answer"}`))
	fixturekit.Must(t, err)
	if !strings.Contains(string(refused), "superseded") || journey.CurrentChange(t, f.S, stream, c.ID).Revision != c.Revision {
		t.Fatalf("a stale tool wrote into the current attempt: %s", refused)
	}
	assertWorkgroupTask(t, controller, repo, reply, admission.Obsolete)
	assertWorkgroupTask(t, controller, repo, draft, admission.Obsolete)
	retry, err := lifecycle.DeltaTask(repo, c, intake.ArchitectAgent, lifecycle.DeltaDraftTool)
	fixturekit.Must(t, err)
	assertWorkgroupTask(t, controller, repo, retry, admission.Actionable)
	if retry.Identity() == draft.Identity() {
		t.Fatal("a distinct authorized retry reused superseded phase evidence")
	}
	c.Before.Behavior = "Other approved text"
	fixturekit.Must(t, controller.SaveChange(ctx, repo, &c))
	assertWorkgroupTask(t, controller, repo, retry, admission.Obsolete)
}

func TestProjectSpecTaskChecksSelectedMemberPinsAndRecordedInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCrossRepoRatifyFixture(t)
	defer f.Stop(t)
	for _, member := range []struct {
		project config.ProjectID
		stream  config.WorkstreamID
	}{{f.Project, f.Stream1}, {f.Project2, f.Stream2}} {
		intakefixture.Eventually(t, "member draft ready", func() bool {
			state, err := mustRepo(t, f.S, member.project).Workflow(member.stream, trace.FeatureSubject)
			fixturekit.Must(t, err)
			return state.Value == intake.InShedState
		})
	}
	haltGuardControllers(t, f)
	id, fault := f.S.Lifecycle().DraftWorkgroup(ctx, []config.WorkstreamID{f.Stream1, f.Stream2})
	if fault != nil {
		t.Fatal(fault)
	}
	wt, err := trace.OpenWorkgroupAuthority(f.S.Current().Root, id)
	fixturekit.Must(t, err)
	defer wt.Close()
	groups, _, err := trace.Workgroups(wt)
	fixturekit.Must(t, err)
	g := groups[0]
	controller := f.S.Lifecycle()
	members, err := controller.CrossRepoMemberRepos(ctx, g)
	fixturekit.Must(t, err)
	input, ready, err := controller.PrepareProjectSpecDraft(ctx, wt, g, members)
	fixturekit.Must(t, err)
	if !ready {
		t.Fatal("selected members did not authorize a shared draft")
	}
	task, err := lifecycle.ProjectSpecTask(wt, g, input)
	fixturekit.Must(t, err)
	assertWorkgroupTask(t, controller, wt, task, admission.Actionable)
	deps := controller.Dependencies
	deps.ConversationTrace = func(string) (config.ProjectID, config.WorkstreamID, *trace.Repository, *lifecycle.APIError) {
		return "", "", nil, &lifecycle.APIError{Code: api.Conflict, Message: "member observer is unavailable"}
	}
	assertWorkgroupTask(t, lifecycle.New(deps), wt, task, admission.Unknown)
	assertWorkgroupTask(t, controller, wt, task, admission.Actionable)
	wrongAgent := task
	wrongAgent.Target.Member = intake.CommitteeAgent(1)
	assertWorkgroupTask(t, controller, wt, wrongAgent, admission.Obsolete)
	reviseRefreshMember(t, f, f.Stream2, plan.SpecDocument, intakefixture.CrossSpec2+"\nLocal requests preserve their order.\n")
	assertWorkgroupTask(t, controller, wt, task, admission.Obsolete)
	if _, err := lifecycle.ProjectSpecTask(wt, g, lifecycle.ProjectSpecDraftInput{Turn: input.Turn}); err == nil {
		t.Fatal("an unpinned request acquired authority from the current draft")
	}
}
