package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/events"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

func assemblyFixture(t *testing.T) *discoveryNotices {
	t.Helper()
	k := newDiscoveryNotices(t)
	graph, err := plan.Encode(plan.Plan{Version: plan.Version, Units: []plan.Unit{{ID: "resume", Title: "Resume", Task: "Resume", Acceptance: []string{"Works"}, Criteria: []string{"spec#1"}}}})
	fixturekit.Must(t, err)
	sealed, err := seal.Encode(seal.Seal{Version: seal.Version, Seal: 1, Round: 1, Revision: shed.Pin{Spec: 1, Plan: 1}, SpecHash: seal.SpecHash(fixturekit.ValidSpec), Base: seal.Base{Remote: "upstream", Branch: "main", Commit: strings.Repeat("a", 40)}, Branch: "osmia/" + string(k.stream), Workspace: "/fixture"})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "fixture"}
	ph := h
	ph.ID = plan.PlanDocument
	sh := h
	sh.ID = seal.DocumentID
	fixturekit.Must(t, k.repo.RecordDocuments(context.Background(), []trace.Document{{Header: ph, Path: plan.PlanPath, Content: string(graph)}, {Header: sh, Path: seal.Path, Content: string(sealed)}}))
	k.unit(t, "resume", UnitImplementing)
	return k
}

func assemblyDiscovery(t *testing.T, k *discoveryNotices, id, disposition, unit string) {
	t.Helper()
	docs, err := trace.DocumentRevisions(k.repo, k.stream, "discoveries/"+id+".json")
	fixturekit.Must(t, err)
	data, err := json.Marshal(workDiscovery{ID: id, Description: "Required supplier artifact", Criterion: "spec#1", Disposition: disposition, Unit: unit})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: len(docs) + 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "fixture"}
	fixturekit.Must(t, k.repo.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: "discoveries/" + id + ".json", Content: string(data)}}))
}

func assemblyReconcile(t *testing.T, k *discoveryNotices) {
	t.Helper()
	fixturekit.Must(t, k.s.assemblyWaitPass(context.Background(), k.repo))
	k.pass(t)
}

func assemblyView(t *testing.T, k *discoveryNotices) WorkstreamStatus {
	t.Helper()
	state := BuildingState
	v := WorkstreamStatus{Project: k.project.ID, Workstream: k.stream, State: &state, DisplayState: "building", Status: &StatusView{Note: "Units are running", Agents: []string{"The mason is building"}}}
	fixturekit.Must(t, k.s.presentAssemblyPhase(k.repo, &v))
	return v
}

func TestAssemblyWaitSurvivesNoOpAndRecovery(t *testing.T) {
	t.Parallel()
	k := assemblyFixture(t)
	assemblyDiscovery(t, k, "discovery-artifact", "open", "")
	assemblyReconcile(t, k)
	k.runManager(t, false)
	k.unit(t, "resume", UnitMerged)
	fixturekit.Must(t, k.s.assemblyWaitPass(context.Background(), k.repo))
	k.reopenAll(t)
	k.act = func(_ context.Context, p coreadapter.PreparedTurn) error {
		for _, text := range []string{"all units in the current sealed plan have merged", "discovery-artifact", "Required supplier artifact", "escalate_discovery"} {
			if !strings.Contains(p.Prompt, text) {
				return fmt.Errorf("missing %q in %s", text, p.Prompt)
			}
		}
		return nil
	}
	assemblyReconcile(t, k)
	k.runManager(t, true)
	for range 3 {
		assemblyDiscovery(t, k, "discovery-artifact", "open", "")
		assemblyReconcile(t, k)
		k.runManager(t, false)
	}
	k.reopenAll(t)
	assemblyReconcile(t, k)
	k.runManager(t, false)
	v := assemblyView(t, k)
	if k.calls != 1 || v.DisplayState != "blocked" || !strings.Contains(v.Wait, "discovery-artifact") || v.Status.Attention == "" || v.Status.Note == "Units are running" || len(v.Status.Agents) != 0 {
		t.Fatalf("calls=%d status=%+v note=%+v", k.calls, v, v.Status)
	}
	records, err := trace.DocumentRevisions(k.repo, k.stream, "assembly/wait.json")
	fixturekit.Must(t, err)
	if len(records) != 1 || !strings.Contains(records[0].Content, "discovery-artifact") {
		t.Fatalf("wait evidence: %+v", records)
	}
}

