package executionjourney

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/api"
	checkrun "github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	sessionPrepare = 30 * time.Second
	sessionCheck   = 10 * time.Minute
	sessionSlack   = time.Minute
)

type advancingChecks struct {
	links   []string
	advance func(time.Duration)
	mode    string
}

func (c *advancingChecks) List(context.Context, string, api.CheckIdentity) ([]string, error) {
	return c.links, nil
}

func (c *advancingChecks) Check(ctx context.Context, _ string, _ api.CheckIdentity, links []string) (api.CheckResult, error) {
	c.advance(sessionPrepare)
	if c.mode == "unlaunched" {
		return api.CheckResult{ExitCode: -1}, errors.New("exec: dagger: not found")
	}
	checkrun.ReportLaunch(ctx)
	c.advance(sessionCheck)
	if c.mode == "refused" && len(links) > 0 {
		return api.CheckResult{ExitCode: 1, Output: "Error: no checks matched\n", Refusal: "no checks matched"}, nil
	}
	return api.CheckResult{Output: fixturekit.PassedReport}, nil
}

func TestSessionCheckRunsSendTheSelectionAndTimesOfTheirRun(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	exporter := tracetest.NewInMemoryExporter()
	s, c, _, _, stream, _, _ := newSessionControlsFixture(t, func(o *journey.Options) {
		o.TelemetryExporter = exporter
		o.Reconciliation.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	})
	checker := &advancingChecks{
		links:   []string{"dag+check://release/version", fixturekit.SmartPackageA, fixturekit.SmartPackageA + "&go-test=TestOne"},
		advance: func(d time.Duration) { offset.Add(int64(d)) },
	}
	service.InspectForTest(s.Core()).SetReviewChecks(checker)
	selects := jevtest.Result{Response: systemone.Response{Model: "jev-1.0", Answers: map[string]systemone.Answer{"check-0": jevtest.Noul(.92), "check-1": jevtest.Noul(.02)}}}
	useJevProvider(s, &jevtest.Provider{Results: []jevtest.Result{selects, selects, selects}})

	modes := []string{"selected", "refused", "unlaunched"}
	for _, mode := range modes {
		checker.mode = mode
		run, err := c.SessionCheck(context.Background(), stream)
		fixturekit.Must(t, err)
		if run.Selection == nil || (run.Execution == nil) != (mode == "unlaunched") {
			t.Fatalf("%s: check run %+v", mode, run)
		}
	}
	fixturekit.Must(t, s.Close())

	spans := fixturekit.SpansOf(exporter).Named("osmia.check.run").SortedByStart()
	if len(spans) != len(modes) {
		t.Fatalf("%d check run spans:\n%s", len(spans), spans.Summary())
	}
	for i, want := range []struct {
		covered, total, selection, reason string
		running                           time.Duration
	}{
		{"1", "2", "selected", "", sessionCheck},
		{"", "2", "full", "refused", 2*sessionCheck + sessionPrepare},
		{"1", "2", "", "", 0},
	} {
		for key, value := range map[string]string{"osmia.kind": "session", attrCovered: want.covered, "osmia.check.total": want.total, "osmia.check.selection": want.selection, "osmia.check.selection_reason": want.reason} {
			if got, sent := fixturekit.Attr(spans[i], key); got != value || sent != (value != "") {
				t.Errorf("%s: %s is %q, want %q", modes[i], key, got, value)
			}
		}
		if want.running == 0 {
			if hasAttr(spans[i], "osmia.check.decide_ms") || hasAttr(spans[i], "osmia.check.run_ms") {
				t.Errorf("%s: sends times: %v", modes[i], spans[i].Attributes)
			}
			continue
		}
		for key, least := range map[string]time.Duration{"osmia.check.decide_ms": sessionPrepare, "osmia.check.run_ms": want.running} {
			ms, err := strconv.ParseInt(attrOf(spans[i], key), 10, 64)
			if got := time.Duration(ms) * time.Millisecond; err != nil || got < least || got > least+sessionSlack {
				t.Errorf("%s: %s is %q, want %s or little more", modes[i], key, attrOf(spans[i], key), least)
			}
		}
	}
}
