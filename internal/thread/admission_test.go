package thread

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

func observedTask(state admission.Disposition) admission.Assessment {
	return admission.Assessment{Disposition: state, Complete: true, Explanation: string(state), Evidence: []admission.Evidence{{Ref: "task", Version: "1"}}}
}

func TestAdmissionSuppressesQueuedWorkAndRunsSuccessor(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "stale")
	queue(t, repo, "current")
	var ran, relayed []string
	advice := 0
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Jev: unconfiguredJudge(),
		Assess: func(_ context.Context, req trace.TurnRequest) admission.Assessment {
			if req.TurnID == "stale" {
				return observedTask(admission.Obsolete)
			}
			return observedTask(admission.Actionable)
		},
		Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" },
		Turns: fakeTurns(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			ran = append(ran, p.Scope.Turn)
			return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "live"}}, nil
		}),
	}
	d := Dispatcher{Runner: runner, Prepare: func(context.Context, TurnInput) (coreadapter.PreparedTurn, error) {
		return coreadapter.PreparedTurn{SessionDirectory: "/owned/session"}, nil
	}, Relay: func(_ context.Context, _ trace.Thread, q trace.QueuedTurn) error {
		relayed = append(relayed, q.Request.TurnID)
		return nil
	}}
	for _, turn := range []string{"current", "stale"} {
		op, err := TurnOperation(project, "dispatch-"+turn, TurnInput{Workstream: stream, Agent: "agent", Turn: turn})
		if err != nil {
			t.Fatal(err)
		}
		result, err := d.Apply(context.Background(), op)
		if err != nil {
			t.Fatal(err)
		}
		if turn == "stale" && result.Outcome != "suppressed" {
			t.Fatalf("suppression: %+v", result)
		}
	}
	th, err := repo.Thread(stream, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if th.Turns[0].Response != nil || th.Turns[0].Status() != "suppressed" || len(th.Turns[0].Attempts) != 0 || th.Active != "" {
		t.Fatalf("stale work settled as a response: %+v", th)
	}
	if !reflect.DeepEqual(ran, []string{"current"}) || !reflect.DeepEqual(relayed, []string{"current"}) || advice != 1 {
		t.Fatalf("ran %v, relayed %v, advice %d", ran, relayed, advice)
	}
}

func TestAdmissionRefreshesAfterPlacementAndReleasesSlot(t *testing.T) {
	for _, disposition := range []admission.Disposition{admission.Obsolete, admission.Unknown, admission.Pending} {
		t.Run(string(disposition), func(t *testing.T) {
			repo, _, _ := setup(t)
			queue(t, repo, "work")
			state, calls, released := admission.Actionable, 0, 0
			runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Jev: unconfiguredJudge(),
				Assess: func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) },
				Place: func(context.Context, trace.Thread, trace.QueuedTurn) (Placed, error) {
					state = disposition
					return Placed{Release: func() { released++ }}, nil
				},
				Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
					calls++
					return coreadapter.SessionResult{}, nil
				}),
			}
			q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || q.Response != nil || len(q.Attempts) != 0 || released != 1 || calls != 0 {
				t.Fatalf("post-placement admission: %+v, error %v, released %d, calls %d", q, err, released, calls)
			}
			th, err := repo.Thread(stream, "agent")
			if err != nil || th.Active != "" || th.Turns[0].Admission == nil {
				t.Fatalf("durable disposition: %+v %v", th, err)
			}
			if (disposition == admission.Obsolete) != !q.CompletedAt.IsZero() {
				t.Fatalf("completion: %+v", q)
			}
		})
	}
}

