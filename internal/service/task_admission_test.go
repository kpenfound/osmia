package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestUnknownTurnAdmissionSurvivesServiceRecovery(t *testing.T) {
	ctx := context.Background()
	opts, cfg, repo := activityFixture(t)
	at := fixturekit.DemoStart
	stream := fixturekit.Stream
	if err := repo.CreateWorkstream(ctx, stream, at, ownerActor); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.EnsureManager(ctx, stream, at, ownerActor); err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.NamedProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: 1, Revision: 1, ID: "request_unknown", Project: repo.Project(), Workstream: stream, At: at, Actor: ownerActor, Cause: "owner-message"},
		AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "unknown", Profile: profile, Prompt: "Work"}
	if _, err := repo.EnqueueTurn(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimTurn(ctx, stream, trace.Manager, "claim", "/owned/session", at); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SettleTurnAdmission(ctx, stream, trace.Manager, "unknown", "claim", admission.Assessment{Disposition: admission.Unknown, Explanation: "task authority unavailable"}, at); err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := trace.Open(cfg.Root, cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	th, err := reopened.Thread(stream, trace.Manager)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{options: opts}
	if err := s.recoverThread(ctx, cfg, reopened, stream, th); err != nil {
		t.Fatal(err)
	}
	th, err = reopened.Thread(stream, trace.Manager)
	if err != nil || th.Active != "" || len(th.Turns) != 1 || th.Turns[0].Response != nil || th.Turns[0].Admission == nil || th.Turns[0].Status() != admission.DeferredOutcome {
		t.Fatalf("observation deferral became interrupted work: %+v %v", th, err)
	}
}

func TestTaskAdmissionObservesAuthorityBeforeReservationAndEnqueue(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	root, err := config.ResolveRoot(filepath.Join(t.TempDir(), "root"), "")
	if err != nil {
		t.Fatal(err)
	}
	project := config.Project{ID: "p_00000000000000000000000000000001", Clone: filepath.Join(t.TempDir(), "target")}
	if err := os.MkdirAll(project.Clone, 0700); err != nil {
		t.Fatal(err)
	}
	repo, err := trace.Create(ctx, root, project, at, trace.Actor{Kind: "owner", ID: "local"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { repo.Close() }()
	stream := config.WorkstreamID("w_00000000000000000000000000000001")
	actor := trace.Actor{Kind: "service", ID: "controller"}
	if err := repo.CreateWorkstream(ctx, stream, at, actor); err != nil {
		t.Fatal(err)
	}
	h := trace.Header{Schema: "osmia.trace.agent", Version: 1, Revision: 1, ID: "worker", Project: project.ID, Workstream: stream, At: at, Actor: actor, Cause: "owner-request"}
	if err := repo.CreateThread(ctx, trace.Agent{Header: h, Role: "mason", ThreadID: "worker"}); err != nil {
		t.Fatal(err)
	}
	setState := func(id, from, to string, version uint64) {
		t.Helper()
		h := h
		h.Schema, h.ID = "osmia.trace.transition", id
		_, err := repo.Transact(ctx, trace.Transaction{ExpectedVersion: version, Transition: trace.Transition{Header: h, Subject: "task", From: from, To: to, Reason: "workflow authority"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	task := admission.Task{Family: "unit", Key: "unit/implement", Target: admission.Target{Project: string(project.ID), Workstream: string(stream), Kind: "unit", ID: "unit"}, Cause: "task-started", Decision: "report", Evidence: []admission.Evidence{{Ref: "workflow/task", Version: "1"}}}
	readFailure := false
	resolve := func(context.Context, admission.Task) admission.Assessment {
		if readFailure {
			return admission.Assessment{Disposition: admission.Unknown, Explanation: "workflow read failed"}
		}
		state, err := repo.Workflow(stream, "task")
		if err != nil {
			return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
		}
		switch state.Value {
		case "outstanding":
			return admission.Assessment{Disposition: admission.Actionable, Complete: true, Explanation: "implementation outstanding", Evidence: []admission.Evidence{{Ref: "workflow/task", Version: fmt.Sprint(state.Version)}}}
		case "done":
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "report already recorded"}
		default:
			return admission.Assessment{Disposition: admission.Unknown, Explanation: "task authority is absent"}
		}
	}
	port := TaskAdmission{Store: repo, Resolve: resolve, Now: func() time.Time { return at }}
	h.Schema, h.ID = "osmia.trace.turn-request", "request"
	req := trace.TurnRequest{Header: h, AgentID: "worker", ThreadID: "worker", TurnID: "work", Profile: coreadapter.Profile{Name: "fake", Backend: "fake", Model: "test"}, Prompt: "Implement"}
	if _, err := port.Reserve(ctx, task, req); err == nil {
		t.Fatal("missing task authority authorized delivery")
	}
	setState("task-started", "", "outstanding", 0)
	delivery, err := port.Reserve(ctx, task, req)
	if err != nil {
		t.Fatal(err)
	}
	readFailure = true
	if _, err := port.Enqueue(ctx, delivery.Reference); err == nil {
		t.Fatal("read failure authorized enqueue")
	}
	thread, err := repo.Thread(stream, "worker")
	if err != nil || len(thread.Turns) != 0 {
		t.Fatalf("unknown authority queue: %+v %v", thread, err)
	}
	reservations, err := repo.TaskDeliveries(stream)
	if err != nil || len(reservations) != 1 || reservations[0].Assessment.Disposition != admission.Unknown || !reservations[0].Assessment.NextObservation.After(at) {
		t.Fatalf("durable unknown observation: %+v %v", reservations, err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	repo, err = trace.Open(root, project)
	if err != nil {
		t.Fatal(err)
	}
	port.Store = repo
	readFailure = false
	if _, err := port.Enqueue(trace.WithTurnAdmission(ctx, stream, "task", "approved"), delivery.Reference); !errors.Is(err, trace.ErrConflict) {
		t.Fatalf("delivery bypassed workflow gate: %v", err)
	}
	if err := port.Recover(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if err := port.Recover(ctx, stream); err != nil {
		t.Fatal(err)
	}
	thread, err = repo.Thread(stream, "worker")
	if err != nil || len(thread.Turns) != 1 || thread.Turns[0].Request.Task != delivery.Reference {
		t.Fatalf("enqueue recovery: %+v %v", thread, err)
	}
	setState("task-done", "outstanding", "done", 1)
	if err := port.Refresh(ctx, delivery.Reference); err == nil {
		t.Fatal("completed task authorized a model attempt")
	}
	var blocked *admission.Blocked
	if err := port.Refresh(ctx, delivery.Reference); !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
		t.Fatalf("obsolete task: %v", err)
	}
}

func TestAcceptedOwnerRequestUsesWorkflowAdmissionGate(t *testing.T) {
	req := trace.TurnRequest{Header: trace.Header{ID: "owner-input", Cause: "owner-message", Revision: 1, Actor: trace.Actor{Kind: "owner", ID: "local"}}}
	if got := acceptedTurnAssessment(req); got.Disposition != admission.Actionable || !got.Complete {
		t.Fatalf("explicit owner request: %+v", got)
	}
	req.Cause = ""
	if got := acceptedTurnAssessment(req).Normalize(time.Now()); got.Disposition != admission.Unknown {
		t.Fatalf("absent evidence: %+v", got)
	}
}
