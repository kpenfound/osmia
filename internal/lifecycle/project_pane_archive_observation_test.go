package lifecycle_test

import (
	context "context"
	errors "errors"
	fmt "fmt"
	reflect "reflect"
	slices "slices"
	"strings"
	sync "sync"
	testing "testing"
	time "time"

	"github.com/kpenfound/osmia/internal/servicetest/journey"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	config "github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	pulls "github.com/kpenfound/osmia/internal/pulls"
	runtime "github.com/kpenfound/osmia/internal/runtime"
	seal "github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/thread"
	trace "github.com/kpenfound/osmia/internal/trace"
)

type paneArchivePulls struct {
	*fixturekit.FakePulls
	mu       sync.Mutex
	answers  map[string]pulls.PullRequest
	fail     bool
	observed map[string]int
}

func (p *paneArchivePulls) Find(_ context.Context, _, _, branch string) ([]pulls.PullRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.observed[branch]++
	if p.fail {
		return nil, errors.New("provider unavailable")
	}
	if pr, ok := p.answers[branch]; ok {
		return []pulls.PullRequest{pr}, nil
	}
	return nil, nil
}

func TestProjectPaneArchivedPublicationObservationAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, graph := range []string{trace.EdgeHardBlock, trace.EdgeContract, "edgeless", "single"} {
		t.Run(graph, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			host := &paneArchivePulls{FakePulls: &fixturekit.FakePulls{}, answers: map[string]pulls.PullRequest{}, observed: map[string]int{}}
			var f *journey.ProductionDesignFixture
			var publications []api.DeliveryPublication
			initialTurns := map[config.WorkstreamID]trace.TurnRequest{}
			var queued fixturekit.Latch
			t.Cleanup(queued.Release)
			beforeDelivery := func(p api.DeliveryPublication) {
				if graph != "edgeless" {
					host.mu.Lock()
					host.answers[p.Branch] = pulls.PullRequest{Number: p.PullRequest, State: "open", Head: p.Branch, HeadRepository: p.Fork, Base: p.Base, HeadCommit: p.Commit}
					host.mu.Unlock()
				}
				if graph != "edgeless" && graph != "single" {
					return
				}
				for _, m := range resolutionMembers(f) {
					if intake.FeatureBranch(m.stream) != p.Branch {
						continue
					}
					repo, err := f.S.Repository(m.project)
					fixturekit.Must(t, err)
					journey.LifecycleAwait(t, f, "initial mason queued before delivery", func() bool {
						threads, err := repo.Threads(m.stream)
						fixturekit.Must(t, err)
						for _, th := range threads {
							if th.Identity.Role != intake.MasonRole || len(th.Turns) == 0 {
								continue
							}
							q := th.Turns[0]
							if q.Claim != nil || q.Response != nil || !q.CompletedAt.IsZero() {
								t.Fatalf("initial mason ran before delivery: %+v", q)
							}
							initialTurns[m.stream] = q.Request
							return true
						}
						return false
					})
				}
			}
			configuration := journey.ProductionDesignConfiguration{Wait: journey.LifecycleAwait, Options: func(opts *journey.Options) {
				opts.PullRequests = host
				journey.AppendConfig(t, opts, "\n[roles.mason]\nsandbox = \"container\"\nimage = \"fixture-image\"\n")
			}, Checkpoint: func(ctx context.Context, step string) error {
				if strings.HasPrefix(step, "mason-turn-queued:") {
					select {
					case <-queued.Done():
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			}}
			if graph == "single" {
				f = journey.NewConfiguredProductionDesignFixture(t, configuration)
				f.Stream1 = f.Origin
				f.StartOwner(t)
				var packet api.PacketResponse
				journey.LifecycleAwait(t, f, "single-member packet", func() bool {
					got, err := f.C.Packet(ctx, f.Origin)
					packet = got
					return err == nil
				})
				_, err := f.C.Ratify(ctx, f.Origin, packet.Packet.Revision.Spec, packet.Packet.Revision.Plan, packet.ProjectSpecRevision)
				fixturekit.Must(t, err)
				journey.LifecycleAwait(t, f, "single-member completed seal", func() bool {
					repo, err := f.S.Repository(f.Project)
					fixturekit.Must(t, err)
					_, _, found, err := seal.Latest(repo, f.Origin)
					fixturekit.Must(t, err)
					return found
				})
				prepareResolutionConversation(t, f)
				repo, err := f.S.Repository(f.Project)
				fixturekit.Must(t, err)
				cfg := f.S.Current().For(f.Project)
				p := api.DeliveryPublication{Status: delivery.PublicationOpened, Upstream: cfg.Project.Upstream, Fork: cfg.Project.PushRepository(), Base: "main", Branch: intake.FeatureBranch(f.Origin), Commit: fixturekit.Git(t, cfg.Project.Clone, "-C", cfg.Project.Clone, "rev-parse", "refs/heads/"+intake.FeatureBranch(f.Origin)), PullRequest: 101}
				beforeDelivery(p)
				journey.ResolutionDocument(t, repo, f.Origin, delivery.PublicationDocument, delivery.PublicationPath, p)
				h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "delivered-for-pane", Revision: 1, Project: f.Project, Workstream: f.Origin, At: f.Clock.Now(), Actor: intake.OwnerActor, Cause: "fixture"}
				_, err = repo.SetFeatureState(ctx, h, intake.DeliveredState, "Owner-approved ready PR published")
				fixturekit.Must(t, err)
				publications = []api.DeliveryPublication{p}
			} else {
				edge := graph
				if graph == "edgeless" {
					edge = ""
				}
				f = resolutionApprovedFixture(t, configuration, edge, host)
				publications = deliverResolutionMembers(t, f, beforeDelivery)
			}
			defer f.Stop(t)
			members := resolutionMembers(f)
			if graph == "single" {
				members = members[:1]
			}
			queued.Release()
			if graph == "edgeless" || graph == "single" {
				for _, m := range members {
					repo, err := f.S.Repository(m.project)
					fixturekit.Must(t, err)
					state, err := repo.Workflow(m.stream, trace.FeatureSubject)
					fixturekit.Must(t, err)
					if state.Value != intake.DeliveredState {
						t.Fatalf("initial turn released without delivery: %+v", state)
					}
					req := initialTurns[m.stream]
					journey.LifecycleAwait(t, f, "initial build acknowledged after delivery", func() bool {
						th, err := repo.Thread(m.stream, req.AgentID)
						fixturekit.Must(t, err)
						q := th.Turns[0]
						ops, err := repo.Operations(m.stream)
						fixturekit.Must(t, err)
						for _, op := range ops {
							in, err := thread.DecodeTurn(op.Operation)
							if err != nil || in.Workstream != m.stream || in.Agent != req.AgentID || in.Turn != req.TurnID {
								continue
							}
							for _, action := range op.History {
								if action.Failure != "" {
									t.Fatalf("initial build failed after delivery: %s", action.Failure)
								}
							}
							if q.CompletedAt.IsZero() || op.Result == nil || !op.Acknowledged {
								return false
							}
							if op.Result.Outcome != admission.SuppressedOutcome || op.Result.Evidence != "feature no longer authorizes execution" {
								t.Fatalf("initial turn of a delivered feature settled as %+v", op.Result)
							}
							if len(th.Turns) != 1 || th.Active != "" || q.Status() != admission.SuppressedOutcome || q.Claim != nil || q.Response != nil || len(q.Attempts) != 0 {
								t.Fatalf("initial turn of a delivered feature started: %+v", q)
							}
							if !reflect.DeepEqual(q.Request, req) {
								t.Fatalf("initial turn's request changed: %+v, want %+v", q.Request, req)
							}
							return true
						}
						return false
					})
				}
			}
			initial, err := f.C.Status(ctx, f.Stream1)
			fixturekit.Must(t, err)
			group := initial.Workgroup
			if group == nil || len(group.Members) != len(members) {
				t.Fatalf("group=%+v", group)
			}
			conversation, err := f.C.Conversation(ctx, f.Origin)
			fixturekit.Must(t, err)
			if len(conversation.Entries) == 0 {
				t.Fatal("original design conversation is empty")
			}
			await := func(phase string, ready func() bool) {
				t.Helper()
				journey.LifecycleAwait(t, f, phase, func() bool {
					if ready() {
						return true
					}
					f.Clock.Advance(10 * time.Minute)
					return false
				})
			}
			resolvedRevision := func() int {
				t.Helper()
				repo, err := f.S.Repository(f.Project)
				fixturekit.Must(t, err)
				if graph != "single" {
					repo, err = trace.OpenWorkgroupAuthority(f.S.Current().Root, group.ID)
					fixturekit.Must(t, err)
					defer repo.Close()
				}
				ids, rev, err := trace.ResolvedWorkgroups(repo)
				fixturekit.Must(t, err)
				if rev > 0 && !slices.Equal(ids, []config.WorkgroupID{group.ID}) {
					t.Fatalf("resolved groups=%v", ids)
				}
				if graph != "single" {
					active, err := trace.ProjectSpecActive(repo, group.ID)
					fixturekit.Must(t, err)
					if active != (rev == 0) {
						t.Fatalf("project spec active=%v revision=%d", active, rev)
					}
				}
				return rev
			}
			merge := func(i int) {
				p := publications[i]
				host.mu.Lock()
				host.answers[p.Branch] = pulls.PullRequest{Number: p.PullRequest, State: "closed", Merged: true, MergeCommit: fmt.Sprintf("merged-%d", i), Head: p.Branch, HeadRepository: p.Fork, Base: p.Base, HeadCommit: p.Commit}
				host.mu.Unlock()
				f.Clock.Advance(10 * time.Minute)
			}
			archived := members
			shown := members
			if graph == trace.EdgeHardBlock {
				merge(0)
				down, err := f.S.Repository(f.Project2)
				fixturekit.Must(t, err)
				await("sink wait cleared", func() bool {
					wait, err := lifecycle.EdgeWaitDisplay(down, f.Stream2)
					fixturekit.Must(t, err)
					return wait == ""
				})
				await("manager archives and cleans up the merged member", func() bool {
					a, ok := intakefixture.ArchiveRecord(t, f.S.Store, members[0].stream)
					return ok && a.Actor == runtime.ArchiveActorManager && !a.CleanedAt.IsZero()
				})
				archived = members[1:]
			}
			for _, m := range archived {
				_, err := f.C.Archive(ctx, m.stream)
				fixturekit.Must(t, err)
				await("authorized archive cleanup", func() bool {
					a, ok := intakefixture.ArchiveRecord(t, f.S.Store, m.stream)
					return ok && !a.CleanedAt.IsZero()
				})
			}
			merged := map[config.WorkstreamID]bool{}
			if graph == trace.EdgeHardBlock {
				merged[members[0].stream] = true
			}
			check := func(wantRevision int) {
				t.Helper()
				list, err := f.C.Statuses(ctx)
				fixturekit.Must(t, err)
				for _, m := range shown {
					wantState, wantWait := "delivered (merged)", ""
					if !merged[m.stream] {
						wantState = "blocked"
						wantWait = fmt.Sprintf("archived member %s has no pinned merge or cancel evidence; workgroup remains unresolved", m.stream)
					}
					row, err := f.C.Status(ctx, m.stream)
					fixturekit.Must(t, err)
					rows := []api.WorkstreamStatus{row}
					for _, item := range list.Workstreams {
						if item.Workstream == m.stream {
							rows = append(rows, item)
						}
					}
					if len(rows) != 2 {
						t.Fatalf("pane lost or duplicated member %s", m.stream)
					}
					for _, row := range rows {
						if !row.Archived || !row.TraceDeleted || row.DisplayState != wantState || row.Wait != wantWait || !reflect.DeepEqual(row.Workgroup, group) {
							t.Fatalf("pane member=%+v want %q wait=%q group=%+v", row, wantState, wantWait, group)
						}
					}
					gone, err := trace.WorkstreamTraceGone(f.S.Current().Root, m.project, m.stream)
					fixturekit.Must(t, err)
					if !gone {
						t.Fatal("pane recreated cleaned member history")
					}
				}
				if graph != "single" {
					authority, err := trace.OpenWorkgroupAuthority(f.S.Current().Root, group.ID)
					fixturekit.Must(t, err)
					entries, err := service.ConversationEntries(authority, f.Origin)
					fixturekit.Must(t, err)
					fixturekit.Must(t, authority.Close())
					origin, err := f.S.Repository(f.Project)
					fixturekit.Must(t, err)
					design, err := origin.DesignerThread(f.DesignSession)
					fixturekit.Must(t, err)
					designed := map[string]bool{}
					for _, q := range design.Turns {
						designed[q.Request.TurnID] = true
					}
					shared := slices.DeleteFunc(slices.Clone(conversation.Entries), func(e api.ConversationEntry) bool { return designed[e.Turn] })
					if len(entries) < len(shared) || !slices.Equal(entries[:len(shared)], shared) {
						t.Fatal("workgroup lost the original shared conversation")
					}
				}
				if got := resolvedRevision(); got != wantRevision {
					t.Fatalf("resolution revision=%d want %d", got, wantRevision)
				}
			}
			check(0)
			for _, scenario := range []string{"open", "earlier merge", "closed", "failure"} {
				host.mu.Lock()
				host.fail = scenario == "failure"
				host.observed = map[string]int{}
				for i, m := range members {
					if graph == trace.EdgeHardBlock && m.stream == f.Stream1 {
						continue
					}
					p := publications[i]
					pr := pulls.PullRequest{Number: p.PullRequest, State: "open", Head: p.Branch, HeadRepository: p.Fork}
					if scenario == "earlier merge" {
						pr.Number, pr.Merged, pr.MergeCommit = p.PullRequest-1, true, "earlier-tip"
					}
					if scenario == "closed" {
						pr.State = "closed"
					}
					host.answers[p.Branch] = pr
				}
				host.mu.Unlock()
				await(scenario+" observed by controller", func() bool {
					host.mu.Lock()
					defer host.mu.Unlock()
					for _, m := range archived {
						if host.observed[intake.FeatureBranch(m.stream)] < 2 {
							return false
						}
					}
					return true
				})
				check(0)
			}
			host.mu.Lock()
			host.fail = false
			host.mu.Unlock()
			for i, m := range members {
				if graph == trace.EdgeHardBlock && i == 0 {
					continue
				}
				merge(i)
				await("exact archived publication merged", func() bool {
					a, ok := intakefixture.ArchiveRecord(t, f.S.Store, m.stream)
					return ok && lifecycle.ArchiveResolved(a)
				})
				merged[m.stream] = true
				wantRevision := 0
				if i == len(members)-1 {
					await("last merge resolves group", func() bool { return resolvedRevision() == 1 })
					wantRevision = 1
				}
				check(wantRevision)
				f.Stop(t)
				f.Start(t)
				check(wantRevision)
			}
			f.Stop(t)
			f.Start(t)
			check(1)
		})
	}
}