func TestAssemblyWaitMultipleBlockersAndQueuedResolution(t *testing.T) {
	t.Parallel()
	k := assemblyFixture(t)
	k.unit(t, "resume", UnitMerged)
	assemblyDiscovery(t, k, "discovery-artifact", "open", "")
	assemblyDiscovery(t, k, "discovery-contract", "assigned", "repair")
	k.unit(t, "repair", UnitImplementing)
	h := trace.Header{Schema: "osmia.trace.amendment", Version: trace.Version, ID: "repair", Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "fixture"}
	fixturekit.Must(t, k.repo.Append(context.Background(), trace.Amendment{Header: h, Requester: ownerActor, Role: trace.Manager, Thread: trace.Manager, Turn: "repair", Citations: []string{"spec#1"}, Change: "Repair", Reason: "Necessary", Seal: 1, SealRevision: 1, SpecHash: seal.SpecHash(fixturekit.ValidSpec)}))
	assemblyReconcile(t, k)
	v := assemblyView(t, k)
	for _, text := range []string{"discovery-artifact", "discovery-contract", "pending amendment repair"} {
		if !strings.Contains(v.Wait, text) {
			t.Fatalf("missing %s: %s", text, v.Wait)
		}
	}
	assemblyDiscovery(t, k, "discovery-artifact", "declined", "")
	assemblyReconcile(t, k)
	v = assemblyView(t, k)
	if strings.Contains(v.Wait, "discovery-artifact") || !strings.Contains(v.Wait, "discovery-contract") {
		t.Fatalf("partial resolution: %+v", v)
	}
	notificationTransition(t, k.followUpKit, intake.AmendmentSubject("repair"), intake.AmendmentUnapplied, "amendment")
	assemblyReconcile(t, k)
	if pending, err := unresolvedWork(k.repo, k.stream); err != nil || !pending {
		t.Fatalf("unfinished assignment: %t %v", pending, err)
	}
	k.unit(t, "repair", UnitMerged)
	assemblyReconcile(t, k)
	k.runManager(t, false)
	if k.calls != 0 {
		t.Fatalf("stale assembly decisions reached model: %d", k.calls)
	}
	v = assemblyView(t, k)
	if v.Wait != "" || v.DisplayState != "assembling" {
		t.Fatalf("settled assembly: %+v", v)
	}
	if pending, err := unresolvedWork(k.repo, k.stream); err != nil || pending {
		t.Fatalf("resolved: %t %v", pending, err)
	}
	assemblyDiscovery(t, k, "discovery-artifact", "open", "")
	assemblyReconcile(t, k)
	k.runManager(t, true)
	if k.calls != 1 {
		t.Fatalf("new blocked episode: %d", k.calls)
	}
}

func TestAssemblyWaitAmendmentOnlyRecovery(t *testing.T) {
	t.Parallel()
	k := assemblyFixture(t)
	k.unit(t, "resume", UnitMerged)
	h := trace.Header{Schema: "osmia.trace.amendment", Version: trace.Version, ID: "amend", Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "fixture"}
	fixturekit.Must(t, k.repo.Append(context.Background(), trace.Amendment{Header: h, Requester: ownerActor, Role: trace.Manager, Thread: trace.Manager, Turn: "amend", Citations: []string{"spec#1"}, Change: "Repair", Reason: "Necessary", Seal: 1, SealRevision: 1, SpecHash: seal.SpecHash(fixturekit.ValidSpec)}))
	k.reopenAll(t)
	assemblyReconcile(t, k)
	k.act = func(_ context.Context, p coreadapter.PreparedTurn) error {
		if !strings.Contains(p.Prompt, "pending amendment amend") {
			return fmt.Errorf("missing amendment: %s", p.Prompt)
		}
		return nil
	}
	k.runManager(t, true)
	assemblyReconcile(t, k)
	k.runManager(t, false)
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.TransitionID, "assembly-wait-") {
			_, observed := k.s.notificationTask(context.Background(), k.repo, k.stream, entry)
			if observed.Disposition != admission.Actionable {
				t.Fatalf("outstanding: %+v", observed)
			}
		}
	}
	notificationTransition(t, k.followUpKit, intake.AmendmentSubject("amend"), intake.AmendmentUnapplied, "amendment")
	assemblyReconcile(t, k)
	if v := assemblyView(t, k); v.Wait != "" {
		t.Fatalf("withdrawn amendment: %+v", v)
	}
}

