package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func TestSharedDraftSupersedesTasklessRootWithRecordedPins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCrossRepoRatifyFixture(t, func(opts *journey.Options) {
		opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	})
	defer f.Stop(t)
	for _, m := range []struct {
		project config.ProjectID
		stream  config.WorkstreamID
	}{{f.Project, f.Stream1}, {f.Project2, f.Stream2}} {
		intakefixture.Eventually(t, "member ready", func() bool {
			state, err := mustRepo(t, f.S, m.project).Workflow(m.stream, trace.FeatureSubject)
			fixturekit.Must(t, err)
			return state.Value == intake.InShedState
		})
	}
	haltGuardControllers(t, f)
	group, fault := f.S.Lifecycle().DraftWorkgroup(ctx, []config.WorkstreamID{f.Stream1, f.Stream2})
	if fault != nil {
		t.Fatal(fault)
	}
	wt, err := trace.OpenWorkgroupAuthority(f.S.Current().Root, group)
	fixturekit.Must(t, err)
	defer func() { wt.Close() }()
	groups, _, err := trace.Workgroups(wt)
	fixturekit.Must(t, err)
	g := groups[0]
	host := g.Members[0]
	members, err := f.S.Lifecycle().CrossRepoMemberRepos(ctx, g)
	fixturekit.Must(t, err)
	_, ready, err := f.S.Lifecycle().PrepareProjectSpecDraft(ctx, wt, g, members)
	fixturekit.Must(t, err)
	if !ready {
		t.Fatal("shared draft has no recorded authority")
	}
	input, _, err := lifecycle.ReadProjectSpecDraftInput(wt, host)
	fixturekit.Must(t, err)
	original := input
	th, err := wt.Thread(host, intake.ArchitectAgent)
	fixturekit.Must(t, err)
	profile, _, err := f.S.Lifecycle().RoleExecution(f.S.Current(), intake.ArchitectRole)
	fixturekit.Must(t, err)
	legacy := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + input.Turn, Revision: 1, Project: wt.Project(), Workstream: host, At: f.S.Now(), Actor: lifecycle.ProjectSpecDraftActor, Cause: input.Turn}, AgentID: intake.ArchitectAgent, ThreadID: th.Identity.ThreadID, TurnID: input.Turn, Profile: profile, Prompt: "Draft the shared specification from the recorded member input."}
	_, err = wt.EnqueueTurn(ctx, legacy)
	fixturekit.Must(t, err)
	fixturekit.Must(t, f.S.Lifecycle().DispatchProjectSpecDraft(ctx, wt, g, host, members, input))
	th, err = wt.Thread(host, intake.ArchitectAgent)
	fixturekit.Must(t, err)
	if len(th.Turns) != 1 || th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 0 {
		t.Fatalf("taskless root was executed or acquired a response: %+v", th)
	}
	fixturekit.Must(t, wt.Close())
	wt, err = trace.OpenWorkgroupAuthority(f.S.Current().Root, group)
	fixturekit.Must(t, err)
	retained, _, err := lifecycle.ReadProjectSpecDraftInput(wt, host)
	fixturekit.Must(t, err)
	pinnedLikeBefore(t, original, retained)
	fixturekit.Must(t, wt.Close())
	var calls atomic.Int32
	deliverValidDraft(f, "project-spec-draft-2", &calls)
	for range 3 {
		runGuardDraft(t, f)
	}
	view := readDraft(t, f, group)
	if view.state.Value != "drafted" || calls.Load() != 1 || len(view.turns) != 2 || view.failures != 0 {
		t.Fatalf("recorded input stayed blocked: state=%s calls=%d failures=%d turns=%+v", view.state.Value, calls.Load(), view.failures, view.turns)
	}
	pins := view.input
	pins.Turn = original.Turn
	pinnedLikeBefore(t, original, pins)
	if !intakefixture.EqualJSONTest(view.turns[0].Request, legacy) || view.turns[0].Response != nil || len(view.turns[0].Attempts) != 0 || view.turns[1].Request.Task == (admission.Reference{}) {
		t.Fatalf("replacement lost history or admission: %+v", view.turns)
	}
	fixturekit.Must(t, wt.Close())
	f.Stop(t)
	f.Start(t)
	haltGuardControllers(t, f)
	for range 3 {
		runGuardDraft(t, f)
	}
	after := readDraft(t, f, group)
	if calls.Load() != 1 || !reflect.DeepEqual(view, after) {
		t.Fatalf("restart changed completed draft history: calls=%d before=%+v after=%+v", calls.Load(), view, after)
	}
}

