package service

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestSharedDraftWorkExplainsUnapprovedMembersRegardlessOfAge(t *testing.T) {
	f := newCrossRepoStall(t)
	seedFeature(t, f.repo, fixturekit.Stream, SketchedState, fixturekit.DemoStart)
	seedFeature(t, f.other, fixturekit.Quiet, SketchedState, fixturekit.DemoStart)
	h := trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, ID: intake.ArchitectAgent, Revision: 1, Project: f.manager.Project(), Workstream: f.g.Members[0], At: fixturekit.DemoStart, Actor: stallActor, Cause: "project-spec"}
	fixturekit.Must(t, f.manager.CreateThread(context.Background(), trace.Agent{Header: h, Role: intake.ArchitectRole, ThreadID: "shared-architect"}))
	h.Schema, h.ID = "osmia.trace.turn-request", "shared-draft"
	_, err := f.manager.EnqueueTurn(context.Background(), trace.TurnRequest{Header: h, AgentID: intake.ArchitectAgent, ThreadID: "shared-architect", TurnID: "shared-draft", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Draft the shared contract"})
	fixturekit.Must(t, err)
	f.clock.QuietFor(24 * time.Hour)
	if got := streamStalls(f.confirm(t), fixturekit.Stream); len(got) != 0 {
		t.Fatalf("shared queued task aged into a member stall: %+v", got)
	}
}

func TestReadyUnitWaitsForItsWorkstreamCapacity(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	f.sealWorkstream(t, "# Spec\n", `{"version":2,"units":[{"id":"u1","title":"Active","task":"Build","footprint":["active.go"],"acceptance":["Works"],"criteria":["spec#1"]},{"id":"u2","title":"Ready","task":"Build","footprint":["ready.go"],"acceptance":["Works"],"criteria":["spec#1"]}]}`)
	f.transition(t, "ready", trace.UnitSubject("u2"), "", UnitReady, "u2", stallSeeder, fixturekit.DemoStart)
	w := f.watch("45m")
	w.cfg.Project.Capacity.PerWorkstream = 1
	f.clock.QuietFor(3 * time.Hour)
	f.confirm(t, w)
	if got := f.exitsOf(fixturekit.Stream, trace.UnitSubject("u2")); len(got) != 0 {
		t.Fatalf("workstream capacity wait became a stall: %+v", got)
	}
	if got := f.exitsOf(fixturekit.Stream, trace.UnitSubject(stallUnit)); len(got) != 1 {
		t.Fatalf("unexplained active unit: %+v", got)
	}
}

func TestPendingOwnerManagerWorkExplainsQuietRegardlessOfAge(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	manager, err := f.repo.EnsureManager(context.Background(), fixturekit.Stream, fixturekit.DemoStart, stallActor)
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "owner-request", Revision: 1, Project: f.repo.Project(), Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: ownerActor, Cause: "owner-message"}
	_, err = f.repo.EnqueueTurn(context.Background(), trace.TurnRequest{Header: h, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "owner-request", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Please continue this work"})
	fixturekit.Must(t, err)
	f.clock.QuietFor(24 * time.Hour)
	if got := f.confirm(t, f.watch("45m")); len(got) != 0 {
		t.Fatalf("pending authorized owner work became a stall: %+v", got)
	}
}

func TestOwnerProgressAtTheSameTimestampInvalidatesConfirmation(t *testing.T) {
	t.Parallel()
	f := newStallFixture(t, "", nil)
	write := func(revision int) {
		h := f.stallDocument("spec", revision)
		h.Actor = ownerActor
		fixturekit.Must(t, f.repo.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: "spec.md", Content: "Owner intent"}}))
	}
	write(1)
	f.clock.QuietFor(2 * time.Hour)
	w := f.watch("45m")
	if got := f.pass(t, w); len(got) != 0 {
		t.Fatalf("first scan: %+v", got)
	}
	write(2)
	if got := f.pass(t, w); len(got) != 0 {
		t.Fatalf("owner revision retained confirmation: %+v", got)
	}
	if got := f.pass(t, w); len(got) != 2 {
		t.Fatalf("matching owner evidence: %+v", got)
	}
}