func TestAdmissionDeferralPreservesRetryBudgetAcrossRestart(t *testing.T) {
	repo, root, projectConfig := setup(t)
	queue(t, repo, "work")
	at := timestamp.Add(time.Second)
	state, calls := admission.Actionable, 0
	assess := func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) }
	turns := fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		calls++
		state = admission.Unknown
		return coreadapter.SessionResult{IsError: true, ErrorSubtype: "startup"}, errors.New("engine unavailable")
	})
	runner := Runner{Store: repo, Now: func() time.Time { return at }, Assess: assess, Turns: turns, MaxRetries: 1, Jev: unconfiguredJudge()}
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || calls != 1 || len(q.Attempts) != 1 || q.Response != nil {
		t.Fatalf("deferred retry: %+v %v calls %d", q, err, calls)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := trace.Open(root, projectConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	at = at.Add(2 * time.Minute)
	state = admission.Actionable
	runner.Store = reopened
	runner.Turns = fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		calls++
		return coreadapter.SessionResult{IsError: true, ErrorSubtype: "startup"}, errors.New("engine unavailable")
	})
	q, err = runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	if err == nil || calls != 2 || len(q.Attempts) != 2 || q.Response == nil || q.Status() != "failed" {
		t.Fatalf("remaining bounded attempt: %+v %v calls %d", q, err, calls)
	}
}

func TestAdmissionFinalStartDeferralConsumesNoInfrastructureRetry(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "work")
	at := timestamp.Add(time.Second)
	state, invocations := admission.Actionable, 0
	runner := Runner{Store: repo, Now: func() time.Time { return at }, MaxRetries: 0, Jev: unconfiguredJudge(),
		Assess: func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) },
	}
	runner.Turns = fakeTurns(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		state = admission.Unknown
		return coreadapter.SessionResult{}, p.BeforeStart(ctx, p.Task)
	})
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || q.Response != nil || len(q.Attempts) != 1 || q.Attempts[0].Admission == nil || q.Attempts[0].FailureClass != "" {
		t.Fatalf("unstarted attempt: %+v %v", q, err)
	}
	at = at.Add(2 * time.Minute)
	state = admission.Actionable
	runner.Turns = fakeTurns(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		if err := p.BeforeStart(ctx, p.Task); err != nil {
			return coreadapter.SessionResult{}, err
		}
		invocations++
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "started"}}, nil
	})
	q, err = runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	if err != nil || invocations != 1 || q.Status() != "idle" || len(q.Attempts) != 2 {
		t.Fatalf("eligible attempt: %+v %v calls %d", q, err, invocations)
	}
}

func TestAdmissionUnknownDoesNotBlockLaterValidTurn(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "unknown")
	queue(t, repo, "valid")
	calls := 0
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Jev: unconfiguredJudge(),
		Assess: func(_ context.Context, req trace.TurnRequest) admission.Assessment {
			if req.TurnID == "unknown" {
				return observedTask(admission.Unknown)
			}
			return observedTask(admission.Actionable)
		},
		Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			calls++
			return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "started"}}, nil
		}),
	}
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	if err != nil || q.Request.TurnID != "valid" || calls != 1 {
		t.Fatalf("successor: %+v %v calls %d", q, err, calls)
	}
	th, err := repo.Thread(stream, "agent")
	if err != nil || th.Turns[0].Admission == nil || !th.Turns[0].CompletedAt.IsZero() {
		t.Fatalf("recoverable observation: %+v %v", th, err)
	}
}

func TestAdmissionRechecksBeforeFallback(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "work")
	state, calls := admission.Actionable, 0
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, MaxRetries: 0, Jev: unconfiguredJudge(),
		Fallbacks: map[string]coreadapter.Profile{"default": {Name: "fallback", Backend: "other"}},
		Assess:    func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) },
		Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			calls++
			state = admission.Obsolete
			return coreadapter.SessionResult{IsError: true, ErrorSubtype: "startup"}, errors.New("engine unavailable")
		}),
	}
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || calls != 1 || len(q.Attempts) != 1 || q.Response != nil || q.Status() != "suppressed" {
		t.Fatalf("stale fallback: %+v %v calls %d", q, err, calls)
	}
}

