package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestFinalReadAdmissionKeepsUnknownHistoryQuietAndDeliversCurrentWorkOnceAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"current", "completed", "candidate-changed-before-start"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			f, stream, repo, report := sweepFixture(t)
			defer func() { repo.Close() }()
			cfg := f.s.about(repo)
			finals, in, report := requestSweep(t, f, repo, stream, report)
			member := committeeAgent(1)
			profile, err := f.s.agentProfile(cfg, committeeRole, member)
			fixturekit.Must(t, err)
			th, err := repo.Thread(stream, member)
			fixturekit.Must(t, err)
			unknown := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version,
				ID: "request_missing-final-origin", Revision: 1, Project: repo.Project(), Workstream: stream,
				At: f.clock.Now(), Actor: finalReviewActor, Cause: "missing-final-origin"},
				AgentID: member, ThreadID: th.Identity.ThreadID, TurnID: delivery.FinalTurnID(99, member, 1), Profile: profile, Prompt: "Read the branch"}
			_, err = repo.EnqueueTurn(ctx, unknown)
			fixturekit.Must(t, err)
			for range 2 {
				fixturekit.Must(t, finals.Enqueue(ctx, cfg, stream, in, report, delivery.FinalCheckRun{}, member, 1))
			}
			th, err = repo.Thread(stream, member)
			fixturekit.Must(t, err)
			if len(th.Turns) != 2 {
				t.Fatalf("repeated enqueue duplicated the requested read: %+v", th)
			}
			req := th.Turns[1].Request
			if req.Task == (admission.Reference{}) || req.TurnID != delivery.FinalTurnID(in.Review, member, 1) {
				t.Fatalf("final read lost producer identity: %+v", req)
			}
			report.Reader, report.Turn, report.Outcome = member, req.TurnID, finalReviewed
			if state == "completed" {
				_, err := finals.Record(ctx, stream, report)
				fixturekit.Must(t, err)
			}
			starts := 0
			turns := fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				if p.Task != req.Task {
					t.Fatalf("unknown history reached transport: %+v", p.Task)
				}
				if state == "candidate-changed-before-start" {
					moveFeature(t, f, stream, map[string]string{"later.go": "package demo\n"})
				}
				if err := p.BeforeStart(ctx, p.Task); err != nil {
					return coreadapter.SessionResult{}, err
				}
				starts++
				_, err := (&delivery.FinalReviewer{S: f.s.delivery(), Repository: repo}).Record(ctx, stream, report)
				fixturekit.Must(t, err)
				return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "final-reader"},
					StartedAt: f.clock.Now(), FinalResponse: "Final read recorded"}, nil
			})
			for range 2 {
				fixturekit.Must(t, repo.Close())
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
				port := f.s.taskAdmission(repo)
				fixturekit.Must(t, port.Recover(ctx, stream))
				fixturekit.Must(t, port.Recover(ctx, stream))
				runner := f.s.threadRunner(cfg, repo, turns, f.clock.Now)
				_, err = runner.RunNext(ctx, stream, member, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
				var blocked *admission.Blocked
				if err != nil && !errors.As(err, &blocked) && !errors.Is(err, trace.ErrNoTurn) {
					t.Fatal(err)
				}
			}
			if state == "current" {
				fixturekit.Must(t, repo.Close())
				f.start(t)
				repo = f.repository()
				fixturekit.Must(t, f.s.taskAdmission(repo).Recover(ctx, stream))
				f.stop(t)
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
				f.engine.Mu.Lock()
				engineStarts := len(f.engine.Runs)
				f.engine.Mu.Unlock()
				if engineStarts != 0 {
					t.Fatalf("service restart started another session: %d", engineStarts)
				}
			}
			th, err = repo.Thread(stream, member)
			fixturekit.Must(t, err)
			if len(th.Turns) != 2 {
				t.Fatalf("recovery duplicated a final read: %+v", th)
			}
			legacy, read := th.Turns[0], th.Turns[1]
			if len(th.Turns) != 2 || th.Active != "" || legacy.Admission == nil ||
				legacy.Admission.Assessment.Disposition != admission.Unknown || legacy.Response != nil ||
				!legacy.CompletedAt.IsZero() || len(legacy.Attempts) != 0 {
				t.Fatalf("unknown origin consumed a retry or blocked later work: %+v", th)
			}
			wantStarts, wantReports := 0, 1
			if state == "current" {
				wantStarts = 1
				if read.Response == nil || len(read.Attempts) != 1 {
					t.Fatalf("current read did not complete once: %+v", read)
				}
			} else if read.Response != nil || read.Status() != admission.SuppressedOutcome {
				t.Fatalf("obsolete final read acquired a response: %+v", read)
			}
			if state == "candidate-changed-before-start" {
				wantReports = 0
				if len(read.Attempts) != 1 || read.Attempts[0].Admission == nil || read.Attempts[0].FailureClass != "" {
					t.Fatalf("final-start suppression consumed an infrastructure retry: %+v", read)
				}
			} else if state == "completed" && len(read.Attempts) != 0 {
				t.Fatalf("recorded report consumed an attempt: %+v", read)
			}
			docs, err := trace.Read[trace.Document](repo, stream)
			fixturekit.Must(t, err)
			reports := 0
			for _, doc := range docs {
				if doc.ID == finalReportDocument {
					reports++
				}
			}
			deliveries, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			if starts != wantStarts || reports != wantReports || len(deliveries) != 1 ||
				deliveries[0].Reference != req.Task || len(deliveries[0].Requests()) != 1 || read.Request.Task != req.Task {
				t.Fatalf("final read duplicated starts/effects/delivery: starts=%d reports=%d deliveries=%+v read=%+v",
					starts, reports, deliveries, read)
			}
		})
	}
}

func TestFinalReadRejectsUnrequestedAndStaleInputBeforeEnqueue(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"unrequested", "stale-pins", "changed-candidate"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			f, stream, repo, report := sweepFixture(t)
			finals, in, report := requestSweep(t, f, repo, stream, report)
			switch state {
			case "unrequested":
				in.Review++
			case "stale-pins":
				report.Charter++
			case "changed-candidate":
				moveFeature(t, f, stream, map[string]string{"later.go": "package demo\n"})
			}
			err := finals.Enqueue(ctx, f.s.about(repo), stream, in, report, delivery.FinalCheckRun{}, committeeAgent(1), 1)
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete {
				t.Fatalf("invalid final input authorized enqueue: %v", err)
			}
			th, err := repo.Thread(stream, committeeAgent(1))
			fixturekit.Must(t, err)
			deliveries, err := repo.TaskDeliveries(stream)
			fixturekit.Must(t, err)
			if len(th.Turns) != 0 || len(deliveries) != 0 {
				t.Fatalf("invalid final input reserved or enqueued work: thread=%+v deliveries=%+v", th, deliveries)
			}
		})
	}
}
