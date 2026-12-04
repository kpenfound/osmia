package thread

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDispatcherWorkflowGateAppliesOnlyToIntendedTurn(t *testing.T) {
	t.Parallel()
	for _, inspectFirst := range []bool{false, true} {
		name := "apply"
		if inspectFirst {
			name = "inspect then apply"
		}
		t.Run(name, func(t *testing.T) {
			repo, _, _ := setup(t)
			ctx := context.Background()
			queue(t, repo, "stale")
			queue(t, repo, "valid")
			for _, task := range []string{"retired", "current"} {
				state := "done"
				if task == "current" {
					state = "active"
				}
				h := trace.Header{Schema: "osmia.trace.transition", Version: 1, Revision: 1, ID: "state-" + task, Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "task-transition"}
				if _, err := repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: task, To: state, Reason: "current task authority"}}); err != nil {
					t.Fatal(err)
				}
			}
			var ran, advised, relayed []string
			d := Dispatcher{
				Runner: Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Jev: unconfiguredJudge(),
					Assess: func(ctx context.Context, req trace.TurnRequest) admission.Assessment {
						if err := repo.CheckTurnAdmission(ctx, req.Workstream); err != nil {
							t.Fatalf("request %s inherited another task's gate: %v", req.TurnID, err)
						}
						return observedTask(admission.Actionable)
					},
					Advise: func(_ context.Context, req trace.TurnRequest, _ coreadapter.Scope) string {
						advised = append(advised, req.TurnID)
						return ""
					},
					Turns: fakeTurns(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
						ran = append(ran, p.Scope.Turn)
						return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "live"}}, nil
					}),
				},
				Prepare: func(_ context.Context, in TurnInput) (coreadapter.PreparedTurn, error) {
					return coreadapter.PreparedTurn{SessionDirectory: "/owned/" + in.Turn}, nil
				},
				Relay: func(_ context.Context, _ trace.Thread, q trace.QueuedTurn) error {
					relayed = append(relayed, q.Request.TurnID)
					return nil
				},
			}
			retired := trace.WithTurnAdmission(ctx, stream, "retired", "active")
			staleOp := turnOp(t, "stale")
			if inspectFirst {
				observation, err := d.Inspect(retired, staleOp)
				if err != nil || observation.State != coreadapter.EffectCompleted || observation.Result == nil || observation.Result.Outcome != admission.SuppressedOutcome {
					t.Fatalf("retired task inspection: %+v %v", observation, err)
				}
			}
			result, err := d.Apply(retired, staleOp)
			if err != nil || result.Outcome != admission.SuppressedOutcome {
				t.Fatalf("retired task dispatch: %+v %v", result, err)
			}
			th, err := repo.Thread(stream, "agent")
			if err != nil {
				t.Fatal(err)
			}
			stale, valid := th.Turns[0], th.Turns[1]
			if stale.Status() != admission.SuppressedOutcome || stale.Response != nil || len(stale.Attempts) != 0 {
				t.Fatalf("retired task settlement: %+v", stale)
			}
			if !valid.CompletedAt.IsZero() || valid.Admission != nil || valid.Claim != nil || valid.Response != nil {
				t.Fatalf("successor changed by retired task's dispatch: %+v", valid)
			}
			current := trace.WithTurnAdmission(ctx, stream, "current", "active")
			validOp := turnOp(t, "valid")
			observation, err := d.Inspect(current, validOp)
			if err != nil || observation.State != coreadapter.EffectAbsent {
				t.Fatalf("current task inspection: %+v %v", observation, err)
			}
			for range 2 {
				result, err = d.Apply(current, validOp)
				if err != nil || result.Outcome != "idle" {
					t.Fatalf("current task dispatch: %+v %v", result, err)
				}
			}
			th, err = repo.Thread(stream, "agent")
			if err != nil {
				t.Fatal(err)
			}
			valid = th.Turns[1]
			if valid.Response == nil || valid.CompletedAt.IsZero() || len(valid.Attempts) != 1 || th.Active != "" {
				t.Fatalf("current task settlement: %+v", th)
			}
			if !reflect.DeepEqual(ran, []string{"valid"}) || !reflect.DeepEqual(advised, []string{"valid"}) {
				t.Fatalf("ran %v, advised %v", ran, advised)
			}
			for _, turn := range relayed {
				if turn != "valid" {
					t.Fatalf("suppressed task was relayed: %v", relayed)
				}
			}
		})
	}
}
