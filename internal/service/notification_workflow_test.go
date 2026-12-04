package service

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestNotificationDecisionsRetireWithTheirWorkflow(t *testing.T) {
	for _, scenario := range []struct{ subject, state, feature, next string }{
		{climb.InnerSubject, climb.InnerHeldBroken, BuildingState, AssembledState},
		{climb.InnerSubject, climb.InnerHeldNoisy, BuildingState, AssembledState},
		{intake.DraftSubject, intake.DraftExhausted, HandedState, SketchedState},
		{intake.ShedSubject, "concluded-1", InShedState, BuildingState},
		{intake.ShedSubject, "failed-1", InShedState, BuildingState},
		{intake.SealSubject, "failed-1", InShedState, RatifiedState},
		{intake.AmendmentSubject("1"), intake.AmendmentPresented, BuildingState, DeliveredState},
		{delivery.FinalReviewSubject, "failed-1", AssembledState, BuildingState},
	} {
		t.Run(scenario.subject+"/"+scenario.state, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			k := newFollowUpKit(t)
			s := notificationService(k)
			_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
			fixturekit.Must(t, err)
			notificationTransition(t, k, trace.FeatureSubject, scenario.feature, trace.ProgressKind)
			notificationTransition(t, k, scenario.subject, scenario.state, trace.NoticeKind)
			if scenario.subject == delivery.FinalReviewSubject {
				content, err := json.Marshal(delivery.FinalReport{Review: 1, Outcome: "failed", Failure: "review could not complete"})
				fixturekit.Must(t, err)
				h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: delivery.FinalReportDocument, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: serviceActor, Cause: "final-read"}
				fixturekit.Must(t, k.repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: delivery.FinalReportPath, Content: string(content)}}))
			}
			d := notificationDeliverer(t, s, k.repo, k.repo)
			fixturekit.Must(t, d.Pass(ctx))
			manager, err := k.repo.ManagerThread(k.stream)
			fixturekit.Must(t, err)
			if len(manager.Turns) != 1 || manager.Turns[0].Request.Task == (admission.Reference{}) {
				t.Fatalf("current decision has no durable delivery: %+v", manager.Turns)
			}
			notificationTransition(t, k, trace.FeatureSubject, scenario.next, trace.ProgressKind)
			k.reopen(t)
			s.projects[0].repository = k.repo
			model := watchModel()
			advice := 0
			runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo), Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string {
				advice++
				return ""
			}}
			_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
			var blocked *admission.Blocked
			if !errors.Is(err, trace.ErrNoTurn) && !errors.As(err, &blocked) {
				t.Fatal(err)
			}
			manager, err = k.repo.ManagerThread(k.stream)
			fixturekit.Must(t, err)
			q := manager.Turns[0]
			if len(model.Calls()) != 0 || advice != 0 || q.Admission == nil || q.Admission.Assessment.Disposition != admission.Obsolete || q.Response != nil || len(q.Attempts) != 0 {
				t.Fatalf("retired decision ran: calls=%d advice=%d turn=%+v", len(model.Calls()), advice, q)
			}
		})
	}
}

func TestSkippedDebateAdmitsItsPresentationTask(t *testing.T) {
	for _, subject := range []string{trace.FeatureSubject, intake.OwnerSubject} {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			k := newFollowUpKit(t)
			s := notificationService(k)
			_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
			fixturekit.Must(t, err)
			if subject == intake.OwnerSubject {
				notificationTransition(t, k, trace.FeatureSubject, InShedState, trace.ProgressKind)
			}
			state, err := k.repo.Workflow(k.stream, subject)
			fixturekit.Must(t, err)
			to := InShedState
			if subject == intake.OwnerSubject {
				to = intake.SkippedValue
			}
			h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "skip-presentation", Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: intake.ShedActor, Cause: intake.SkipTransition}
			_, err = k.repo.Transact(ctx, trace.Transaction{ExpectedVersion: state.Version, Transition: trace.Transition{Header: h, Subject: subject, From: state.Value, To: to, Reason: "present the packet after skipped debate"}, Events: []trace.Event{trace.Notice(h.ID, "packet", "Present the ratification packet")}})
			fixturekit.Must(t, err)
			d := notificationDeliverer(t, s, k.repo, k.repo)
			for range 3 {
				fixturekit.Must(t, d.Pass(ctx))
			}
			model := watchModel()
			runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
			_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
			fixturekit.Must(t, err)
			fixturekit.Must(t, d.Pass(ctx))
			manager, err := k.repo.ManagerThread(k.stream)
			fixturekit.Must(t, err)
			if len(model.Calls()) != 1 || len(manager.Turns) != 1 || manager.Turns[0].Request.Task == (admission.Reference{}) {
				t.Fatalf("presentation delivery: calls=%d turns=%+v", len(model.Calls()), manager.Turns)
			}
		})
	}
}

func TestUnclassifiedFailureObservationsStayQuiet(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	s := notificationService(k)
	ctx := context.Background()
	_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	notificationTransition(t, k, "memory-watch", "failed", trace.NoticeKind)
	notificationTransition(t, k, "unclassified-observation", "failed", trace.NoticeKind)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	for range 3 {
		fixturekit.Must(t, d.Pass(ctx))
	}
	model := watchModel()
	runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	manager, readErr := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, readErr)
	if !errors.Is(err, trace.ErrNoTurn) || len(model.Calls()) != 0 || len(manager.Turns) != 0 {
		t.Fatalf("observation without a supported decision created work: err=%v calls=%d turns=%+v", err, len(model.Calls()), manager.Turns)
	}
}

func TestMetricDecisionRetiresWhenCalibrationResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	s := notificationService(k)
	_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	notificationTransition(t, k, climb.InnerSubject, climb.InnerHeldBroken, trace.NoticeKind)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	fixturekit.Must(t, d.Pass(ctx))
	manager, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 {
		t.Fatalf("held metric has no decision: %+v", manager.Turns)
	}
	notificationTransition(t, k, climb.InnerSubject, climb.InnerCalibrating, trace.ProgressKind)
	k.reopen(t)
	s.projects[0].repository = k.repo
	model := watchModel()
	runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	var blocked *admission.Blocked
	if !errors.Is(err, trace.ErrNoTurn) && !errors.As(err, &blocked) {
		t.Fatal(err)
	}
	if len(model.Calls()) != 0 {
		t.Fatalf("resumed calibration invoked %d models", len(model.Calls()))
	}
}

func TestUnregisteredKindNotifiesManagerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	k.stream = "w_00000000000000000000000000000032"
	fixturekit.Must(t, k.repo.CreateWorkstreamKind(ctx, k.stream, "", "unavailable-kind", k.at, ownerActor))
	s := notificationService(k)
	_, err := k.repo.EnsureManager(ctx, k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	for range 3 {
		fixturekit.Must(t, intake.KindUnrecognisedPass(ctx, k.repo))
		fixturekit.Must(t, d.Pass(ctx))
	}
	model := watchModel()
	runner := thread.Runner{Store: k.repo, Now: k.now, Turns: model, Assess: s.assessTurn(k.repo)}
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	fixturekit.Must(t, err)
	k.reopen(t)
	s.projects[0].repository = k.repo
	d = notificationDeliverer(t, s, k.repo, k.repo)
	fixturekit.Must(t, d.Pass(ctx))
	manager, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 || len(model.Calls()) != 1 || manager.Turns[0].Request.Task == (admission.Reference{}) {
		t.Fatalf("unsupported kind delivery: calls=%d turns=%+v", len(model.Calls()), manager.Turns)
	}
}
