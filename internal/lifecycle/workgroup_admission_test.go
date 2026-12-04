package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDeltaAdmissionRefreshesAfterPlacementAndPreparation(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"drafting", "debating", "answering"} {
		for _, boundary := range []string{"placement", "preparation"} {
			for _, change := range []string{"phase", "attempt", "before", "unknown"} {
				t.Run(phase+"/"+boundary+"/"+change, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					f, stream, repo := journey.NewApprovedFixture(t, "delta-admission")
					defer func() { repo.Close() }()
					f.S.SetSole(journey.RuntimeFor(repo))
					groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
					fixturekit.Must(t, err)
					g, _ := trace.WorkgroupOf(groups, stream)
					c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "pinned", Kind: "amend", Scope: "workgroup", Change: "Preserve checkpoint identity."})
					if fault != nil {
						t.Fatal(fault)
					}
					c.State, c.Reviewers = phase, 1
					if phase != "drafting" {
						c.After = c.Before
					}
					fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
					original := c
					agentID, role, tool := intake.CommitteeAgent(1), intake.CommitteeRole, lifecycle.DeltaReviewTool
					if phase == "drafting" {
						agentID, role, tool = intake.ArchitectAgent, intake.ArchitectRole, lifecycle.DeltaDraftTool
					}
					if phase == "answering" {
						agentID, role, tool = intake.ArchitectAgent, intake.ArchitectRole, lifecycle.DeltaReplyTool
					}
					fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, role, agentID, tool))
					ops, err := repo.Operations(stream)
					fixturekit.Must(t, err)
					var operation coreadapter.Operation
					for _, op := range ops {
						if op.Operation.Action == lifecycle.DeltaTurnAction {
							operation = op.Operation
						}
					}
					input, err := lifecycle.DecodeDeltaTurn(operation)
					fixturekit.Must(t, err)
					if input.Turn != lifecycle.DeltaTurnID(c, agentID, tool) || input.ChangeRevision != c.Revision || input.Phase != c.State || input.Attempt != c.Attempt || input.Task == (admission.Reference{}) {
						t.Fatalf("operation lost its pinned contribution: %+v", input)
					}
					delivery, err := repo.TaskDelivery(input.Task)
					fixturekit.Must(t, err)
					if delivery.Request.TurnID != input.Turn || delivery.Request.ID != "request_"+input.Turn {
						t.Fatalf("reservation changed producer identity: %+v", delivery)
					}
					mutate := func() {
						switch change {
						case "phase":
							c.State = "presented"
						case "attempt":
							c.Attempt++
						case "before":
							c.Before.Behavior += " Different governing text."
						case "unknown":
							c.Revision++
							fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: lifecycle.WorkgroupChangeDocument(c.ID), Revision: c.Revision, Project: repo.Project(), Workstream: c.Host, At: f.S.Now(), Actor: intake.ServiceActor, Cause: "observer-unavailable"}, Path: lifecycle.WorkgroupChangePath(c.ID), Content: "{"}}))
							return
						}
						fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
					}
					starts := 0
					engine := &adaptertest.Engine{OnRun: func() error {
						starts++
						raw := json.RawMessage(`{"objections":[],"note":"The shared contract holds."}`)
						if tool == lifecycle.DeltaReplyTool {
							raw = json.RawMessage(`{"reply":"The shared contract holds."}`)
						}
						if tool == lifecycle.DeltaDraftTool {
							after := c.Before
							after.Slices = slices.Clone(after.Slices)
							after.Slices[0].Spec = intakefixture.AmendedSpec
							var err error
							raw, err = json.Marshal(after)
							if err != nil {
								return err
							}
						}
						_, err := f.S.Lifecycle().DeltaTool(repo, c, agentID, tool).Handle(ctx, raw)
						return err
					}}
					deps := f.S.Lifecycle().Dependencies
					committee := *deps.Options.Committee
					committee.Engine = engine
					deps.Options.Committee = &committee
					architect := *deps.Options.Architect
					architect.Engine = engine
					deps.Options.Architect = &architect
					if boundary == "preparation" {
						engine.PrepareFor = func(agent.Grants) error { mutate(); return nil }
					} else {
						runner := deps.ThreadRunner
						deps.ThreadRunner = func(cfg *config.Config, wt *trace.Repository, turns coreadapter.Turns, now func() time.Time) thread.Runner {
							r := runner(cfg, wt, turns, now)
							r.Place = func(context.Context, trace.Thread, trace.QueuedTurn) (thread.Placed, error) {
								mutate()
								return thread.Placed{}, nil
							}
							return r
						}
					}
					d := lifecycle.DeltaRunner{S: lifecycle.New(deps)}
					result, err := d.Apply(ctx, operation)
					var blocked *admission.Blocked
					if change == "unknown" {
						if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
							t.Fatalf("unavailable authority did not defer: %+v %v", result, err)
						}
					} else if err != nil || result.Outcome != admission.SuppressedOutcome {
						t.Fatalf("changed authority did not suppress: %+v %v", result, err)
					}
					th, err := repo.Thread(c.Host, agentID)
					fixturekit.Must(t, err)
					q := th.Turns[0]
					if starts != 0 || q.Response != nil || q.Admission == nil || q.Request.Task != input.Task {
						t.Fatalf("invalid contribution ran or acquired a response: %+v starts=%d", q, starts)
					}
					for _, attempt := range q.Attempts {
						if attempt.FailureClass != "" || attempt.Retry != nil {
							t.Fatalf("admission consumed an infrastructure retry: %+v", attempt)
						}
					}
					engine.PrepareFor = nil
					deps.ThreadRunner = f.S.Lifecycle().Dependencies.ThreadRunner
					original.Revision = c.Revision
					if change != "unknown" {
						original.Attempt = c.Attempt + 1
					}
					c = original
					fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
					f.Clock.Mu.Lock()
					f.Clock.At = f.Clock.At.Add(2 * time.Minute)
					f.Clock.Mu.Unlock()
					controller := lifecycle.New(deps)
					if change == "unknown" {
						cfg := f.S.Current()
						fixturekit.Must(t, repo.Close())
						repo, err = trace.Open(cfg.Root, cfg.Project)
						fixturekit.Must(t, err)
						f.S.SetSole(journey.RuntimeFor(repo))
						resumed := lifecycle.DeltaRunner{S: controller}
						observation, err := resumed.Inspect(ctx, operation)
						fixturekit.Must(t, err)
						if observation.State != coreadapter.EffectAbsent {
							t.Fatalf("repaired authority remained held: %+v", observation)
						}
						result, err := resumed.Apply(ctx, operation)
						fixturekit.Must(t, err)
						if result.Outcome != "completed" {
							t.Fatalf("repaired delta did not finish: %+v", result)
						}
					} else {
						fixturekit.Must(t, controller.RunChangeTurn(ctx, repo, c, role, agentID, tool))
					}
					latest := journey.CurrentChange(t, f.S, stream, c.ID)
					if starts != 1 || !lifecycle.NameRecorded(latest, agentID, tool) {
						t.Fatalf("later valid work did not record exactly one contribution: starts=%d change=%+v", starts, latest)
					}
				})
			}
		}
	}
}