func TestLegacyDeltaSettlementPreservesLiveSiblingContribution(t *testing.T) {
	t.Parallel()
	for _, sharedRoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared-root=%t", sharedRoot), func(t *testing.T) {
			t.Parallel()
			testLegacyDeltaSettlementPreservesLiveSiblingContribution(t, sharedRoot)
		})
	}
}

func testLegacyDeltaSettlementPreservesLiveSiblingContribution(t *testing.T, sharedRoot bool) {
	t.Helper()
	ctx := context.Background()
	f, stream, repo := journey.NewApprovedFixture(t, "delta-live-sibling")
	defer repo.Close()
	f.S.SetSole(journey.RuntimeFor(repo))
	groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
	fixturekit.Must(t, err)
	g, _ := trace.WorkgroupOf(groups, stream)
	c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "live-sibling", Kind: "amend", Scope: "workgroup", Change: "Retain checkpoint identity."})
	if fault != nil {
		t.Fatal(fault)
	}
	c.State, c.Reviewers, c.Attempt, c.After = "debating", 2, 2, c.Before
	fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
	id := lifecycle.DeltaTurnID(c, intake.CommitteeAgent(1), lifecycle.DeltaReviewTool)
	if sharedRoot {
		fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: intake.CommitteeAgent(1), Revision: 1, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.ServiceActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Role: intake.CommitteeRole, ThreadID: intake.CommitteeAgent(1)}))
		profile, _, err := f.S.Lifecycle().RoleExecution(f.S.Current(), intake.CommitteeRole)
		fixturekit.Must(t, err)
		_, err = repo.EnqueueTurn(ctx, trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + id, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, AgentID: intake.CommitteeAgent(1), ThreadID: intake.CommitteeAgent(1), TurnID: id, Profile: profile, Prompt: "Review the requested delta."})
		fixturekit.Must(t, err)
	} else {
		raw, err := json.Marshal(map[string]string{"address": string(stream), "change": c.ID, "role": intake.CommitteeRole, "agent": intake.CommitteeAgent(1), "tool": lifecycle.DeltaReviewTool})
		fixturekit.Must(t, err)
		event := trace.EventID(id, "run")
		op := coreadapter.Operation{ID: trace.OperationID(repo.Project(), stream, event), Boundary: coreadapter.RunnerBoundary, Action: lifecycle.DeltaTurnAction, Input: raw}
		state, err := repo.Workflow(stream, id)
		fixturekit.Must(t, err)
		_, err = repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Subject: id, To: "queued", Reason: "debate only the requested delta"}, Events: []trace.Event{{ID: event, Kind: "delta", Body: "Debate the requested amendment delta", Operation: &op}}})
		fixturekit.Must(t, err)
	}
	peer := intake.CommitteeAgent(2)
	fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, peer, lifecycle.DeltaReviewTool))
	entered, released, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	var starts atomic.Int32
	deps := f.S.Lifecycle().Dependencies
	committee := *deps.Options.Committee
	committee.Engine = &adaptertest.Engine{OnRun: func() error {
		starts.Add(1)
		close(entered)
		<-released
		_, err := f.S.Lifecycle().DeltaTool(repo, c, peer, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The live contribution is retained."}`))
		return err
	}}
	deps.Options.Committee = &committee
	var runErr error
	go func() {
		runErr = lifecycle.New(deps).RunChangeTurn(ctx, repo, c, intake.CommitteeRole, peer, lifecycle.DeltaReviewTool)
		close(finished)
	}()
	defer func() {
		release()
		select {
		case <-finished:
		case <-time.After(fixturekit.DemoTimeout):
			t.Error("shared contribution did not finish")
		}
	}()
	select {
	case <-entered:
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("shared contribution did not start")
	}
	for range 3 {
		fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, repo, g))
	}
	if !intakefixture.EqualJSONTest(c, journey.CurrentChange(t, f.S, stream, c.ID)) {
		t.Fatal("legacy settlement retired a live sibling's journal")
	}
	release()
	select {
	case <-finished:
		fixturekit.Must(t, runErr)
	case <-time.After(fixturekit.DemoTimeout):
		t.Fatal("shared contribution did not record")
	}
	for range 3 {
		fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, repo, g))
	}
	latest := journey.CurrentChange(t, f.S, stream, c.ID)
	if starts.Load() != 1 || latest.State != "failed" || latest.Attempt != c.Attempt || len(latest.Debate) != 1 || latest.Debate[0].Member != peer {
		t.Fatalf("settlement lost or repeated the recorded contribution: starts=%d change=%+v", starts.Load(), latest)
	}
}

