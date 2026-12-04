package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	kindreg "github.com/kpenfound/osmia/internal/kinds"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestClimbAdmissionRequiresRecordedCompatibleApprovalAndJournalAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, role := range []string{masonRole, reviewerRole} {
		for _, tc := range []struct {
			name        string
			approval    int
			journal     int
			epoch       int
			calibration bool
			disposition admission.Disposition
		}{
			{"in-place amendment", 1, 1, 1, false, admission.Actionable},
			{"unavailable approval spec", 99, 2, 1, false, admission.Unknown},
			{"unavailable journal spec", 2, 99, 1, false, admission.Unknown},
			{"superseded approval calibration", 1, 2, 1, true, admission.Obsolete},
			{"superseded journal calibration", 2, 1, 1, true, admission.Obsolete},
			{"superseded approval epoch", 2, 2, 2, false, admission.Obsolete},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				f, source, repo := newReviewFixture(t, "climb-task-history")
				defer func() { repo.Close() }()
				ctx := context.Background()
				cfg := f.s.about(repo)
				sealed, _, found, err := seal.Latest(repo, source)
				fixturekit.Must(t, err)
				if !found {
					t.Fatal("the workstream has no seal")
				}
				stream := climbStream
				fixturekit.Must(t, repo.CreateWorkstreamKind(ctx, stream, "", kindreg.HillClimb, f.clock.Now(), ownerActor))
				header := func(id string, revision int, by trace.Actor) trace.Header {
					return trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision,
						Project: repo.Project(), Workstream: stream, At: f.clock.Now(), Actor: by, Cause: "recorded-climb"}
				}
				record := func(id, path string, revision int, value any, by trace.Actor) {
					t.Helper()
					content, err := json.Marshal(value)
					fixturekit.Must(t, err)
					fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: header(id, revision, by), Path: path, Content: string(content)}}))
				}
				current := strings.Replace(climbBuildingSpec, "Make the parser faster on the corpus.", "Reduce parser work.", 1)
				if tc.calibration {
					current = strings.Replace(current, `"testdata/corpus"]`, `"testdata/corpus", "testdata/extra"]`, 1)
				}
				for _, spec := range []trace.Document{
					{Header: header(climb.SpecDocument, 1, foremanActor), Path: climb.SpecPath, Content: climbBuildingSpec},
					{Header: header(climb.SpecDocument, 2, foremanActor), Path: climb.SpecPath, Content: current},
				} {
					fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{spec}))
				}
				sealed.Seal++
				sealed.Kind = kindreg.HillClimb
				sealed.Revision.Spec, sealed.Revision.Plan = 2, 0
				sealed.SpecHash = seal.SpecHash(current)
				record(seal.DocumentID, seal.Path, 1, sealed, foremanActor)
				record(trace.ClimbApprovalID, trace.ClimbApprovalPath, 1,
					climb.ApprovalRecord{Commit: "parent", SpecRevision: tc.approval, Epoch: 1, ApprovedBy: "owner"}, ownerActor)
				unit := climb.AttemptUnit(1)
				agent, turn, phase := execution.ClimbMasonAgent, "climb-mason-1-1", climb.PhaseStarted
				if role == reviewerRole {
					agent, turn, phase = reviewerAgent(unit), reviewerAgent(unit)+"-review-1", climb.PhaseMeasured
				}
				journal := climb.Journal{Number: 1, Unit: unit, Parent: "parent", Candidate: "candidate",
					SpecRevision: tc.journal, Epoch: tc.epoch, Phase: phase}
				if role == reviewerRole {
					journal.Decision = &climb.Decision{Keep: true}
				}
				record(trace.ClimbJournalID(1), trace.ClimbJournalPath(1), 1, journal, foremanActor)
				for subject, state := range map[string]string{trace.FeatureSubject: BuildingState, climb.InnerSubject: climb.InnerClimbing, trace.ClimbAttemptSubject(1): string(phase)} {
					h := header("state-"+subject, 1, foremanActor)
					h.Schema = "osmia.trace.transition"
					_, err := repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: subject, To: state, Reason: "approved attempt"}})
					fixturekit.Must(t, err)
				}
				h := header(agent, 1, foremanActor)
				h.Schema, h.Unit = "osmia.trace.agent", unit
				fixturekit.Must(t, repo.CreateThread(ctx, trace.Agent{Header: h, Role: role, ThreadID: agent}))
				profile, _, err := f.s.roleExecution(cfg, role)
				fixturekit.Must(t, err)
				h = header("request_"+turn, 1, foremanActor)
				h.Schema, h.Unit = "osmia.trace.turn-request", unit
				req := trace.TurnRequest{Header: h, AgentID: agent, ThreadID: agent, TurnID: turn, Profile: profile, Prompt: "Perform the approved attempt"}
				fixturekit.Must(t, repo.Close())
				repo, err = trace.Open(cfg.Root, cfg.Project)
				fixturekit.Must(t, err)
				task := admission.Task{Family: execution.TaskFamily, Key: turn, Target: admission.Target{Project: string(repo.Project()),
					Workstream: string(stream), Unit: unit, Kind: UnitImplementing, ID: agent}, Cause: req.Cause, Decision: UnitImplementing}
				if role == reviewerRole {
					task.Target.Kind, task.Decision = UnitReviewing, UnitReviewing
				}
				observed := f.s.execution().ObserveTask(ctx, repo, task)
				if observed.Disposition != tc.disposition {
					t.Fatalf("approval=%d journal=%d epoch=%d: %+v", tc.approval, tc.journal, tc.epoch, observed)
				}
				accepted, err := f.s.enqueueExecution(ctx, repo, req)
				if tc.disposition == admission.Actionable {
					fixturekit.Must(t, err)
					if accepted.Request.Task == (admission.Reference{}) || accepted.Request.TurnID != turn {
						t.Fatalf("compatible approval lost task identity: %+v", accepted)
					}
					return
				}
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != tc.disposition {
					t.Fatalf("invalid approval or journal authorized enqueue: %v", err)
				}
				th, err := repo.Thread(stream, agent)
				fixturekit.Must(t, err)
				if len(th.Turns) != 0 {
					t.Fatalf("invalid authority consumed an attempt: %+v", th)
				}
				_, err = repo.EnsureManager(ctx, stream, f.clock.Now(), ownerActor)
				fixturekit.Must(t, err)
				owner := req
				owner.Header = header("request_later-owner", 1, ownerActor)
				owner.Schema, owner.Cause = "osmia.trace.turn-request", "owner-message"
				owner.AgentID, owner.ThreadID, owner.TurnID = trace.Manager, trace.Manager, "later-owner"
				next, err := f.s.enqueueOwnerTask(ctx, repo, owner)
				fixturekit.Must(t, err)
				starts := 0
				runner := f.s.threadRunner(cfg, repo, fixturekit.TurnsFunc(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					if p.Task != next.Request.Task {
						return coreadapter.SessionResult{}, fmt.Errorf("invalid climb task reached transport: %+v", p.Task)
					}
					if err := p.BeforeStart(ctx, p.Task); err != nil {
						return coreadapter.SessionResult{}, err
					}
					starts++
					return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "authorized-owner"},
						StartedAt: f.clock.Now(), FinalResponse: "Answered"}, nil
				}), f.clock.Now)
				q, err := runner.RunNext(ctx, stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: t.TempDir()})
				fixturekit.Must(t, err)
				if starts != 1 || q.Response == nil {
					t.Fatalf("later authorized work did not execute once: starts=%d response=%+v", starts, q.Response)
				}
			})
		}
	}
}