func TestWorkflowGateRefreshesAfterPlacement(t *testing.T) {
	repo, _, _ := setup(t)
	ctx := context.Background()
	h := trace.Header{Schema: "osmia.trace.transition", Version: 1, Revision: 1, ID: "task-start", Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "owner-input"}
	_, err := repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: "task", To: "active", Reason: "authorized task"}})
	if err != nil {
		t.Fatal(err)
	}
	queue(t, repo, "work")
	calls := 0
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Jev: unconfiguredJudge(),
		Place: func(context.Context, trace.Thread, trace.QueuedTurn) (Placed, error) {
			h.ID = "task-ended"
			_, err := repo.Transact(ctx, trace.Transaction{ExpectedVersion: 1, Transition: trace.Transition{Header: h, Subject: "task", From: "active", To: "done", Reason: "task completed"}})
			return Placed{}, err
		},
		Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			calls++
			return coreadapter.SessionResult{}, nil
		}),
	}
	q, err := runner.RunNext(trace.WithTurnAdmission(ctx, stream, "task", "active"), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || q.Status() != "suppressed" || q.Response != nil || calls != 0 {
		t.Fatalf("retired workflow: %+v %v calls %d", q, err, calls)
	}
}

type admissionLease struct{ released *int }

func (l admissionLease) Release(context.Context) error { *l.released++; return nil }

func TestUnknownAdmissionReleasesPreparedResourcesBeforeAdvice(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "work")
	released, advice := 0, 0
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) },
		Assess: func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(admission.Unknown) },
		Advise: func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" },
		Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			t.Fatal("unknown authority started a model")
			return coreadapter.SessionResult{}, nil
		}),
	}
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session", Cleanup: []coreadapter.Lease{admissionLease{&released}}, WorkspaceLease: &coreadapter.WorkspaceLease{Lease: admissionLease{&released}}})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || released != 2 || advice != 0 || q.Response != nil {
		t.Fatalf("unknown admission: %+v %v released %d advice %d", q, err, released, advice)
	}
}

func TestRejectedResumeRechecksAdmissionBeforeReplay(t *testing.T) {
	repo, _, _ := setup(t)
	backend := &sessions{next: "saved"}
	enqueueWith(t, repo, "first", "base")
	run(t, runnerOn(repo, backend), "first")
	enqueueWith(t, repo, "next", "base")
	state, calls := admission.Actionable, 0
	runner := Runner{Store: repo, Jev: unconfiguredJudge(), Now: func() time.Time { return timestamp.Add(time.Second) },
		Assess: func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) },
		Turns: resumableTurns{check: func(context.Context, coreadapter.Profile, coreadapter.Profile, coreadapter.BackendSession) error {
			return nil
		},
			run: fakeTurns(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				calls++
				if p.Resume == nil {
					t.Fatal("expected saved session resume")
				}
				state = admission.Obsolete
				return coreadapter.SessionResult{}, coreadapter.ErrResumeUnavailable
			})},
	}
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/next"})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || calls != 1 || q.Response != nil || q.Status() != admission.SuppressedOutcome {
		t.Fatalf("obsolete replay: %+v %v calls %d", q, err, calls)
	}
}

func TestDurableTaskReferenceRequiresAnObserver(t *testing.T) {
	repo, _, _ := setup(t)
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: 1, Revision: 1, ID: "request", Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "service", ID: "workflow"}, Cause: "task-transition"},
		AgentID: "agent", ThreadID: "thread", TurnID: "work", Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, Prompt: "Work"}
	task := admission.Task{Family: "unit", Key: "implementation", Target: admission.Target{Project: string(project), Workstream: string(stream), Kind: "unit", ID: "unit"}, Cause: "task-transition", Decision: "report", Evidence: []admission.Evidence{{Ref: "assignment", Version: "1"}}}
	delivery, err := repo.ReserveTaskDelivery(context.Background(), task, admission.Assessment{Disposition: admission.Actionable, Complete: true, Evidence: task.Evidence}, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.EnqueueTurn(context.Background(), delivery.Request); err != nil {
		t.Fatal(err)
	}
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		t.Fatal("missing observer authorized a model")
		return coreadapter.SessionResult{}, nil
	})}
	q, err := runner.RunNext(context.Background(), stream, "agent", coreadapter.PreparedTurn{SessionDirectory: "/owned/session"})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown || q.Response != nil || len(q.Attempts) != 0 || !q.CompletedAt.IsZero() {
		t.Fatalf("unobserved delivery: %+v %v", q, err)
	}
}