func TestSharedDeltaSettlesUnpinnedIntentWithoutAutomaticRetry(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"drafting", "debating", "answering"} {
		for _, queued := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/queued=%t", phase, queued), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				f := resolutionApprovedFixture(t, journey.ProductionDesignConfiguration{Wait: journey.LifecycleAwait, Options: func(opts *journey.Options) {
					opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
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
				haltGuardControllers(t, f.CrossRepoRatifyFixture)
				c, fault := f.S.Lifecycle().RequestChange(ctx, string(f.Origin), lifecycle.ChangeRequest{Key: "unpinned-intent", Kind: "amend", Scope: "workgroup", Change: "Retain the shared checkpoint contract."})
				if fault != nil {
					t.Fatal(fault)
				}
				wt, g, _, closeAuthority, err := f.S.Lifecycle().ChangeContext(ctx, string(f.Origin))
				fixturekit.Must(t, err)
				defer func() { closeAuthority() }()
				c.State, c.Reviewers, c.Attempt = phase, 1, 2
				if phase != "drafting" {
					c.After = c.Before
				}
				fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, wt, &c))
				original := c
				address := f.S.Lifecycle().ChangeLeader(f.S.Lifecycle().ChangeMembers(g, wt))
				agentID, role, tool := intake.ArchitectAgent, intake.ArchitectRole, lifecycle.DeltaDraftTool
				if phase == "debating" {
					agentID, role, tool = intake.CommitteeAgent(1), intake.CommitteeRole, lifecycle.DeltaReviewTool
				}
				if phase == "answering" {
					tool = lifecycle.DeltaReplyTool
				}
				id := lifecycle.DeltaTurnID(c, agentID, tool)
				_, _, memberRepo, apiFault := f.S.Lifecycle().ConversationTrace(string(address))
				if apiFault != nil {
					t.Fatal(apiFault)
				}
				raw, err := json.Marshal(map[string]string{"address": string(address), "change": c.ID, "role": role, "agent": agentID, "tool": tool})
				fixturekit.Must(t, err)
				event := trace.EventID(id, "run")
				op := coreadapter.Operation{ID: trace.OperationID(memberRepo.Project(), address, event), Boundary: coreadapter.RunnerBoundary, Action: lifecycle.DeltaTurnAction, Input: raw}
				state, err := memberRepo.Workflow(address, id)
				fixturekit.Must(t, err)
				_, err = memberRepo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: memberRepo.Project(), Workstream: address, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Subject: id, To: "queued", Reason: "debate only the requested delta"}, Events: []trace.Event{{ID: event, Kind: "delta", Body: "Debate the requested amendment delta", Operation: &op}}})
				fixturekit.Must(t, err)
				if queued {
					if _, err := wt.Thread(c.Host, agentID); errors.Is(err, os.ErrNotExist) {
						fixturekit.Must(t, wt.CreateThread(ctx, trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: agentID, Revision: 1, Project: wt.Project(), Workstream: c.Host, At: f.S.Now(), Actor: intake.ServiceActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Role: role, ThreadID: agentID}))
					} else {
						fixturekit.Must(t, err)
					}
					th, err := wt.Thread(c.Host, agentID)
					fixturekit.Must(t, err)
					profile, _, err := f.S.Lifecycle().RoleExecution(f.S.Current(), role)
					fixturekit.Must(t, err)
					_, err = wt.EnqueueTurn(ctx, trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + id, Revision: 1, Project: wt.Project(), Workstream: c.Host, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, AgentID: agentID, ThreadID: th.Identity.ThreadID, TurnID: id, Profile: profile, Context: string(raw), Prompt: "Debate the requested delta."})
					fixturekit.Must(t, err)
				}
				observation, err := (lifecycle.DeltaRunner{S: f.S.Lifecycle()}).Inspect(ctx, op)
				fixturekit.Must(t, err)
				if observation.Result == nil || observation.Result.Outcome != admission.SuppressedOutcome {
					t.Fatalf("unpinned intent was not suppressed: %+v", observation)
				}
				for range 3 {
					fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, wt, g))
				}
				latest := journey.CurrentChange(t, f.S, f.Origin, c.ID)
				state, err = memberRepo.Workflow(address, id)
				fixturekit.Must(t, err)
				if latest.State != "failed" || latest.Attempt != original.Attempt || !latest.FailureSettled || state.Value != admission.SuppressedOutcome || latest.Decision != nil || len(latest.Applied) != 0 {
					t.Fatalf("obsolete intent stranded its journal or bypassed policy: subject=%+v phase=%s attempt=%d settled=%t", state, latest.State, latest.Attempt, latest.FailureSettled)
				}
				if !intakefixture.EqualJSONTest(latest.Before, original.Before) || !intakefixture.EqualJSONTest(latest.After, original.After) {
					t.Fatal("settlement changed the recorded input or proposal")
				}
				if queued {
					th, err := wt.Thread(c.Host, agentID)
					fixturekit.Must(t, err)
					n := slices.IndexFunc(th.Turns, func(q trace.QueuedTurn) bool { return q.Request.TurnID == id })
					if n < 0 || th.Turns[n].Status() != admission.SuppressedOutcome || th.Turns[n].Response != nil || len(th.Turns[n].Attempts) != 0 {
						t.Fatalf("obsolete delta executed or acquired a response: %+v", th)
					}
				}
				closeAuthority()
				f.Stop(t)
				f.Start(t)
				haltGuardControllers(t, f.CrossRepoRatifyFixture)
				wt, g, _, closeAuthority, err = f.S.Lifecycle().ChangeContext(ctx, string(f.Origin))
				fixturekit.Must(t, err)
				for range 3 {
					fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, wt, g))
				}
				if !intakefixture.EqualJSONTest(latest, journey.CurrentChange(t, f.S, f.Origin, c.ID)) {
					t.Fatal("restart reopened the settled change")
				}
				deliveries, err := wt.TaskDeliveries(c.Host)
				fixturekit.Must(t, err)
				if slices.ContainsFunc(deliveries, func(d trace.TaskDelivery) bool {
					return d.Task.Family == lifecycle.WorkgroupTaskFamily && d.Task.Target.Unit == c.ID
				}) {
					t.Fatal("unpinned intent reserved another reason")
				}
				_, _, memberRepo, apiFault = f.S.Lifecycle().ConversationTrace(string(address))
				if apiFault != nil {
					t.Fatal(apiFault)
				}
				ops, err := memberRepo.Operations(address)
				fixturekit.Must(t, err)
				for _, recorded := range ops {
					if recorded.Operation.ID != op.ID {
						continue
					}
					if !intakefixture.EqualJSONTest(recorded.Operation, op) || !recorded.RetryAt.IsZero() {
						t.Fatalf("legacy history changed or acquired a retry: %+v", recorded)
					}
					for _, h := range recorded.History {
						if h.Failure != "" || !h.RetryAt.IsZero() {
							t.Fatalf("suppression consumed an infrastructure retry: %+v", h)
						}
					}
				}
				f.Engine.Mu.Lock()
				runs := slices.Clone(f.Engine.Runs)
				f.Engine.Mu.Unlock()
				if slices.Contains(runs, id) {
					t.Fatal("the unpinned contribution started a model")
				}
				c, fault = f.S.Lifecycle().RetryChange(ctx, f.Origin, c.ID)
				if fault != nil {
					t.Fatal(fault)
				}
				if c.Attempt != original.Attempt+1 {
					t.Fatalf("explicit retry changed the bound: %+v", c)
				}
				starts := 0
				deps := f.S.Lifecycle().Dependencies
				architect := *deps.Options.Architect
				architect.Engine = &adaptertest.Engine{OnRun: func() error {
					starts++
					after := c.Before
					after.Slices = slices.Clone(after.Slices)
					after.Behavior += "\nRetain the shared checkpoint contract."
					raw, err := json.Marshal(after)
					if err != nil {
						return err
					}
					_, err = f.S.Lifecycle().DeltaTool(wt, c, intake.ArchitectAgent, lifecycle.DeltaDraftTool).Handle(ctx, raw)
					return err
				}}
				deps.Options.Architect = &architect
				for range 3 {
					fixturekit.Must(t, lifecycle.New(deps).RunChangeTurn(ctx, wt, c, intake.ArchitectRole, intake.ArchitectAgent, lifecycle.DeltaDraftTool))
				}
				if starts != 1 || journey.CurrentChange(t, f.S, f.Origin, c.ID).State != "debating" {
					t.Fatalf("explicit authorized retry did not progress exactly once: starts=%d", starts)
				}
			})
		}
	}
}