func TestSharedDraftReservesItsOriginalRootAndRefreshesAfterWaits(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"reservation", "enqueue", "placement", "preparation", "captured"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newCrossRepoRatifyFixture(t)
			defer f.Stop(t)
			for _, member := range []struct {
				project config.ProjectID
				stream  config.WorkstreamID
			}{{f.Project, f.Stream1}, {f.Project2, f.Stream2}} {
				intakefixture.Eventually(t, "member ready", func() bool {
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
			defer func() { wt.Close() }()
			groups, _, err := trace.Workgroups(wt)
			fixturekit.Must(t, err)
			g := groups[0]
			host := g.Members[0]
			members, err := f.S.Lifecycle().CrossRepoMemberRepos(ctx, g)
			fixturekit.Must(t, err)
			input, ready, err := f.S.Lifecycle().PrepareProjectSpecDraft(ctx, wt, g, members)
			fixturekit.Must(t, err)
			if !ready {
				t.Fatal("shared draft has no authority")
			}
			root := input.Turn
			deps := f.S.Lifecycle().Dependencies
			mutate := func() {
				reviseRefreshMember(t, f, f.Stream2, plan.SpecDocument, intakefixture.CrossSpec2+"\nLocal requests retain ordering.\n")
			}
			starts := 0
			engine := &adaptertest.Engine{OnRun: func() error {
				starts++
				data, err := json.Marshal(validProjectSpecDraft(f))
				if err != nil {
					return err
				}
				_, err = f.S.Lifecycle().ProjectSpecDraftTool(wt, g, host, input.Turn).Handle(ctx, data)
				if err == nil && boundary == "captured" {
					return errors.New("provider response was lost after delivery")
				}
				return err
			}}
			architect := *deps.Options.Architect
			architect.Engine = engine
			deps.Options.Architect = &architect
			var reserved trace.TaskDelivery
			sentinel := errors.New("stopped after reservation")
			if boundary == "reservation" {
				deps.EnqueueWorkgroup = func(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, task admission.Task) (trace.QueuedTurn, error) {
					port := service.TaskAdmission{Store: repo, Now: f.S.Now, Resolve: func(ctx context.Context, task admission.Task) admission.Assessment {
						return f.S.Lifecycle().AssessWorkgroupTask(ctx, repo, task)
					}}
					reserved, err = port.Reserve(ctx, task, req)
					fixturekit.Must(t, err)
					return trace.QueuedTurn{}, sentinel
				}
			} else if boundary == "enqueue" {
				enqueue := deps.EnqueueWorkgroup
				deps.EnqueueWorkgroup = func(ctx context.Context, repo *trace.Repository, req trace.TurnRequest, task admission.Task) (trace.QueuedTurn, error) {
					mutate()
					return enqueue(ctx, repo, req, task)
				}
			} else if boundary == "placement" {
				base := deps.ThreadRunner
				deps.ThreadRunner = func(cfg *config.Config, repo *trace.Repository, turns coreadapter.Turns, now func() time.Time) thread.Runner {
					r := base(cfg, repo, turns, now)
					r.Place = func(context.Context, trace.Thread, trace.QueuedTurn) (thread.Placed, error) {
						mutate()
						return thread.Placed{}, nil
					}
					return r
				}
			} else if boundary == "preparation" {
				engine.PrepareFor = func(agent.Grants) error { mutate(); return nil }
			}
			err = lifecycle.New(deps).DispatchProjectSpecDraft(ctx, wt, g, host, members, input)
			if boundary == "reservation" {
				if !errors.Is(err, sentinel) {
					t.Fatalf("reservation window: %v", err)
				}
				if reserved.Request.TurnID != root || reserved.Request.ID != "request_"+root || reserved.Reference.Project != string(wt.Project()) || reserved.Reference.Workstream != string(host) {
					t.Fatalf("root lost its producer or host: %+v", reserved)
				}
				fixturekit.Must(t, wt.Close())
				wt, err = trace.OpenWorkgroupAuthority(f.S.Current().Root, id)
				fixturekit.Must(t, err)
			} else if boundary == "captured" {
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Pending {
					t.Fatalf("captured output did not stop another attempt: %v", err)
				}
				th, err := wt.Thread(host, intake.ArchitectAgent)
				fixturekit.Must(t, err)
				if starts != 1 || len(th.Turns) != 1 || th.Turns[0].Response != nil || len(th.Turns[0].Attempts) != 1 {
					t.Fatalf("captured output retried or acquired a response: starts=%d thread=%+v", starts, th)
				}
			} else {
				var blocked *admission.Blocked
				if boundary == "enqueue" {
					if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
						t.Fatalf("stale pins were reserved: %v", err)
					}
				} else {
					fixturekit.Must(t, err)
				}
				th, err := wt.Thread(host, intake.ArchitectAgent)
				fixturekit.Must(t, err)
				if boundary == "enqueue" {
					if len(th.Turns) != 0 {
						t.Fatal("stale input enqueued a request")
					}
				} else if len(th.Turns) != 1 || th.Turns[0].Response != nil || th.Turns[0].Status() != admission.SuppressedOutcome {
					t.Fatalf("stale shared turn acquired a response: %+v", th)
				}
				if starts != 0 {
					t.Fatalf("stale shared input started %d models", starts)
				}
			}
			deps.EnqueueWorkgroup = f.S.Lifecycle().Dependencies.EnqueueWorkgroup
			deps.ThreadRunner = f.S.Lifecycle().Dependencies.ThreadRunner
			engine.PrepareFor = nil
			input, ready, err = f.S.Lifecycle().PrepareProjectSpecDraft(ctx, wt, g, members)
			fixturekit.Must(t, err)
			if !ready {
				t.Fatal("later shared input was not actionable")
			}
			fixturekit.Must(t, lifecycle.New(deps).DispatchProjectSpecDraft(ctx, wt, g, host, members, input))
			fixturekit.Must(t, lifecycle.New(deps).DispatchProjectSpecDraft(ctx, wt, g, host, members, input))
			if starts != 1 {
				t.Fatalf("later shared draft started %d times", starts)
			}
			th, err := wt.Thread(host, intake.ArchitectAgent)
			fixturekit.Must(t, err)
			if boundary == "captured" && (len(th.Turns) != 1 || th.Turns[0].Response != nil || th.Turns[0].Status() != admission.SuppressedOutcome) {
				t.Fatalf("captured effect reconciliation synthesized a response: %+v", th)
			}
			if boundary == "reservation" && (len(th.Turns) != 1 || !intakefixture.EqualJSONTest(th.Turns[0].Request, reserved.Request)) {
				t.Fatalf("restart changed the reserved root: %+v", th)
			}
		})
	}
}

