package thread

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDeferredDeliveryRetainsCompletedHistoryAcrossRestart(t *testing.T) {
	for _, mode := range []string{"resume then replay", "replay then resume", "rejected resume then resume"} {
		t.Run(mode, func(t *testing.T) {
			repo, root, cfg := setup(t)
			ctx := context.Background()
			at := timestamp.Add(time.Second)
			task := admission.Task{Family: "history-test", Key: "work", Target: admission.Target{Project: string(project), Workstream: string(stream), Kind: "unit", ID: "unit"}, Cause: "accepted-work", Decision: "implement", Evidence: observedTask(admission.Actionable).Evidence}
			req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: 1, Revision: 1, ID: "request_work", Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "owner", ID: "local"}, Cause: task.Cause}, AgentID: "agent", ThreadID: "thread", TurnID: "work", Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, SystemPrompt: "work baseline", Prompt: "work"}
			delivery, err := repo.ReserveTaskDelivery(ctx, task, observedTask(admission.Actionable), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = repo.EnqueueTurn(ctx, delivery.Request); err != nil {
				t.Fatal(err)
			}
			state := admission.Actionable
			runner := Runner{Store: repo, Jev: unconfiguredJudge(), Now: func() time.Time { return at }, MaxRetries: 0,
				Assess: func(_ context.Context, req trace.TurnRequest) admission.Assessment {
					if req.Task == delivery.Reference {
						return observedTask(state)
					}
					return observedTask(admission.Actionable)
				},
				Turns: fakeTurns(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					state = admission.Unknown
					return coreadapter.SessionResult{}, p.BeforeStart(ctx, p.Task)
				}),
			}
			prepared := func(turn string) coreadapter.PreparedTurn {
				return coreadapter.PreparedTurn{Scope: coreadapter.Scope{Turn: turn}, SessionDirectory: "/owned/" + turn}
			}
			deferred, err := runner.RunNext(ctx, stream, "agent", prepared(delivery.Request.TurnID))
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || deferred.Response != nil || len(deferred.Attempts) != 1 || deferred.Attempts[0].Admission == nil {
				t.Fatalf("unstarted delivery: %+v %v", deferred, err)
			}
			effects := map[string]int{}
			sessions := map[string][]string{}
			reject := mode == "rejected resume then resume"
			runner.Turns = resumableTurns{
				check: func(context.Context, coreadapter.Profile, coreadapter.Profile, coreadapter.BackendSession) error {
					if mode == "replay then resume" && effects["work"] == 0 || mode == "resume then replay" && effects["work"] == 1 {
						return coreadapter.ErrResumeUnavailable
					}
					return nil
				},
				run: func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					turn := p.Scope.Turn
					if turn == delivery.Request.TurnID {
						turn = "work"
					}
					if err := p.BeforeStart(ctx, p.Task); err != nil {
						return coreadapter.SessionResult{}, err
					}
					if turn == "work" && reject && p.Resume != nil {
						reject = false
						return coreadapter.SessionResult{}, coreadapter.ErrResumeUnavailable
					}
					id := "session-" + turn
					var history []string
					if p.Resume != nil {
						id = p.Resume.ID
						history = append(history, sessions[id]...)
					} else {
						var replay replayContext
						if err := json.Unmarshal([]byte(p.History), &replay); err != nil {
							t.Fatal(err)
						}
						for _, exchange := range replay.Exchanges {
							history = append(history, exchange.FinalResponse)
						}
					}
					var want []string
					switch turn {
					case "work":
						want = []string{"effect-later"}
					case "next":
						want = []string{"effect-later", "effect-work"}
					}
					if !reflect.DeepEqual(history, want) {
						t.Fatalf("%s sees completed owned effects %v, want %v; resume %v history %s", turn, history, want, p.Resume, p.History)
					}
					if p.Resume != nil {
						baseline := "later baseline"
						if id == "session-work" {
							baseline = "work baseline"
						}
						if p.SystemPrompt != baseline {
							t.Fatalf("baseline %q, want %q", p.SystemPrompt, baseline)
						}
					}
					effects[turn]++
					response := "effect-" + turn
					sessions[id] = append(history, response)
					return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: id}, FinalResponse: response, Records: 1, ToolCounts: map[string]int{"file_write": 1}}, nil
				},
			}
			enqueueWith(t, repo, "later", "later baseline")
			later, err := runner.RunNext(ctx, stream, "agent", prepared("later"))
			if err != nil || later.Response == nil {
				t.Fatalf("later valid work: %+v %v", later, err)
			}
			reopen := func() {
				t.Helper()
				if err := repo.Close(); err != nil {
					t.Fatal(err)
				}
				var err error
				repo, err = trace.Open(root, cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { repo.Close() })
				runner.Store = repo
			}
			reopen()
			at = at.Add(2 * time.Minute)
			state = admission.Actionable
			work, err := runner.RunNext(ctx, stream, "agent", prepared(delivery.Request.TurnID))
			if err != nil || work.Response == nil || work.CompletedAt.IsZero() || work.Request.Task != delivery.Reference || work.Sequence != deferred.Sequence || work.Claim.Token == deferred.Claim.Token {
				t.Fatalf("original delivery completion: %+v %v", work, err)
			}
			if !reflect.DeepEqual(work.Attempts[0], deferred.Attempts[0]) || work.Attempts[1].SourceSequence != later.Sequence {
				t.Fatalf("attempt provenance: %+v", work.Attempts)
			}
			reopen()
			th, err := repo.Thread(stream, "agent")
			if err != nil || th.Active != "" || th.Status != "idle" || th.Session != work.Response.Result.Session || th.Turns[0].Response.Result.ToolCounts["file_write"] != 1 || th.Turns[1].Response.Result.ToolCounts["file_write"] != 1 {
				t.Fatalf("reopened state and captured effects: %+v %v", th, err)
			}
			wantBaseline := *work.Attempts[len(work.Attempts)-1].SystemPrompt
			for i := range th.Turns {
				for j := range th.Turns[i].Attempts {
					th.Turns[i].Attempts[j].SystemPrompt = nil
				}
			}
			baseline, ok := sessionBaseline(th, 0, work.Response.Result.Session, func(_ string, opening trace.QueuedTurn) (string, bool) {
				return opening.Request.SystemPrompt, true
			})
			if !ok || baseline != wantBaseline {
				t.Fatalf("opening-session ancestry: %q %v, want %q", baseline, ok, wantBaseline)
			}
			bounded, from, omitted, err := Replay(th, 0, ReplayLimits{MaxTurns: 1})
			if err != nil || from != work.Sequence || omitted != 1 {
				t.Fatalf("bounded history: %s from %d omitted %d error %v", bounded, from, omitted, err)
			}
			var last replayContext
			if err := json.Unmarshal([]byte(bounded), &last); err != nil || len(last.Exchanges) != 1 || last.Exchanges[0].FinalResponse != "effect-work" {
				t.Fatalf("bounded history discarded newest effects: %s %v", bounded, err)
			}
			enqueueWith(t, repo, "next", "next baseline")
			next, err := runner.RunNext(ctx, stream, "agent", prepared("next"))
			if err != nil || next.Response == nil || next.Attempts[0].SourceSequence != work.Sequence {
				t.Fatalf("continuation source: %+v %v", next, err)
			}
			if _, err := runner.RunNext(ctx, stream, "agent", prepared(delivery.Request.TurnID)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(effects, map[string]int{"later": 1, "work": 1, "next": 1}) {
				t.Fatalf("duplicated or lost owned effects: %v", effects)
			}
			responses, err := trace.Read[trace.TurnResponse](repo, stream)
			if err != nil || len(responses) != 3 {
				t.Fatalf("owned responses: %d %v", len(responses), err)
			}
		})
	}
}