func TestSharedDeltaSettlesAfterLegacyControllerCleanup(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"drafting", "debating", "answering"} {
		for _, withContext := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/context=%t", phase, withContext), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				var retiredAddress atomic.Value
				retiredAddress.Store(config.WorkstreamID(""))
				cleanup := &journey.LifecycleCleanupGate{Reached: make(chan struct{})}
				t.Cleanup(cleanup.Release)
				f := resolutionApprovedFixture(t, journey.ProductionDesignConfiguration{Wait: journey.LifecycleAwait, Options: func(opts *journey.Options) {
					opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
					limit := opts.Reconciliation.Limit
					opts.Reconciliation.Limit = func(op coreadapter.Operation) (func(), bool) {
						if op.Action == lifecycle.DeltaTurnAction {
							in, err := lifecycle.DecodeDeltaTurn(op)
							if err != nil || in.Address != retiredAddress.Load().(config.WorkstreamID) {
								return nil, false
							}
						}
						if limit != nil {
							return limit(op)
						}
						return nil, true
					}
				}, Checkpoint: cleanup.Checkpoint}, "", nil)
				defer f.Stop(t)
				haltGuardControllers(t, f.CrossRepoRatifyFixture)
				c, fault := f.S.Lifecycle().RequestChange(ctx, string(f.Origin), lifecycle.ChangeRequest{Key: "unpinned-intent", Kind: "amend", Scope: "workgroup", Change: "Retain the shared checkpoint contract."})
				if fault != nil {
					t.Fatal(fault)
				}
				wt, g, _, closeAuthority, err := f.S.Lifecycle().ChangeContext(ctx, string(f.Origin))
				fixturekit.Must(t, err)
				defer func() { closeAuthority() }()
				c.State, c.Reviewers, c.Attempt = phase, 1, 2
				if phase != "drafting" {
					c.After = c.Before
				}
				fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, wt, &c))
				original := c
				address := f.S.Lifecycle().ChangeLeader(f.S.Lifecycle().ChangeMembers(g, wt))
				agentID, role, tool := intake.ArchitectAgent, intake.ArchitectRole, lifecycle.DeltaDraftTool
				if phase == "debating" {
					agentID, role, tool = intake.CommitteeAgent(1), intake.CommitteeRole, lifecycle.DeltaReviewTool
				}
				if phase == "answering" {
					tool = lifecycle.DeltaReplyTool
				}
				id := lifecycle.DeltaTurnID(c, agentID, tool)
				_, _, memberRepo, apiFault := f.S.Lifecycle().ConversationTrace(string(address))
				if apiFault != nil {
					t.Fatal(apiFault)
				}
				raw, err := json.Marshal(map[string]string{"address": string(address), "change": c.ID, "role": role, "agent": agentID, "tool": tool})
				fixturekit.Must(t, err)
				opProject := memberRepo.Project()
				event := trace.EventID(id, "run")
				op := coreadapter.Operation{ID: trace.OperationID(memberRepo.Project(), address, event), Boundary: coreadapter.RunnerBoundary, Action: lifecycle.DeltaTurnAction, Input: raw}
				state, err := memberRepo.Workflow(address, id)
				fixturekit.Must(t, err)
				_, err = memberRepo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id, Revision: 1, Project: memberRepo.Project(), Workstream: address, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Subject: id, To: "queued", Reason: "debate only the requested delta"}, Events: []trace.Event{{ID: event, Kind: "delta", Body: "Debate the requested amendment delta", Operation: &op}}})
				fixturekit.Must(t, err)
				var legacy trace.TurnRequest
				{
					if _, err := wt.Thread(c.Host, agentID); errors.Is(err, os.ErrNotExist) {
						fixturekit.Must(t, wt.CreateThread(ctx, trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: agentID, Revision: 1, Project: wt.Project(), Workstream: c.Host, At: f.S.Now(), Actor: intake.ServiceActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Role: role, ThreadID: agentID}))
					} else {
						fixturekit.Must(t, err)
					}
					th, err := wt.Thread(c.Host, agentID)
					fixturekit.Must(t, err)
					profile, _, err := f.S.Lifecycle().RoleExecution(f.S.Current(), role)
					fixturekit.Must(t, err)
					legacy = trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + id, Revision: 1, Project: wt.Project(), Workstream: c.Host, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, AgentID: agentID, ThreadID: th.Identity.ThreadID, TurnID: id, Profile: profile, Prompt: "Debate the requested delta."}
					if withContext {
						legacy.Context = string(raw)
					}
					_, err = wt.EnqueueTurn(ctx, legacy)
					fixturekit.Must(t, err)
				}
				beforeThread, err := wt.Thread(c.Host, agentID)
				fixturekit.Must(t, err)
				_, err = f.C.Abandon(ctx, address, "Retire the member before its delta contribution starts.")
				fixturekit.Must(t, err)
				_, err = f.C.Archive(ctx, address)
				fixturekit.Must(t, err)
				survivor := f.Stream1
				if survivor == address {
					survivor = f.Stream2
				}
				observation, err := (lifecycle.DeltaRunner{S: f.S.Lifecycle()}).Inspect(ctx, op)
				fixturekit.Must(t, err)
				if observation.Result == nil || observation.Result.Outcome != "cancelled" {
					t.Fatalf("retired intent was not cancelled: %+v", observation)
				}

				for range 3 {
					fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, wt, g))
				}
				latest := journey.CurrentChange(t, f.S, survivor, c.ID)
				state, err = memberRepo.Workflow(address, id)
				fixturekit.Must(t, err)
				if latest.State != "failed" || latest.Attempt != original.Attempt || !latest.FailureSettled || state.Value != "queued" || latest.Decision != nil || len(latest.Applied) != 0 {
					t.Fatalf("obsolete intent stranded its journal or bypassed policy: subject=%+v phase=%s attempt=%d settled=%t", state, latest.State, latest.Attempt, latest.FailureSettled)
				}
				if !intakefixture.EqualJSONTest(latest.Before, original.Before) || !intakefixture.EqualJSONTest(latest.After, original.After) {
					t.Fatal("settlement changed the recorded input or proposal")
				}
				{
					th, err := wt.Thread(c.Host, agentID)
					fixturekit.Must(t, err)
					n := slices.IndexFunc(th.Turns, func(q trace.QueuedTurn) bool { return q.Request.TurnID == id })
					if n < 0 || th.Turns[n].Status() != admission.SuppressedOutcome || th.Turns[n].Response != nil || len(th.Turns[n].Attempts) != 0 {
						t.Fatalf("obsolete delta executed or acquired a response: %+v", th)
					}
				}
				closeAuthority()
				retiredAddress.Store(address)
				f.Stop(t)
				f.Start(t)
				cleanup.Await(t, f)
				memberRepo, err = f.S.Repository(opProject)
				fixturekit.Must(t, err)
				ops, err := memberRepo.Operations(address)
				fixturekit.Must(t, err)
				found := false
				for _, recorded := range ops {
					if recorded.Operation.ID != op.ID {
						continue
					}
					found = true
					if !intakefixture.EqualJSONTest(recorded.Operation, op) || recorded.Result == nil || recorded.Result.Outcome != "cancelled" || !recorded.RetryAt.IsZero() {
						t.Fatalf("retired intent lost its history or settlement: %+v", recorded)
					}
					for _, h := range recorded.History {
						if h.Failure != "" || !h.RetryAt.IsZero() {
							t.Fatalf("suppression consumed an infrastructure retry: %+v", h)
						}
					}
				}
				if !found {
					t.Fatal("retired dispatch history is missing")
				}
				cleanup.Release()
				journey.LifecycleAwait(t, f, "legacy controller cleanup", func() bool {
					a, ok := intakefixture.ArchiveRecord(t, f.S.Store, address)
					return ok && !a.CleanedAt.IsZero()
				})
				haltGuardControllers(t, f.CrossRepoRatifyFixture)
				wt, g, _, closeAuthority, err = f.S.Lifecycle().ChangeContext(ctx, string(survivor))
				fixturekit.Must(t, err)
				for range 3 {
					fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, wt, g))
				}
				closeAuthority()
				f.Stop(t)
				f.Start(t)
				haltGuardControllers(t, f.CrossRepoRatifyFixture)
				wt, g, _, closeAuthority, err = f.S.Lifecycle().ChangeContext(ctx, string(survivor))
				fixturekit.Must(t, err)
				for range 3 {
					fixturekit.Must(t, f.S.Lifecycle().AdvanceChanges(ctx, wt, g))
				}
				if !intakefixture.EqualJSONTest(latest, journey.CurrentChange(t, f.S, survivor, c.ID)) {
					t.Fatal("restart reopened the settled change")
				}
				gone, err := trace.WorkstreamTraceGone(f.S.Current().Root, opProject, address)
				fixturekit.Must(t, err)
				if !gone {
					t.Fatal("survivor reopened cleaned controller history")
				}
				th, err := wt.Thread(c.Host, agentID)
				fixturekit.Must(t, err)
				if len(th.Turns) != len(beforeThread.Turns) {
					t.Fatalf("shared history changed length: before=%d after=%d", len(beforeThread.Turns), len(th.Turns))
				}
				for i, q := range th.Turns {
					if q.Request.TurnID != id {
						if !intakefixture.EqualJSONTest(q, beforeThread.Turns[i]) {
							t.Fatalf("unrelated shared turn changed: %s", q.Request.TurnID)
						}
						continue
					}
					if !intakefixture.EqualJSONTest(q.Request, legacy) || q.Status() != admission.SuppressedOutcome || q.Response != nil || len(q.Attempts) != 0 || q.Admission == nil || q.Admission.Assessment.Explanation == "" {
						t.Fatalf("legacy root lost its explained settlement or history: status=%s attempts=%d response=%t", q.Status(), len(q.Attempts), q.Response != nil)
					}
				}
				deliveries, err := wt.TaskDeliveries(c.Host)
				fixturekit.Must(t, err)
				if slices.ContainsFunc(deliveries, func(d trace.TaskDelivery) bool {
					return d.Task.Family == lifecycle.WorkgroupTaskFamily && d.Task.Target.Unit == c.ID
				}) {
					t.Fatal("unpinned intent reserved another reason")
				}
				f.Engine.Mu.Lock()
				runs := slices.Clone(f.Engine.Runs)
				f.Engine.Mu.Unlock()
				if slices.Contains(runs, id) {
					t.Fatal("the unpinned contribution started a model")
				}
				c, fault = f.S.Lifecycle().RetryChange(ctx, survivor, c.ID)
				if fault != nil {
					t.Fatal(fault)
				}
				if c.Attempt != original.Attempt+1 {
					t.Fatalf("explicit retry changed the bound: %+v", c)
				}
				starts := 0
				deps := f.S.Lifecycle().Dependencies
				architect := *deps.Options.Architect
				architect.Engine = &adaptertest.Engine{OnRun: func() error {
					starts++
					after := c.Before
					after.Slices = slices.Clone(after.Slices)
					after.Behavior += "\nRetain the shared checkpoint contract."
					raw, err := json.Marshal(after)
					if err != nil {
						return err
					}
					_, err = f.S.Lifecycle().DeltaTool(wt, c, intake.ArchitectAgent, lifecycle.DeltaDraftTool).Handle(ctx, raw)
					return err
				}}
				deps.Options.Architect = &architect
				fixturekit.Must(t, lifecycle.New(deps).QueueChangeTurn(ctx, wt, g, c, intake.ArchitectRole, intake.ArchitectAgent, lifecycle.DeltaDraftTool))
				for range 3 {
					fixturekit.Must(t, lifecycle.New(deps).RunChangeTurn(ctx, wt, c, intake.ArchitectRole, intake.ArchitectAgent, lifecycle.DeltaDraftTool))
				}
				if starts != 1 || journey.CurrentChange(t, f.S, survivor, c.ID).State != "debating" {
					t.Fatalf("explicit authorized retry did not progress exactly once: starts=%d", starts)
				}
			})
		}
	}
}

