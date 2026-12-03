package recordspans

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/telemetry"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const attemptSpan = "osmia.turn.attempt"

var (
	mainProfile   = coreadapter.Profile{Name: "default", Backend: "fake", Model: "main-model"}
	backupProfile = coreadapter.Profile{Name: "backup", Backend: "other", Model: "backup-model"}
)

type step func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error)

type fakeAgent struct {
	t     *testing.T
	steps []step
	ran   int
}

func (f *fakeAgent) Run(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	if f.ran == len(f.steps) {
		f.t.Errorf("attempt %d was not expected", f.ran+1)
		return coreadapter.SessionResult{}, errors.New("unexpected attempt")
	}
	f.ran++
	result, err := f.steps[f.ran-1](ctx, p)
	result.StartedAt, result.Duration = attemptStart(f.ran), time.Duration(f.ran)*time.Second
	return result, err
}

func (f *fakeAgent) CheckResume(context.Context, coreadapter.Profile, coreadapter.Profile, coreadapter.BackendSession) error {
	return nil
}

func attemptStart(number int) time.Time { return minute(100 + number) }

func session(p coreadapter.PreparedTurn) coreadapter.BackendSession {
	return coreadapter.BackendSession{Backend: p.Profile.Backend, ID: "session"}
}

func succeeds(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return coreadapter.SessionResult{Session: session(p), FinalResponse: "done", Usage: coreadapter.Usage{Turns: 1, CostUSD: 2, CostKnown: true}}, nil
}

func crashes(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return coreadapter.SessionResult{Session: session(p), FinalResponse: "partial", ExitCode: 1, Usage: coreadapter.Usage{Turns: 1, CostUSD: .25, CostKnown: true}}, nil
}

func timesOut(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return coreadapter.SessionResult{TimedOut: true}, context.DeadlineExceeded
}

func isLimited(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return coreadapter.SessionResult{Session: session(p), FinalResponse: "partial", Limit: &coreadapter.ProviderLimit{Status: "blocked"}}, nil
}

func isUnsupported(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return coreadapter.SessionResult{}, coreadapter.ErrUnsupported
}

func isCancelled(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	return coreadapter.SessionResult{}, errors.Join(coreadapter.ErrNotStarted, context.Canceled)
}

func isCancelledAtALimit(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	_, err := isCancelled(ctx, p)
	return coreadapter.SessionResult{Limit: &coreadapter.ProviderLimit{Status: "blocked"}}, err
}

func rejectsResume(_ context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	if p.Resume == nil {
		return coreadapter.SessionResult{}, errors.New("a replay was run where a resume was expected")
	}
	return coreadapter.SessionResult{}, coreadapter.ErrResumeUnavailable
}

func (h *harness) enqueue(role, id, unit string) trace.TurnRequest {
	h.t.Helper()
	ctx := context.Background()
	threadID := h.agent(role)
	req := trace.TurnRequest{Header: header("turn-request", "request_"+id, minute(1), service, unit), AgentID: role, ThreadID: threadID, TurnID: id, Profile: mainProfile, Prompt: "prompt " + id}
	if _, err := h.repo.EnqueueTurn(ctx, req); err != nil {
		h.t.Fatal(err)
	}
	return req
}

func (h *harness) run(ctx context.Context, role, id string, steps ...step) (trace.QueuedTurn, error) {
	h.t.Helper()
	agent := &fakeAgent{t: h.t, steps: steps}
	at := minute(2)
	now := func() time.Time { at = at.Add(time.Second); return at }
	runner := thread.Runner{Jev: fixturekit.UnconfiguredJudge(now), Store: h.repo, Turns: agent, Now: now, MaxRetries: 1, Fallbacks: map[string]coreadapter.Profile{"default": backupProfile}}
	q, err := runner.RunNext(ctx, stream, role, coreadapter.PreparedTurn{SessionDirectory: "/owned/" + id})
	if agent.ran != len(steps) {
		h.t.Fatalf("%d attempts ran, want %d: %v", agent.ran, len(steps), err)
	}
	return q, err
}

func (h *harness) attempted(steps ...step) (trace.QueuedTurn, error) {
	h.t.Helper()
	h.enqueue("mason", "turn", "u1")
	return h.run(context.Background(), "mason", "turn", steps...)
}

