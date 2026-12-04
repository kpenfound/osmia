package service

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestUnknownMasonContinuationDoesNotBlockAnotherAuthorizedProducer(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name, text, refusal string
		classification     string
		timedOut           bool
	}{
		{name: "claims_done", text: "The unit is complete", classification: "claims_done"},
		{name: "asked_in_prose", text: "Which option should I use?", classification: "asked_in_prose"},
		{name: "refused_report", text: "Reported", refusal: "outcome is required"},
		{name: "missing_report", text: "Incomplete work", timedOut: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			f, stream, repo := newReviewFixture(t, "continuation-progress")
			defer func() { repo.Close() }()
			cfg := f.s.about(repo)
			th, err := repo.Thread(stream, masonAgent("resume"))
			fixturekit.Must(t, err)
			template := th.Turns[0].Request
			intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "resume", UnitImplementing)
			legacy := template
			legacy.ID, legacy.TurnID, legacy.Task = "request_legacy-ending", "legacy-ending", admission.Reference{}
			legacy.At, legacy.Cause = f.clock.Now(), "original-assignment"
			_, err = repo.EnqueueTurn(ctx, legacy)
			fixturekit.Must(t, err)
			q, err := repo.ClaimTurn(ctx, stream, legacy.AgentID, "legacy-claim", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			h := legacy.Header
			h.Schema, h.ID, h.At = "osmia.trace.turn-response", trace.EventID(legacy.ID, "response"), f.clock.Now()
			response := trace.TurnResponse{
				Header: h, AgentID: legacy.AgentID, ThreadID: legacy.ThreadID, TurnID: legacy.TurnID,
				RequestID: legacy.ID, RequestRevision: legacy.Revision,
				Result: coreadapter.SessionResult{
					Session: coreadapter.BackendSession{Backend: legacy.Profile.Backend, ID: "original-session"},
					StartedAt: q.Claim.At, SessionDirectory: q.Claim.SessionDirectory,
					FinalResponse: scenario.text, Refusal: scenario.refusal, TimedOut: scenario.timedOut,
					ToolCounts: map[string]int{"file_write": 1},
				},
			}
			response.Classification = trace.ClassifyMasonTurn(response.Result, "")
			if scenario.classification != "" && (response.Classification == nil || response.Classification.Class != scenario.classification) {
				t.Fatalf("unexpected original classification: %+v", response.Classification)
			}
			fixturekit.Must(t, repo.CaptureTurn(ctx, q.Claim.Token, response))
			fixturekit.Must(t, repo.CompleteTurn(ctx, stream, legacy.AgentID, legacy.TurnID, q.Claim.Token, f.clock.Now()))
			original, err := repo.Thread(stream, legacy.AgentID)
			fixturekit.Must(t, err)
			if cfg.Mason.MaxCleanTurns <= 1 {
				t.Fatal("continuation must be below the existing clean-turn bound")
			}

			intakefixture.MoveUnitNow(t, f.clock.Now(), foremanActor, repo, stream, "dedupe", UnitImplementing)
			valid := template
			valid.Unit, valid.AgentID, valid.ThreadID = "dedupe", masonAgent("dedupe"), masonAgent("dedupe")
			valid.TurnID, valid.Task = execution.MasonTurnID("dedupe"), admission.Reference{}
			valid.ID, valid.At = "request_"+valid.TurnID, f.clock.Now()
			h = valid.Header
			h.Schema, h.ID = "osmia.trace.agent", valid.AgentID
			fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: masonRole, ThreadID: valid.ThreadID}))
			_, _, err = execution.NewUnitWorkspaces(cfg, repo).Open(ctx, stream, valid.Unit)
			fixturekit.Must(t, err)
			root, err := f.s.enqueueExecution(ctx, repo, valid)
			fixturekit.Must(t, err)
			q, err = repo.ClaimTurn(ctx, stream, valid.AgentID, "valid-interrupted", t.TempDir(), f.clock.Now())
			fixturekit.Must(t, err)
			fixturekit.Must(t, repo.Close())
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			fixturekit.Must(t, repo.AbandonTurn(ctx, stream, valid.AgentID, valid.TurnID, f.clock.Now()))
			delivery, err := repo.TaskDelivery(root.Request.Task)
			fixturekit.Must(t, err)
			before, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			enqueues := 0
			f.s.setBoundary(func(name string) error {
				if name == "mason-turn-queued:"+string(stream)+":resume" {
					t.Error("unknown unit enqueued a continuation")
				}
				if name == "mason-turn-queued:"+string(stream)+":dedupe" {
					enqueues++
				}
				return nil
			})
			defer func() { f.s.setBoundary(nil) }()
			for range 2 {
				requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx), admission.Unknown)
				later, err := repo.Thread(stream, valid.AgentID)
				fixturekit.Must(t, err)
				if len(later.Turns) != 2 || later.Turns[1].Request.Task != root.Request.Task {
					t.Fatalf("unknown continuation blocked later authorized producer: turns=%d", len(later.Turns))
				}
				fixturekit.Must(t, repo.Close())
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
			}
			if enqueues != 1 {
				t.Fatalf("later recovery enqueues=%d, want 1", enqueues)
			}
			later, err := repo.Thread(stream, valid.AgentID)
			fixturekit.Must(t, err)
			recovery := later.Turns[1].Request
			if recovery.ID == valid.ID || recovery.Cause != later.Turns[0].Response.ID || recovery.ParentTurn != valid.TurnID {
				t.Fatalf("lost distinct recovery identity or attribution: %+v", recovery)
			}
			starts := 0
			turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				if p.Task != root.Request.Task {
					t.Fatalf("wrong task started: %+v", p.Task)
				}
				if err := p.BeforeStart(ctx, p.Task); err != nil {
					return coreadapter.SessionResult{}, err
				}
				starts++
				return coreadapter.SessionResult{
					Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "valid-recovery"},
					StartedAt: f.clock.Now(), FinalResponse: "Reported",
					Outcome: &coreadapter.Outcome{Status: "done", Report: `{"outcome":"Implemented dedupe"}`},
				}, nil
			})
			runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
			_, err = runner.RunNext(ctx, stream, valid.AgentID, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
			fixturekit.Must(t, err)
			if starts != 1 {
				t.Fatalf("later recovery starts=%d, want 1", starts)
			}
			f.s.setBoundary(nil)
			requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx), admission.Unknown)
			fixturekit.Must(t, repo.Close())
			f.start(t)
			f.stop(t)
			repo, err = trace.Open(cfg.Root, cfg.Project)
			fixturekit.Must(t, err)
			for range 2 {
				requireContinuationBlocked(t, execution.NewMasons(f.s.execution(), cfg, repo).Pass(ctx), admission.Unknown)
			}
			got, err := repo.Thread(stream, legacy.AgentID)
			fixturekit.Must(t, err)
			if !reflect.DeepEqual(got.Turns, original.Turns) {
				t.Fatalf("unknown continuation changed original requests, effects or retry history: %+v", got)
			}
			unit, err := repo.Workflow(stream, trace.UnitSubject("resume"))
			fixturekit.Must(t, err)
			if unit.Value != UnitImplementing {
				t.Fatalf("unknown continuation changed unit state: %+v", unit)
			}
			after, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			if len(after) != len(before) {
				t.Fatalf("unknown continuation reserved a delivery: %d/%d", len(before), len(after))
			}
			current, err := repo.TaskDelivery(root.Request.Task)
			fixturekit.Must(t, err)
			if !reflect.DeepEqual(current.Task, delivery.Task) || len(current.Continuations) != 1 || current.Continuations[0].ID != recovery.ID {
				t.Fatalf("reconciliation changed original authority or duplicated recovery: %+v", current)
			}
			later, err = repo.Thread(stream, valid.AgentID)
			fixturekit.Must(t, err)
			if len(later.Turns) != 2 || later.Turns[1].Response == nil || len(later.Turns[1].Attempts) != 1 {
				t.Fatalf("later progress was lost, duplicated or retried: %+v", later)
			}
			attempt := later.Turns[1].Attempts[0]
			if attempt.FailureClass != "" || attempt.Retry != nil && (attempt.Retry.Retry || attempt.Retry.Kind != "") {
				t.Fatalf("later progress consumed an infrastructure retry: %+v", attempt)
			}
			transitions, err := trace.Read[trace.Transition](repo, stream)
			fixturekit.Must(t, err)
			reports := 0
			for _, tr := range transitions {
				if tr.Subject == trace.UnitSubject("dedupe") && tr.From == UnitImplementing && tr.To == UnitChecking && tr.Cause == later.Turns[1].Response.ID {
					reports++
				}
			}
			if reports != 1 {
				t.Fatalf("later accepted report effects=%d, want 1", reports)
			}
			f.engine.Mu.Lock()
			for _, run := range f.engine.Runs {
				if run == legacy.TurnID || strings.HasPrefix(run, masonAgent("resume")+"-") || run == recovery.TurnID {
					t.Errorf("restart duplicated or invented a model start: %s", run)
				}
			}
			f.engine.Mu.Unlock()
			if scenario.classification != "" {
				id := trace.EventID(response.ID, "classification")
				receipt, err := repo.Workflow(stream, id)
				fixturekit.Must(t, err)
				if receipt.Value != "recorded" || receipt.Version != 1 {
					t.Fatalf("classification receipt lost or duplicated: %+v", receipt)
				}
				outbox, err := repo.Outbox(stream)
				fixturekit.Must(t, err)
				notices := 0
				for _, entry := range outbox {
					if entry.TransitionID == id && entry.Event.Kind == "notice" {
						notices++
					}
				}
				if notices != 1 {
					t.Fatalf("classification notices=%d, want 1", notices)
				}
			}
		})
	}
}
