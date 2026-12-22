package journey

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
)

type checkStatuses func(context.Context, string) (flow.CheckResult, error)

func (read checkStatuses) Statuses(ctx context.Context, _, commit string) (flow.CheckResult, error) {
	return read(ctx, commit)
}

type rerunChecks func(int) error

func (rerun rerunChecks) Rerun(_ context.Context, _ flow.ProjectData, pullRequest int) error {
	return rerun(pullRequest)
}

func (f *factory) checkWatch(ws string, ready func(store.Operation) bool) store.Operation {
	f.t.Helper()
	var found store.Operation
	f.eventually("the final checks watch", func(b server.Board) bool {
		for _, op := range b.Operations {
			if op.Subject == ws && op.Action == "watch-checks" && ready(op) {
				found = op
				return true
			}
		}
		return false
	})
	return found
}

func (f *factory) checkTiming(c *timingCollector, ws string, count int) []telemetrySpan {
	f.t.Helper()
	return f.timingSpans(c, "final-checks", map[string]string{
		"workstream": ws, "subject": ws, "project": f.project, "timing_version": "1",
	}, count)
}

func checkRound(t *testing.T, span telemetrySpan, watch store.Operation, commit, outcome string) {
	t.Helper()
	if !span.matches("final-checks", map[string]string{
		"workgroup": watch.Workgroup, "operation": watch.ID, "round": watch.ID, "commit": commit,
		"outcome": outcome, "coverage": "complete", "timing_bounds": "interval",
	}) || span.StartTimeUnixNano != strconv.FormatInt(watch.Started.UnixNano(), 10) {
		t.Fatalf("watch %s for %s: %+v", watch.ID, outcome, span)
	}
}

func TestFinalCheckRoundsIncludePollGapsAndExcludeMissingStatusDecisions(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = collector.endpoint
		c.Poll.PullRequest, c.Poll.ChecksGrace = config.Duration(time.Minute), config.Duration(2*time.Minute)
	})
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	f.agents.on("manage", passReviewDecision)
	f.publishWithoutStatuses()
	var phase atomic.Int32
	f.server.Flow.Statuses[provider] = checkStatuses(func(_ context.Context, _ string) (flow.CheckResult, error) {
		return flow.CheckResult{State: [...]string{"pending", "none", "failed"}[phase.Load()]}, nil
	})
	f.server.Flow.Rerun = rerunChecks(func(pr int) error {
		if pr != 1 {
			t.Errorf("rerun for PR %d, want 1", pr)
		}
		phase.Store(2)
		return nil
	})
	ws := f.handInDirect("ci-rounds")
	first := f.checkWatch(ws, func(op store.Operation) bool { return !op.Retry.IsZero() })
	f.ahead.Add(int64(70 * time.Second))
	f.checkWatch(ws, func(op store.Operation) bool { return op.ID == first.ID && op.Retry.After(first.Retry) })
	phase.Store(1)
	f.ahead.Add(int64(70 * time.Second))
	missing := f.card("checks-missing")
	f.ahead.Add(int64(10 * time.Minute))
	f.answer(missing, "wait", "")
	second := f.checkWatch(ws, func(op store.Operation) bool { return op.ID != first.ID && !op.Retry.IsZero() })
	f.ahead.Add(int64(3 * time.Minute))
	missingAgain := f.card("checks-missing")
	f.ahead.Add(int64(10 * time.Minute))
	rerunRequested := f.now()
	f.answer(missingAgain, "rerun", "")
	f.card("final-outcome")
	data, err := flow.Workstream(findSubject(f.board(), ws))
	if err != nil || data.Review == nil || data.Review.Checks == nil || data.Review.Checks.State != "failed" ||
		data.PullRequest.Pushed == data.PullRequest.Reviewed || len(f.agents.turnsOf("review-unit")) != 1 || len(f.agents.turnsOf("review-final")) != 0 {
		t.Fatalf("direct delivery should reuse the landed verdict after reading CI: %+v, %v", data, err)
	}
	spans := f.checkTiming(collector, ws, 3)
	checkRound(t, spans[0], first, data.PullRequest.Pushed, "missing")
	checkRound(t, spans[1], second, data.PullRequest.Pushed, "missing")
	third := spans[2].fields()
	resolved := f.timingSpans(collector, "operation", map[string]string{"operation": third["operation"], "outcome": "succeeded"}, 1)[0]
	if len(spans) != 3 || !spanEnd(spans[0], missing.Opened) || !spanEnd(spans[1], missingAgain.Opened) ||
		missing.Opened.Sub(first.Started) < 2*time.Minute || missingAgain.Opened.Sub(second.Started) < 2*time.Minute ||
		second.Started.Sub(missing.Opened) < 10*time.Minute ||
		third["round"] == "" || third["round"] == first.ID || third["round"] == second.ID ||
		third["round"] != third["operation"] || third["commit"] != data.PullRequest.Pushed ||
		third["outcome"] != "failed" || third["timing_bounds"] != "interval" || third["coverage"] != "complete" ||
		spans[2].StartTimeUnixNano < strconv.FormatInt(rerunRequested.UnixNano(), 10) || spans[2].EndTimeUnixNano != resolved.EndTimeUnixNano {
		t.Fatalf("expected three disjoint waits for the signed push: %+v", spans)
	}
}