type attemptWant struct {
	number                  int
	profile                 coreadapter.Profile
	cause, superseded, cost string
}

func checkAttempts(t *testing.T, spans tracetest.SpanStubs, wants ...attemptWant) {
	t.Helper()
	got := named(spans, attemptSpan)
	if len(got) != len(wants) {
		t.Fatalf("%d attempt spans, want %d: %v", len(got), len(wants), got)
	}
	record := trace.EventID("request_turn", "response")
	for i, w := range wants {
		s := got[i]
		attrs := map[string]string{}
		for _, kv := range s.Attributes {
			attrs[string(kv.Key)] = kv.Value.String()
		}
		want := map[string]string{
			"osmia.role": "mason", "gen_ai.agent.id": "mason", "osmia.project.id": string(project), "osmia.workstream.id": string(stream), "osmia.unit.id": "u1",
			"osmia.backend": w.profile.Backend, "osmia.model": w.profile.Model, "osmia.profile": w.profile.Name, "osmia.record.id": record,
			"osmia.outcome": "failed", "osmia.cause": w.cause, "osmia.cost_known": strconv.FormatBool(w.cost != ""),
			"osmia.attempt": strconv.Itoa(w.number), "osmia.superseded_by": w.superseded,
		}
		if w.cost != "" {
			want["osmia.cost_usd"] = w.cost
		}
		if !reflect.DeepEqual(attrs, want) {
			t.Errorf("attempt span %d attributes:\n got %v\nwant %v", i, attrs, want)
		}
		if start := attemptStart(w.number); !s.StartTime.Equal(start) || !s.EndTime.Equal(start.Add(time.Duration(w.number)*time.Second)) {
			t.Errorf("attempt span %d covers %s..%s", i, s.StartTime, s.EndTime)
		}
		if s.Status.Code != codes.Error || s.Status.Description != "" {
			t.Errorf("attempt span %d status %+v", i, s.Status)
		}
		if s.SpanContext.TraceID() != telemetry.WorkstreamTrace(stream) || s.Parent.SpanID() != telemetry.WorkstreamRoot(stream) {
			t.Errorf("attempt span %d is not a child of the workstream's root: %s", i, describe(s))
		}
		if id := telemetry.WorkstreamSpan(stream, "turn-attempt", record, "1", strconv.Itoa(w.number)); s.SpanContext.SpanID() != id {
			t.Errorf("attempt span %d has ID %s, want %s", i, s.SpanContext.SpanID(), id)
		}
	}
}

func oneTurn(t *testing.T, spans tracetest.SpanStubs, outcome string) tracetest.SpanStub {
	t.Helper()
	turns := named(spans, "invoke_agent mason")
	if len(turns) != 1 || str(turns[0], "osmia.outcome") != outcome {
		t.Fatalf("turn spans, want one that is %s: %v", outcome, turns)
	}
	return turns[0]
}

