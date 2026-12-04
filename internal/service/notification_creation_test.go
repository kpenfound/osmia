package service

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestQueuedCreationRefusalSettlesWhenRegistrationProgresses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	s := notificationService(k)
	s.cfg = &config.Config{Root: k.root, Project: k.project, ActiveProjects: []string{string(k.project.ID)}}
	creation := config.ProjectID("p_00000000000000000000000000000032")
	intent, err := json.Marshal(intake.DesignStartIntent{Creation: creation, NewProject: &api.NewProject{Repo: "gadget"}})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: intake.DesignStartIntentDocument, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: serviceActor, Cause: "owner-start"}
	fixturekit.Must(t, k.repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: "tools/design-start.json", Content: string(intent)}}))
	h.Schema, h.ID = "osmia.trace.transition", "design-project-refused-1"
	_, err = k.repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: intake.DesignCreationRefusalSubject, To: "refused-1", Reason: "repository name is occupied"}})
	fixturekit.Must(t, err)
	manager, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	h.Schema, h.ID, h.Cause = "osmia.trace.turn-request", "creation-request", h.ID
	h.Actor = intake.ServiceActor
	req := trace.TurnRequest{Header: h, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: "design-project-refused-1", Profile: coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, Prompt: "Explain refused creation"}
	fixturekit.Must(t, s.enqueueCreationRefusal(ctx, k.repo, req))
	req.ID = "legacy-creation-request"
	_, err = k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	fixturekit.Must(t, s.writePending(PendingProject{Version: 1, Project: config.Project{ID: creation, Clone: filepath.Join(t.TempDir(), "new-clone")}}))
	model := watchModel()
	runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	var blocked *admission.Blocked
	if !errors.Is(err, trace.ErrNoTurn) && !errors.As(err, &blocked) {
		t.Fatal(err)
	}
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 2 || len(model.Calls()) != 0 {
		t.Fatalf("resolved creation started a model: %+v calls=%d", manager.Turns, len(model.Calls()))
	}
	for _, q := range manager.Turns {
		if q.Admission == nil || q.Admission.Assessment.Disposition != admission.Obsolete || q.Response != nil || len(q.Attempts) != 0 {
			t.Fatalf("creation refusal did not settle without an attempt: %+v", q)
		}
	}
}

func TestOwnerInputRetainsAuthorityAcrossNotificationNames(t *testing.T) {
	for _, name := range []string{"change-c1-impact", "design-project-refused-1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			s := notificationService(k)
			ctx := context.Background()
			manager, err := k.repo.EnsureManager(ctx, k.stream, k.at, ownerActor)
			fixturekit.Must(t, err)
			req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "owner-input", Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "owner-message"}, AgentID: trace.Manager, ThreadID: manager.Identity.ThreadID, TurnID: name, Profile: coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, Prompt: "Please resolve this"}
			_, err = k.repo.EnqueueTurn(ctx, req)
			fixturekit.Must(t, err)
			model := watchModel()
			runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
			_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "owner")})
			fixturekit.Must(t, err)
			if len(model.Calls()) != 1 {
				t.Fatalf("owner input was treated as a notification: %d calls", len(model.Calls()))
			}
		})
	}
}