func TestSharedDeltaDefersUnverifiableLegacyRoot(t *testing.T) {
	t.Parallel()
	for _, evidence := range []string{"cause", "context", "phase-pins"} {
		t.Run(evidence, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f, stream, repo := journey.NewApprovedFixture(t, "delta-unknown-root")
			defer repo.Close()
			f.S.SetSole(journey.RuntimeFor(repo))
			groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
			fixturekit.Must(t, err)
			g, _ := trace.WorkgroupOf(groups, stream)
			c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "unknown-root", Kind: "amend", Scope: "workgroup", Change: "Retain checkpoint identity."})
			if fault != nil {
				t.Fatal(fault)
			}
			id := lifecycle.DeltaTurnID(c, intake.ArchitectAgent, lifecycle.DeltaDraftTool)
			fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: intake.ArchitectAgent, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.ServiceActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, Role: intake.ArchitectRole, ThreadID: intake.ArchitectAgent}))
			profile, _, err := f.S.Lifecycle().RoleExecution(f.S.Current(), intake.ArchitectRole)
			fixturekit.Must(t, err)
			legacy := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + id, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.AmendmentActor, Cause: lifecycle.WorkgroupChangeDocument(c.ID)}, AgentID: intake.ArchitectAgent, ThreadID: intake.ArchitectAgent, TurnID: id, Profile: profile, Prompt: "Draft the requested delta."}
			switch evidence {
			case "cause":
				legacy.Cause = "another-change"
			case "context":
				legacy.Context = "{"
			case "phase-pins":
				raw, err := json.Marshal(lifecycle.DeltaTurnInput{Address: stream, Change: c.ID, Role: intake.ArchitectRole, Agent: intake.ArchitectAgent, Tool: lifecycle.DeltaDraftTool, ChangeRevision: c.Revision, Turn: id, Phase: c.State, Attempt: c.Attempt})
				fixturekit.Must(t, err)
				legacy.Context = string(raw)
			}
			_, err = repo.EnqueueTurn(ctx, legacy)
			fixturekit.Must(t, err)
			before, err := repo.Thread(stream, intake.ArchitectAgent)
			fixturekit.Must(t, err)
			beforeDeliveries, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			for range 3 {
				err := f.S.Lifecycle().AdvanceChanges(ctx, repo, g)
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
					t.Fatalf("unverifiable authority did not defer: %v", err)
				}
			}
			after, err := repo.Thread(stream, intake.ArchitectAgent)
			fixturekit.Must(t, err)
			deliveries, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			if !intakefixture.EqualJSONTest(before, after) || !intakefixture.EqualJSONTest(c, journey.CurrentChange(t, f.S, stream, c.ID)) || !intakefixture.EqualJSONTest(beforeDeliveries, deliveries) {
				t.Fatalf("unknown authority changed persisted state: thread=%t journal=%t deliveries=%t", !intakefixture.EqualJSONTest(before, after), !intakefixture.EqualJSONTest(c, journey.CurrentChange(t, f.S, stream, c.ID)), !intakefixture.EqualJSONTest(beforeDeliveries, deliveries))
			}
		})
	}
}