func TestRetriedFailuresOfARunTurnAreOneSpanEach(t *testing.T) {
	crash := func(number int, superseded string) attemptWant {
		return attemptWant{number: number, profile: mainProfile, cause: "infrastructure", superseded: superseded, cost: "0.25"}
	}
	for _, c := range []struct {
		name    string
		steps   []step
		outcome string
		want    []attemptWant
	}{
		{"one attempt", []step{succeeds}, TurnCompleted, nil},
		{"one failed attempt", []step{isUnsupported}, TurnFailed, nil},
		{"one cancelled attempt", []step{isCancelled}, TurnCancelled, nil},
		{"retry succeeds", []step{crashes, succeeds}, TurnCompleted, []attemptWant{crash(1, "retry")}},
		{"fallback succeeds", []step{crashes, crashes, succeeds}, TurnCompleted, []attemptWant{crash(1, "retry"), crash(2, "fallback")}},
		{"usage limit falls back", []step{isLimited, succeeds}, TurnCompleted, []attemptWant{{number: 1, profile: mainProfile, cause: "infrastructure", superseded: "fallback"}}},
		{"every attempt fails", []step{timesOut, crashes, crashes, timesOut}, TurnFailed, []attemptWant{
			{number: 1, profile: mainProfile, cause: "timeout", superseded: "retry"},
			crash(2, "fallback"),
			{number: 3, profile: backupProfile, cause: "infrastructure", superseded: "retry", cost: "0.25"},
		}},
		{"cancelled after a retry", []step{crashes, isCancelled}, TurnCancelled, []attemptWant{crash(1, "retry")}},
		{"cancelled attempt superseded", []step{isCancelledAtALimit, succeeds}, TurnCompleted, nil},
		{"cancelled attempt superseded after a retry", []step{crashes, isCancelledAtALimit, succeeds}, TurnCompleted, []attemptWant{crash(1, "retry")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			q, _ := h.attempted(c.steps...)
			if len(q.Attempts) != len(c.steps) || q.Response == nil {
				t.Fatalf("turn %+v", q)
			}
			spans := h.spans()
			checkAttempts(t, spans, c.want...)
			turn := oneTurn(t, spans, c.outcome)
			seen := map[string]bool{turn.SpanContext.SpanID().String(): true}
			for _, s := range named(spans, attemptSpan) {
				if id := s.SpanContext.SpanID().String(); seen[id] {
					t.Errorf("span ID %s is used twice", id)
				} else {
					seen[id] = true
				}
				if _, ok := value(s, "gen_ai.operation.name"); ok || strings.HasPrefix(s.Name, "invoke_agent") {
					t.Errorf("an attempt span reads as a turn: %s", describe(s))
				}
			}
		})
	}
}

func TestARejectedResumeIsNotARetriedFailure(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []step
		want  []int
	}{
		{"replay succeeds", []step{rejectsResume, succeeds}, nil},
		{"replay is retried", []step{rejectsResume, crashes, succeeds}, []int{2}},
		{"failure before the rejection", []step{crashes, rejectsResume, succeeds}, []int{1}},
		{"failures before and after the rejection", []step{crashes, rejectsResume, crashes, crashes, succeeds}, []int{1, 3, 4}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.enqueue("mason", "first", "u1")
			if _, err := h.run(context.Background(), "mason", "first", succeeds); err != nil {
				t.Fatal(err)
			}
			if _, err := h.attempted(c.steps...); err != nil {
				t.Fatal(err)
			}
			var got []int
			for _, s := range named(h.spans(), attemptSpan) {
				n, _ := value(s, telemetry.KeyAttempt)
				got = append(got, int(n.AsInt64()))
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("attempts %v have a span, want %v", got, c.want)
			}
		})
	}
}

func TestATurnStoppedAfterARetrySendsTheRetriedFailure(t *testing.T) {
	h := newHarness(t)
	h.enqueue("mason", "turn", "u1")
	ctx, stop := thread.Stoppable(context.Background())
	_, _ = h.run(ctx, "mason", "turn", crashes, func(run context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		stop(&thread.Stop{TurnStop: trace.TurnStop{Cause: trace.TurnStopHardPause, Scope: "workstream", Source: "owner", Reason: "Travelling"}})
		<-run.Done()
		return coreadapter.SessionResult{Session: session(p), IsError: true, Signal: 15}, run.Err()
	})
	spans := h.spans()
	checkAttempts(t, spans, attemptWant{number: 1, profile: mainProfile, cause: "infrastructure", superseded: "retry", cost: "0.25"})
	oneTurn(t, spans, TurnCancelled)
}

func TestATurnEndedAfterARestartSendsItsRetriedFailureOnce(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		end     func(*harness) error
		outcome string
	}{
		{"abandoned", func(h *harness) error { return h.repo.AbandonTurn(ctx, stream, "mason", "turn", minute(200)) }, TurnCancelled},
		{"cancelled", func(h *harness) error {
			_, err := h.repo.CancelTurns(ctx, stream, minute(200), owner, "the owner abandoned it")
			return err
		}, TurnCancelled},
		{"adopted", func(h *harness) error {
			_, err := thread.Runner{Jev: fixturekit.UnconfiguredJudge(nil), Store: h.repo, Now: func() time.Time { return minute(200) }}.Adopt(ctx, stream, "mason", "turn",
				coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "fake", ID: "session"}, FinalResponse: "done", StartedAt: attemptStart(2), Duration: time.Second}, nil)
			return err
		}, TurnCompleted},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			_, err := h.attempted(crashes, func(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
				if err := h.repo.Close(); err != nil {
					t.Error(err)
				}
				return coreadapter.SessionResult{}, errors.New("the service stopped")
			})
			if err == nil {
				t.Fatal("the turn was recorded by a closed repository")
			}
			h.open()
			if sent := named(h.spans(), attemptSpan); len(sent) != 0 {
				t.Fatalf("a span was sent before the turn's response: %v", sent)
			}
			if err := c.end(h); err != nil {
				t.Fatal(err)
			}
			_ = c.end(h)
			h.restart()
			spans := h.spans()
			checkAttempts(t, spans, attemptWant{number: 1, profile: mainProfile, cause: "infrastructure", superseded: "retry", cost: "0.25"})
			oneTurn(t, spans, c.outcome)
		})
	}
}