func TestFinalChecksKeepTheirRoundAcrossPollErrorAndServiceRestart(t *testing.T) {
	collector := receiveTiming(t, nil)
	tune := func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint }
	f := newFactory(t, tune)
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	release := make(chan struct{})
	var polls atomic.Int32
	f.server.Flow.Statuses[provider] = checkStatuses(func(ctx context.Context, _ string) (flow.CheckResult, error) {
		if polls.Add(1) > 1 {
			<-ctx.Done()
			return flow.CheckResult{}, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return flow.CheckResult{}, ctx.Err()
		case <-release:
		}
		return flow.CheckResult{}, errors.New("status service temporarily unavailable")
	})
	ws := f.handInDirect("ci-restart")
	first := f.checkWatch(ws, func(op store.Operation) bool { return op.State == store.OperationRunning })
	close(release)
	f.timingSpans(collector, "operation-retry", map[string]string{"operation": first.ID}, 1)
	f.stop()
	f.ahead.Add(int64(time.Minute))
	f.start(journeyConfig(tune))
	f.card("deliver")
	spans := f.checkTiming(collector, ws, 1)
	push := git(t, "-C", f.upstream, "rev-parse", f.host.pull(1).Head)
	checkRound(t, spans[0], first, push, "passed")
	if len(spans) != 1 || spans[0].EndTimeUnixNano < strconv.FormatInt(first.Started.Add(time.Minute).UnixNano(), 10) {
		t.Fatalf("expected one wait including the time before recovery: %+v", spans)
	}
}

func TestRetryOfFailedFinalChecksStartsAtTheNewOperation(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = collector.endpoint
		c.Budget.Retries = 0
	})
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	f.agents.on("manage", passReviewDecision)
	var passed atomic.Bool
	const privateError = "the provider returned private diagnostics"
	f.server.Flow.Statuses[provider] = checkStatuses(func(context.Context, string) (flow.CheckResult, error) {
		if passed.Load() {
			return flow.CheckResult{State: "passed"}, nil
		}
		return flow.CheckResult{}, errors.New(privateError)
	})
	ws := f.handInDirect("ci-retry")
	stuck := f.card("work-stuck")
	f.ahead.Add(int64(time.Minute))
	retryAt := f.now()
	passed.Store(true)
	f.answer(stuck, "retry", "")
	f.card("final-outcome")
	spans := f.checkTiming(collector, ws, 2)
	failed, retried := spans[0].fields(), spans[1].fields()
	if len(spans) != 2 || failed["outcome"] != "poll-failed" || failed["timing_bounds"] != "interval" ||
		!spanEnd(spans[0], stuck.Opened) || failed["commit"] == "" || failed["commit"] != retried["commit"] ||
		failed["round"] == retried["round"] || retried["outcome"] != "passed" || retried["timing_bounds"] != "interval" ||
		spans[1].StartTimeUnixNano < strconv.FormatInt(retryAt.UnixNano(), 10) {
		t.Fatalf("retry inherited a wait from a closed watch: %+v", spans)
	}
	if strings.Contains(fmt.Sprint(spans), privateError) {
		t.Fatal("exported check timing contained an error message")
	}
	for _, row := range f.telemetryHistory(ws, "final-checks") {
		if strings.Contains(string(row.Body), privateError) || strings.Contains(row.Summary, privateError) {
			t.Fatal("stored check timing contained an error message")
		}
	}
}

func TestRepublishingEndsSupersededFinalChecks(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	var polls atomic.Int32
	f.server.Flow.Statuses[provider] = checkStatuses(func(ctx context.Context, _ string) (flow.CheckResult, error) {
		if polls.Add(1) > 1 {
			return flow.CheckResult{State: "passed"}, nil
		}
		<-ctx.Done()
		return flow.CheckResult{State: "passed"}, nil
	})
	ws := f.handInDirect("ci-superseded")
	first := f.checkWatch(ws, func(op store.Operation) bool { return op.State == store.OperationRunning })
	originalPush := git(t, "-C", f.upstream, "rev-parse", f.host.pull(1).Head)
	f.upstreamCommit("upstream.txt", "new base\n")
	f.post("/transition", server.TransitionRequest{Subject: ws, To: "assembled"}, http.StatusOK)
	f.card("deliver")
	newPush := git(t, "-C", f.upstream, "rev-parse", f.host.pull(1).Head)
	spans := f.checkTiming(collector, ws, 2)
	checkRound(t, spans[0], first, originalPush, "superseded")
	republication := f.timingSpans(collector, "transition", map[string]string{
		"workstream": ws, "subject": ws, "from": "assembled", "to": "assembled",
	}, 1)[0]
	if len(spans) != 2 || originalPush == newPush || !spans[1].matches("final-checks", map[string]string{
		"commit": newPush, "outcome": "passed", "timing_bounds": "interval",
	}) || spans[1].fields()["round"] == first.ID || spans[0].EndTimeUnixNano != republication.EndTimeUnixNano ||
		spans[0].EndTimeUnixNano > spans[1].StartTimeUnixNano {
		t.Fatalf("expected the old wait to stop before the new push was watched: %+v", spans)
	}
}

func TestFinalChecksWithACoverageGapSupplyNoBoundedDuration(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = collector.endpoint
		c.Poll.PullRequest = config.Duration(time.Minute)
	})
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	f.server.Flow.Statuses[provider] = checkStatuses(func(context.Context, string) (flow.CheckResult, error) {
		return flow.CheckResult{State: "pending"}, nil
	})
	ws := f.handInDirect("ci-coverage")
	watch := f.checkWatch(ws, func(op store.Operation) bool { return !op.Retry.IsZero() })
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: flow.NoCI}, http.StatusOK)
	f.ahead.Add(int64(2 * time.Minute))
	f.card("deliver")
	spans := f.checkTiming(collector, ws, 1)
	if len(spans) != 1 || !spans[0].matches("final-checks", map[string]string{
		"operation": watch.ID, "outcome": "disabled", "timing_bounds": "unknown", "coverage": "partial",
		"observed_start_unix_nano": strconv.FormatInt(watch.Started.UnixNano(), 10),
	}) {
		t.Fatalf("the wait lost CI coverage before the watch ended: %+v", spans)
	}
}
