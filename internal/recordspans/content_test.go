package recordspans

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/trace"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const marker = "MARKER-7f3a9c"

func TestNoContentReachesAnySpan(t *testing.T) {
	h := newHarness(t)
	h.feature("t1", "handed", minute(1), owner, "reason "+marker)
	h.feature("t2", "sketched", minute(10), owner, "reason "+marker+" title "+marker)
	h.unit("u1-1", "u1", "ready", minute(11), service, "reason "+marker)
	h.unit("u1-2", "u1", "implementing", minute(12), mason, "reason "+marker)
	h.unit("u1-3", "u1", "checking", minute(20), mason, "reason "+marker)
	h.unit("u1-4", "u1", "implementing", minute(21), checks, "reason "+marker)
	h.turn("t1", minute(2), minute(3), func(req *trace.TurnRequest, r *trace.TurnResponse) {
		req.Prompt, req.SystemPrompt, req.History = "prompt "+marker, "system "+marker, "history "+marker
		r.Result.FinalResponse = "reply " + marker
		r.Result.Outcome = &coreadapter.Outcome{Status: "waiting", Report: "question " + marker}
		r.Advice = "advice " + marker
	})
	h.turn("t2", minute(30), minute(31), func(req *trace.TurnRequest, r *trace.TurnResponse) {
		req.Prompt = "prompt " + marker
		r.Failure, r.Result.IsError, r.Result.ErrorSubtype = "failure "+marker, true, "subtype "+marker
	})
	h.turn("t3", minute(40), minute(41), func(req *trace.TurnRequest, r *trace.TurnResponse) {
		r.Result.Cancelled, r.Result.Session = true, coreadapter.BackendSession{}
		r.Result.FinalResponse = ""
		r.Stop = &trace.TurnStop{Cause: trace.TurnStopHardPause, Scope: "all", Source: "owner", Reason: "pause " + marker}
	})
	noisyAttempts(h)
	noisy := []string{marker + "/a", marker + "/b"}
	h.document("unit-u1-checks-1", "units/u1/checks-1.json", minute(30), checks, "u1", execution.UnitCheckRun{Unit: "u1", Run: 1, Status: "failed", Output: "output " + marker, Error: "error " + marker, Command: noisy, Failed: noisy, Flaky: noisy,
		Selection: &execution.CheckSelection{Mode: "selected", Links: noisy, Detail: "detail " + marker, Reason: marker}, StartedAt: minute(25), FinishedAt: minute(30)})
	timed := &api.CheckExecution{LaunchedAt: minute(56), EndedAt: minute(59)}
	total := 4
	for i, selection := range []execution.CheckSelection{
		{Mode: "full", Reason: "refused", Detail: "detail " + marker, KeptRoots: noisy, Levels: map[string]string{marker: marker}, Total: &total},
		{Mode: "full", Reason: "timeout: " + marker, Detail: "detail " + marker},
		{Mode: "full", Reason: strings.ToLower(marker), Detail: "detail " + marker},
		{Mode: strings.ToLower(marker), Links: noisy, Reason: "refused"},
	} {
		n := fmt.Sprint(i + 2)
		h.document("unit-u1-checks-"+n, "units/u1/checks-"+n+".json", minute(60), checks, "u1", execution.UnitCheckRun{Unit: "u1", Run: i + 2, Status: "failed", Output: "output " + marker, Error: "error " + marker, Command: noisy, Failed: noisy, Flaky: noisy,
			Selection: &selection, Execution: timed, StartedAt: minute(55), FinishedAt: minute(60)})
	}
	h.document("final-checks-1", "final/checks-1.json", minute(50), checks, "", delivery.FinalCheckRun{Review: 1, Status: "failed", Error: marker, Failed: noisy, StartedAt: minute(45), FinishedAt: minute(50)})
	h.document("session-checks-1", "session-checks/checks-1.json", minute(60), owner, "", api.SessionCheckRun{Run: 1, Kind: "smart", Status: "incomplete", Output: "output " + marker, Error: marker, Checks: noisy, StartedAt: minute(55), FinishedAt: minute(60)})
	h.document("spec-title", "spec.md", minute(5), owner, "", "# Title "+marker)
	Recorder{Sink: h.sink}.Ended(h.repo, stream, minute(500), Archived)

	spans := h.spans()
	if len(spans) != 19 {
		t.Fatalf("%d spans were sent, want 19: %v", len(spans), spans)
	}
	if n := len(named(spans, attemptSpan)); n != 1 {
		t.Fatalf("%d retried failure spans were sent, want 1", n)
	}
	for _, s := range spans {
		if where := markerIn(s); where != "" {
			t.Errorf("span %q carries recorded text in its %s: %s", s.Name, where, describe(s))
		}
	}
}