func TestSharedDeltaSettlesLegacyRequestsAndAllowsLaterWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := journey.NewApprovedFixture(t, "delta-legacy")
	defer func() { repo.Close() }()
	f.S.SetSole(journey.RuntimeFor(repo))
	_, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
	fixturekit.Must(t, err)
	c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "current", Kind: "amend", Scope: "workgroup", Change: "Retain checkpoint identity."})
	if fault != nil {
		t.Fatal(fault)
	}
	c.State, c.Reviewers, c.After = "debating", 1, c.Before
	fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
	agentID := intake.CommitteeAgent(1)
	h := trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: agentID, Revision: 1, Project: repo.Project(), Workstream: stream, At: f.S.Now(), Actor: intake.ServiceActor, Cause: "fixture"}
	fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: intake.CommitteeRole, ThreadID: agentID}))
	profile, _, err := f.S.Lifecycle().RoleExecution(f.S.Current(), intake.CommitteeRole)
	fixturekit.Must(t, err)
	h.Schema, h.ID, h.Cause = "osmia.trace.turn-request", "request_legacy-shared", lifecycle.WorkgroupChangeDocument(c.ID)
	legacy := trace.TurnRequest{Header: h, AgentID: agentID, ThreadID: agentID, TurnID: "legacy-shared", Profile: profile, Prompt: "Review the shared delta."}
	_, err = repo.EnqueueTurn(ctx, legacy)
	fixturekit.Must(t, err)
	unknown := legacy
	unknown.ID, unknown.TurnID, unknown.Cause, unknown.ParentTurn = "request_unknown-shared", "unknown-shared", "unavailable-response", "missing-shared-parent"
	_, err = repo.EnqueueTurn(ctx, unknown)
	fixturekit.Must(t, err)
	starts := 0
	engine := &adaptertest.Engine{OnRun: func() error {
		starts++
		_, err := f.S.Lifecycle().DeltaTool(repo, c, agentID, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The current contract holds."}`))
		return err
	}}
	deps := f.S.Lifecycle().Dependencies
	committee := *deps.Options.Committee
	committee.Engine = engine
	deps.Options.Committee = &committee
	controller := lifecycle.New(deps)
	fixturekit.Must(t, controller.RunChangeTurn(ctx, repo, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	th, err := repo.Thread(stream, agentID)
	fixturekit.Must(t, err)
	if starts != 1 || len(th.Turns) != 3 || th.Turns[0].Status() != admission.SuppressedOutcome || th.Turns[0].Response != nil || th.Turns[1].Status() != admission.DeferredOutcome || th.Turns[1].Response != nil || len(th.Turns[0].Attempts) != 0 || len(th.Turns[1].Attempts) != 0 || th.Turns[2].Response == nil {
		t.Fatalf("legacy admission obstructed or duplicated valid work: starts=%d thread=%+v", starts, th)
	}
	before := th
	cfg := f.S.Current()
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	f.S.SetSole(journey.RuntimeFor(repo))
	for range 3 {
		fixturekit.Must(t, controller.RunChangeTurn(ctx, repo, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	}
	th, err = repo.Thread(stream, agentID)
	fixturekit.Must(t, err)
	deliveries, err := repo.TaskDeliveries(stream)
	fixturekit.Must(t, err)
	deliveries = slices.DeleteFunc(deliveries, func(d trace.TaskDelivery) bool { return d.Task.Family != lifecycle.WorkgroupTaskFamily })
	if starts != 1 || !intakefixture.EqualJSONTest(before, th) || len(deliveries) != 1 {
		t.Fatalf("reopen changed retained history or repeated delivery: starts=%d deliveries=%+v thread=%+v", starts, deliveries, th)
	}
}

func TestDeltaIntentRecoversTheReservedPhaseSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repo := journey.NewApprovedFixture(t, "delta-reserve")
	defer func() { repo.Close() }()
	f.S.SetSole(journey.RuntimeFor(repo))
	groups, err := trace.EnsureWorkgroups(ctx, repo, []config.WorkstreamID{stream}, f.S.Now(), intake.ServiceActor, "fixture")
	fixturekit.Must(t, err)
	g, _ := trace.WorkgroupOf(groups, stream)
	c, fault := f.S.Lifecycle().RequestChange(ctx, string(stream), lifecycle.ChangeRequest{Key: "reserved", Kind: "amend", Scope: "workgroup", Change: "Keep checkpoints ordered."})
	if fault != nil {
		t.Fatal(fault)
	}
	c.State, c.Reviewers, c.After = "debating", 2, c.Before
	fixturekit.Must(t, f.S.Lifecycle().SaveChange(ctx, repo, &c))
	pinnedRevision := c.Revision
	agentID := intake.CommitteeAgent(2)
	deps := f.S.Lifecycle().Dependencies
	var reserved trace.TaskDelivery
	stop := errors.New("reserved before enqueue")
	deps.EnqueueWorkgroup = func(ctx context.Context, wt *trace.Repository, req trace.TurnRequest, task admission.Task) (trace.QueuedTurn, error) {
		port := service.TaskAdmission{Store: wt, Now: f.S.Now, Resolve: func(ctx context.Context, task admission.Task) admission.Assessment {
			return f.S.Lifecycle().AssessWorkgroupTask(ctx, wt, task)
		}}
		reserved, err = port.Reserve(ctx, task, req)
		fixturekit.Must(t, err)
		return trace.QueuedTurn{}, stop
	}
	err = lifecycle.New(deps).QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool)
	if !errors.Is(err, stop) {
		t.Fatalf("reservation interruption: %v", err)
	}
	_, err = f.S.Lifecycle().DeltaTool(repo, c, intake.CommitteeAgent(1), lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The first contribution is recorded."}`))
	fixturekit.Must(t, err)
	c = journey.CurrentChange(t, f.S, stream, c.ID)
	cfg := f.S.Current()
	fixturekit.Must(t, repo.Close())
	repo, err = trace.Open(cfg.Root, cfg.Project)
	fixturekit.Must(t, err)
	f.S.SetSole(journey.RuntimeFor(repo))
	fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	fixturekit.Must(t, f.S.Lifecycle().QueueChangeTurn(ctx, repo, g, c, intake.CommitteeRole, agentID, lifecycle.DeltaReviewTool))
	ops, err := repo.Operations(stream)
	fixturekit.Must(t, err)
	var operation coreadapter.Operation
	for _, op := range ops {
		if op.Operation.Action == lifecycle.DeltaTurnAction {
			if operation.ID != "" {
				t.Fatal("replay duplicated dispatch intent")
			}
			operation = op.Operation
		}
	}
	input, err := lifecycle.DecodeDeltaTurn(operation)
	fixturekit.Must(t, err)
	th, err := repo.Thread(stream, agentID)
	fixturekit.Must(t, err)
	if input.ChangeRevision != pinnedRevision || input.Task != reserved.Reference || len(th.Turns) != 1 || !intakefixture.EqualJSONTest(th.Turns[0].Request, reserved.Request) {
		t.Fatalf("recovery replaced the original phase snapshot: input=%+v reserved=%+v thread=%+v", input, reserved, th)
	}
	bad := input
	bad.ChangeRevision = c.Revision
	altered := operation
	altered.Input, err = json.Marshal(bad)
	fixturekit.Must(t, err)
	_, err = (lifecycle.DeltaRunner{S: f.S.Lifecycle()}).Inspect(ctx, altered)
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
		t.Fatalf("conflicting operation pins acquired authority: %v", err)
	}
	starts := 0
	engine := &adaptertest.Engine{OnRun: func() error {
		starts++
		_, err := f.S.Lifecycle().DeltaTool(repo, c, agentID, lifecycle.DeltaReviewTool).Handle(ctx, json.RawMessage(`{"objections":[],"note":"The second contribution is recorded."}`))
		return err
	}}
	deps = f.S.Lifecycle().Dependencies
	committee := *deps.Options.Committee
	committee.Engine = engine
	deps.Options.Committee = &committee
	d := lifecycle.DeltaRunner{S: lifecycle.New(deps)}
	for range 3 {
		result, err := d.Apply(ctx, operation)
		fixturekit.Must(t, err)
		if result.Outcome != "completed" {
			t.Fatalf("reserved contribution did not reconcile: %+v", result)
		}
	}
	c = journey.CurrentChange(t, f.S, stream, c.ID)
	if starts != 1 || len(c.Debate) != 2 {
		t.Fatalf("recovery duplicated a start or lost a captured sibling contribution: starts=%d change=%+v", starts, c)
	}
}