func TestAdmissionDuringPreparationKeepsSuccessorResourcesSeparate(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "stale")
	queue(t, repo, "valid")
	stale := false
	var ran []string
	runner := Runner{Store: repo, Now: func() time.Time { return timestamp.Add(time.Second) }, Jev: unconfiguredJudge(),
		Assess: func(_ context.Context, req trace.TurnRequest) admission.Assessment {
			if req.TurnID == "stale" && stale {
				return observedTask(admission.Obsolete)
			}
			return observedTask(admission.Actionable)
		},
		Turns: fakeTurns(func(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			ran = append(ran, p.Scope.Turn)
			if p.Scope.Turn != "valid" || p.SessionDirectory != "/owned/valid" {
				t.Errorf("resources prepared for another task: %+v", p)
			}
			return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "live"}}, nil
		}),
	}
	d := Dispatcher{Runner: runner, Prepare: func(_ context.Context, in TurnInput) (coreadapter.PreparedTurn, error) {
		if in.Turn == "stale" {
			stale = true
		}
		return coreadapter.PreparedTurn{SessionDirectory: "/owned/" + in.Turn}, nil
	}}
	for _, turn := range []string{"stale", "valid"} {
		op, err := TurnOperation(project, "dispatch-"+turn, TurnInput{Workstream: stream, Agent: "agent", Turn: turn})
		if err != nil {
			t.Fatal(err)
		}
		result, err := d.Apply(context.Background(), op)
		if err != nil {
			t.Fatal(err)
		}
		if turn == "stale" && (result.Outcome != admission.SuppressedOutcome || len(ran) != 0) {
			t.Fatalf("obsolete preparation ran successor: %+v calls %v", result, ran)
		}
	}
	if !reflect.DeepEqual(ran, []string{"valid"}) {
		t.Fatalf("valid task executions: %v", ran)
	}
}

func TestDispatcherReobservesDeferredWorkWhenDue(t *testing.T) {
	repo, _, _ := setup(t)
	queue(t, repo, "work")
	at := timestamp.Add(time.Second)
	state, calls := admission.Unknown, 0
	d := Dispatcher{Runner: Runner{Store: repo, Jev: unconfiguredJudge(), Now: func() time.Time { return at },
		Assess: func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) },
		Turns: fakeTurns(func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
			calls++
			return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "live"}}, nil
		}),
	}, Prepare: func(context.Context, TurnInput) (coreadapter.PreparedTurn, error) {
		return coreadapter.PreparedTurn{SessionDirectory: "/owned/work"}, nil
	}}
	op := turnOp(t, "work")
	var blocked *admission.Blocked
	if _, err := d.Apply(context.Background(), op); !errors.As(err, &blocked) || calls != 0 {
		t.Fatalf("unknown authority: calls %d error %v", calls, err)
	}
	at = at.Add(2 * time.Minute)
	state = admission.Actionable
	observation, err := d.Inspect(context.Background(), op)
	if err != nil || observation.State != coreadapter.EffectAbsent {
		t.Fatalf("recovered authority: %+v %v", observation, err)
	}
	result, err := d.Apply(context.Background(), op)
	if err != nil || calls != 1 || result.Outcome != "idle" {
		t.Fatalf("deferred work did not execute: %+v %v calls %d", result, err, calls)
	}
}