func TestAttemptSpansAreDerivedFromTheRecordedTurn(t *testing.T) {
	h := newHarness(t)
	var finished trace.CommitDetail
	h.repo.ObserveSpans(func(d trace.CommitDetail) {
		if len(d.Turns) > 0 {
			finished = d
		}
	})
	if _, err := h.attempted(crashes, crashes, succeeds); err != nil {
		t.Fatal(err)
	}
	if len(finished.Turns) != 1 || len(finished.Turns[0].Attempts) != 3 {
		t.Fatalf("commit detail %+v", finished)
	}
	observe := func(change func(*trace.FinishedTurn)) tracetest.SpanStubs {
		t.Helper()
		h.exporter.Reset()
		d, turn := finished, finished.Turns[0]
		turn.Attempts = append([]trace.TurnAttempt(nil), turn.Attempts...)
		if change != nil {
			change(&turn)
		}
		d.Turns = []trace.FinishedTurn{turn}
		Recorder{Sink: h.sink}.Observe(d)
		return h.spans()
	}
	first, again := observe(nil), observe(nil)
	if len(named(first, attemptSpan)) != 2 || !reflect.DeepEqual(first, again) {
		t.Fatalf("the same turn gives other spans:\n%v\n%v", first, again)
	}
	without := observe(func(turn *trace.FinishedTurn) { turn.Attempts = nil })
	if len(without) != 1 || !reflect.DeepEqual(without[0], oneTurn(t, first, TurnCompleted)) {
		t.Fatalf("the turn span differs from the one sent without attempts:\n%v\n%v", without, first)
	}
	behavioural := named(observe(func(turn *trace.FinishedTurn) { turn.Attempts[0].FailureClass = coreadapter.Behavioural }), attemptSpan)
	if got := str(behavioural[0], "osmia.cause"); got != "behavioural" {
		t.Errorf("cause %q, want behavioural", got)
	}
	others := named(observe(func(turn *trace.FinishedTurn) { turn.Response.ID = "another-response" }), attemptSpan)
	for i, s := range named(first, attemptSpan) {
		if s.SpanContext.SpanID() == others[i].SpanContext.SpanID() {
			t.Errorf("attempt %d of two turns has one span ID", i+1)
		}
	}
}

func TestATurnRecordedWithoutAttemptsSendsNoAttemptSpan(t *testing.T) {
	h := newHarness(t)
	h.turn("t1", minute(1), minute(2), func(_ *trace.TurnRequest, r *trace.TurnResponse) {
		r.Failure, r.FailureClass, r.Result.IsError = "it broke", coreadapter.Infrastructure, true
	})
	spans := h.spans()
	checkAttempts(t, spans)
	oneTurn(t, spans, TurnFailed)
}

func TestAManagerAttemptSpanReportsTheManagerRole(t *testing.T) {
	h := newHarness(t)
	h.enqueue(trace.Manager, "turn", "")
	if _, err := h.run(context.Background(), trace.Manager, "turn", crashes, succeeds); err != nil {
		t.Fatal(err)
	}
	got := named(h.spans(), attemptSpan)
	if len(got) != 1 || str(got[0], "osmia.role") != trace.ManagerDisplay || str(got[0], "gen_ai.agent.id") != trace.ManagerDisplay {
		t.Fatalf("manager attempt spans %v", got)
	}
	if _, ok := value(got[0], "osmia.unit.id"); ok {
		t.Errorf("a turn of no unit carries one: %s", describe(got[0]))
	}
}