func TestAssemblyWakeRecoversEnqueueLostResponse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := assemblyFixture(t)
	k.unit(t, "resume", UnitMerged)
	assemblyDiscovery(t, k, "discovery-artifact", "open", "")
	fixturekit.Must(t, k.s.assemblyWaitPass(ctx, k.repo))
	lost := errors.New("enqueue response lost")
	d, err := events.New(k.repo, events.Options{Now: k.now, Profile: followUpProfile,
		Observe: func(ctx context.Context, stream config.WorkstreamID, e trace.OutboxEntry) (admission.Task, admission.Assessment) {
			return k.s.notificationTask(ctx, k.repo, stream, e)
		},
		Enqueue: func(ctx context.Context, r *trace.Repository, task admission.Task, req trace.TurnRequest) error {
			if err := k.s.enqueueNotification(ctx, r, task, req); err != nil {
				return err
			}
			return lost
		},
	})
	fixturekit.Must(t, err)
	if err = d.Pass(ctx); !errors.Is(err, lost) {
		t.Fatalf("enqueue interruption: %v", err)
	}
	k.reopenAll(t)
	for range 3 {
		assemblyReconcile(t, k)
	}
	k.runManager(t, true)
	assemblyReconcile(t, k)
	k.runManager(t, false)
	deliveries, err := k.repo.TaskDeliveries(k.stream)
	fixturekit.Must(t, err)
	if k.calls != 1 || len(deliveries) != 1 {
		t.Fatalf("recovered calls=%d deliveries=%+v", k.calls, deliveries)
	}
}

func TestAssemblyWakeRecognizesReopenedDiscoveryBetweenPasses(t *testing.T) {
	t.Parallel()
	k := assemblyFixture(t)
	k.unit(t, "resume", UnitMerged)
	assemblyDiscovery(t, k, "discovery-artifact", "open", "")
	assemblyReconcile(t, k)
	k.runManager(t, true)
	assemblyDiscovery(t, k, "discovery-artifact", "suggestion", "")
	assemblyDiscovery(t, k, "discovery-artifact", "open", "")
	assemblyReconcile(t, k)
	k.runManager(t, true)
	for range 2 {
		assemblyDiscovery(t, k, "discovery-artifact", "open", "")
		assemblyReconcile(t, k)
		k.runManager(t, false)
	}
	if k.calls != 2 {
		t.Fatalf("distinct blocked episodes: %d", k.calls)
	}
}

func TestCompletedUnitsShowTheirExistingWait(t *testing.T) {
	t.Parallel()
	k := assemblyFixture(t)
	k.unit(t, "resume", UnitMerged)
	state := BuildingState
	v := WorkstreamStatus{Workstream: k.stream, State: &state, DisplayState: "blocked", Wait: "Waiting on owner: supplier merge", Status: &StatusView{Note: "Units are running", Agents: []string{"Masons are building"}}}
	fixturekit.Must(t, k.s.presentAssemblyPhase(k.repo, &v))
	if v.DisplayState != "blocked" || v.Wait != "Waiting on owner: supplier merge" || v.Status.Note != v.Wait || len(v.Status.Agents) != 0 {
		t.Fatalf("current dependency wait: %+v status=%+v", v, v.Status)
	}
}