func noisyAttempts(h *harness) {
	h.t.Helper()
	ctx := context.Background()
	system := "system " + marker
	req := h.enqueue("mason", "retried", "u1")
	q, err := h.repo.ClaimTurn(ctx, stream, "mason", "token-retried", "/owned/retried", minute(45))
	if err != nil {
		h.t.Fatal(err)
	}
	failed := trace.TurnAttempt{Number: 1, Profile: req.Profile, Path: "replay", Reason: "reason " + marker, SystemPrompt: &system, At: minute(45)}
	final := failed
	final.Number, final.Reason, final.At = 2, "retry after "+marker, minute(46)
	record := func(a trace.TurnAttempt) {
		h.t.Helper()
		if err := h.repo.RecordAttempt(ctx, stream, "mason", "retried", q.Claim.Token, a); err != nil {
			h.t.Fatal(err)
		}
	}
	record(failed)
	result := coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: req.Profile.Backend, ID: marker}, SessionDirectory: "/owned/retried", StartedAt: minute(45), FinalResponse: "reply " + marker, IsError: true, ErrorSubtype: "subtype " + marker,
		Outcome: &coreadapter.Outcome{Status: "done", Report: "report " + marker}}
	failed.Result, failed.Failure, failed.FailureClass = &result, "failure "+marker, coreadapter.Infrastructure
	record(failed)
	record(final)
	last := coreadapter.SessionResult{Session: result.Session, SessionDirectory: "/owned/retried", StartedAt: minute(46), FinalResponse: "reply " + marker}
	final.Result = &last
	record(final)
	h.turnResponse(req, last, minute(47))
}

func (h *harness) turnResponse(req trace.TurnRequest, result coreadapter.SessionResult, at time.Time) {
	h.t.Helper()
	resp := trace.TurnResponse{Header: header("turn-response", "response_"+req.TurnID, at, service, req.Unit), AgentID: req.AgentID, ThreadID: req.ThreadID, TurnID: req.TurnID, RequestID: req.ID, RequestRevision: req.Revision, Result: result}
	resp.Cause = req.Cause
	if err := h.repo.CaptureTurn(context.Background(), "token-"+req.TurnID, resp); err != nil {
		h.t.Fatal(err)
	}
}

func markerIn(s tracetest.SpanStub) string {
	has := func(text string) bool { return strings.Contains(strings.ToLower(text), strings.ToLower(marker)) }
	values := func(kvs []attribute.KeyValue) bool {
		for _, kv := range kvs {
			if has(string(kv.Key)) || has(kv.Value.String()) {
				return true
			}
			if kv.Value.Type() == attribute.STRINGSLICE {
				for _, v := range kv.Value.AsStringSlice() {
					if has(v) {
						return true
					}
				}
			}
		}
		return false
	}
	switch {
	case has(s.Name):
		return "name"
	case values(s.Attributes):
		return "attributes"
	case has(s.Status.Description):
		return "status"
	case values(s.Resource.Attributes()):
		return "resource"
	case has(s.InstrumentationScope.Name) || has(s.InstrumentationScope.Version):
		return "scope"
	}
	for _, e := range s.Events {
		if has(e.Name) || values(e.Attributes) {
			return "event"
		}
	}
	return ""
}
