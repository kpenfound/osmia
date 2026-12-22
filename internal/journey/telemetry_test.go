package journey

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (w *outside) exported(workstream string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, _ := json.Marshal(w.posts["/otel/v1/traces"])
	return strings.Contains(string(data), `{"key":"osmia.workstream","value":{"stringValue":"`+workstream+`"}}`)
}

type telemetrySpan struct {
	Name, TraceID, SpanID, StartTimeUnixNano, EndTimeUnixNano string
	Attributes                                                []struct {
		Key   string
		Value struct{ StringValue string }
	}
}

func (s telemetrySpan) fields() map[string]string {
	out := map[string]string{}
	for _, a := range s.Attributes {
		out[strings.TrimPrefix(a.Key, "osmia.")] = a.Value.StringValue
	}
	return out
}

func (s telemetrySpan) matches(name string, fields map[string]string) bool {
	got := s.fields()
	for key, want := range fields {
		value, present := got[key]
		if value != want || (!present && want != "") {
			return false
		}
	}
	return s.Name == "osmia."+name
}

type timingCollector struct {
	mu       sync.Mutex
	received []telemetrySpan
	endpoint string
}

func receiveTiming(t *testing.T, status func(telemetrySpan) int) *timingCollector {
	t.Helper()
	collector := &timingCollector{}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ResourceSpans []struct {
				ScopeSpans []struct{ Spans []telemetrySpan }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			if r.Context().Err() != nil {
				return
			}
			t.Errorf("invalid OTLP request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, resource := range payload.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				for _, span := range scope.Spans {
					if status != nil {
						if code := status(span); code != http.StatusOK {
							w.WriteHeader(code)
							return
						}
					}
					collector.mu.Lock()
					collector.received = append(collector.received, span)
					collector.mu.Unlock()
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(httpServer.Close)
	collector.endpoint = httpServer.URL
	return collector
}

func (c *timingCollector) matching(name string, fields map[string]string) []telemetrySpan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(c.received), func(s telemetrySpan) bool { return !s.matches(name, fields) })
}

func (f *factory) timingSpans(c *timingCollector, name string, fields map[string]string, count int) []telemetrySpan {
	f.t.Helper()
	var spans []telemetrySpan
	f.eventually("the collector received "+name, func(server.Board) bool {
		spans = c.matching(name, fields)
		return len(spans) >= count
	})
	return spans
}

func (f *factory) telemetryHistory(scope, kind string) []store.Event {
	f.t.Helper()
	var page server.History
	if err := json.Unmarshal(f.request(http.MethodGet, "/history/"+scope+"?kind="+kind, nil, http.StatusOK), &page); err != nil {
		f.t.Fatal(err)
	}
	return page.Events
}

func spanEnd(span telemetrySpan, at time.Time) bool {
	return span.EndTimeUnixNano == strconv.FormatInt(at.UnixNano(), 10)
}

func historySpanID(seq int64) string {
	hash := sha256.Sum256(fmt.Appendf(nil, "span:%d", seq))
	return fmt.Sprintf("%x", hash[:8])
}

func TestHandoffExportsWorkstreamAndMergedUnitMilestones(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	group, ws := f.handIn("milestones")
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")
	creation := f.timingSpans(collector, "transition", map[string]string{
		"workstream": ws, "workgroup": group, "project": f.project, "subject": ws, "subject_kind": "workstream", "from": "", "to": "handed",
	}, 1)[0]
	merged := f.timingSpans(collector, "transition", map[string]string{"workstream": ws, "subject_kind": "unit", "to": "merged"}, 2)
	for _, span := range merged {
		subject := span.fields()["subject"]
		implementing := collector.matching("transition", map[string]string{
			"workstream": ws, "subject": subject, "subject_kind": "unit", "to": "implementing",
		})
		if subject == "" || len(implementing) != 1 || implementing[0].TraceID != creation.TraceID || span.TraceID != creation.TraceID {
			t.Fatalf("cannot join a merged unit to its implementation and workstream: %+v, %+v", span, implementing)
		}
	}
	endpoint := map[string]string{"workstream": ws, "action": "mark-ready", "outcome": "succeeded"}
	if len(collector.matching("operation", endpoint)) != 0 || !f.host.pull(1).Draft {
		t.Fatal("draft publication supplied a successful handoff")
	}
	f.answer(deliver, "ready", "")
	handoff := f.timingSpans(collector, "operation", endpoint, 1)[0]
	if f.host.pull(1).Draft || handoff.TraceID != creation.TraceID {
		t.Fatalf("completed PR handoff: %+v", handoff)
	}
	observed := false
	for _, row := range f.telemetryHistory(ws, "operation") {
		if historySpanID(row.Seq) == handoff.SpanID && spanEnd(handoff, row.At) {
			observed = true
		}
	}
	if !observed {
		t.Fatalf("handoff does not preserve its operation history identity and time: %+v", handoff)
	}
}

func TestDirectLandingAttemptsTelemetryOnceAfterDeletingTheWork(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		t.Run(fmt.Sprintf("collector_accepts=%t", accepted), func(t *testing.T) {
			attempted := make(chan telemetrySpan, 1)
			unblock := make(chan struct{})
			release := sync.OnceFunc(func() { close(unblock) })
			var sends atomic.Int32
			endpoint := map[string]string{"action": "land-delivery", "outcome": "succeeded"}
			collector := receiveTiming(t, func(s telemetrySpan) int {
				if s.matches("operation", endpoint) {
					if sends.Add(1) == 1 {
						attempted <- s
					}
					<-unblock
					if !accepted {
						return http.StatusServiceUnavailable
					}
				}
				return http.StatusOK
			})
			t.Cleanup(release)
			tune := func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint }
			f := newFactory(t, tune)
			committed := make(chan store.DirectLanding, 1)
			f.server.Store.Subscribe(func(change store.Change) {
				for _, landing := range change.DirectLandings {
					select {
					case committed <- landing:
					default:
					}
				}
			})
			ws, deliver := f.prepareDirectLanding()
			creation := f.timingSpans(collector, "transition", map[string]string{"subject_kind": "workstream", "subject": ws, "from": "", "to": "ratified"}, 1)[0]
			group := creation.fields()["workgroup"]
			f.answer(deliver, "land", "")
			select {
			case span := <-attempted:
				select {
				case row := <-committed:
					if span.TraceID != creation.TraceID || span.SpanID != historySpanID(row.Seq) || !spanEnd(span, row.At) {
						t.Fatalf("direct landing lost original attribution, identity or event time: %+v, %+v", span, row)
					}
					want := map[string]string{
						"project": f.project, "workgroup": group, "workstream": ws, "subject": ws,
						"operation": row.Operation, "action": "land-delivery", "outcome": "succeeded", "attempt": "1",
					}
					if group == "" || row.Operation == "" || !maps.Equal(span.fields(), want) {
						t.Fatalf("direct landing fields %v, want %v", span.fields(), want)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the landing transaction did not finish notifying subscribers")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the collector saw no committed landing")
			}
			f.eventually("the workstream deleted while the collector still waits", func(b server.Board) bool { return state(b, ws) == "" })
			for _, scope := range []string{ws, group} {
				if history := f.telemetryHistory(scope, ""); len(history) != 0 {
					t.Fatalf("deleted history for %s: %+v", scope, history)
				}
			}
			if got := git(t, "-C", f.upstream, "show", "main:resume.txt"); got != "resume uploads" {
				t.Fatalf("direct landing wrote %q", got)
			}
			release()
			if accepted {
				f.timingSpans(collector, "operation", endpoint, 1)
			}
			f.stop()
			f.start(journeyConfig(tune))
			next := f.handInDirect("after-landing")
			f.timingSpans(collector, "transition", map[string]string{"subject_kind": "workstream", "subject": next}, 1)
			if sends.Load() != 1 || (len(collector.matching("operation", endpoint)) == 1) != accepted {
				t.Fatalf("collector accepted=%t, landing sends=%d, received=%v", accepted, sends.Load(), collector.matching("operation", endpoint))
			}
		})
	}
}

func (f *factory) prepareDirectLanding() (string, store.Decision) {
	f.t.Helper()
	if err := f.server.Store.Update(f.t.Context(), func(tx *store.Tx) error {
		p, err := tx.Reader().Subject(f.project)
		if err != nil {
			return err
		}
		data := projectData(f.t, p)
		data.Delivery = "jev"
		_, err = data.SaveSettings(tx, p)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	f.builders("")
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		putFile(t, filepath.Join(req.View, "resume.txt"), "resume uploads")
		call(t, req, "done", map[string]string{"summary": "Wrote resume.txt."})
		return "Done.", nil
	})
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]string{"decision": "satisfactory", "summary": "Resume file present.",
			"title": "Resume uploads", "body": "An interrupted upload resumes from its last acknowledged chunk."})
		return "Approved.", nil
	})
	ws := f.handInDirect("direct-timing")
	return ws, f.card("deliver")
}

func TestFailedDirectLandingHasNoSuccessfulEndpoint(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = collector.endpoint
		c.Budget.Retries = 0
	})
	ws, deliver := f.prepareDirectLanding()
	hook := filepath.Join(f.upstream, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.answer(deliver, "land", "")
	f.timingSpans(collector, "operation-failed", map[string]string{"action": "land-delivery", "workstream": ws, "outcome": "failed"}, 1)
	if state(f.board(), ws) != "assembled" || len(collector.matching("operation", map[string]string{
		"workstream": ws, "action": "land-delivery", "outcome": "succeeded",
	})) != 0 {
		t.Fatal("a rejected push supplied a successful landing")
	}
}

func TestTimingKeepsObservedBoundariesThroughOutageAndReplay(t *testing.T) {
	var unavailable atomic.Bool
	var rejected atomic.Bool
	unavailable.Store(true)
	collector := receiveTiming(t, func(telemetrySpan) int {
		if unavailable.Load() {
			rejected.Store(true)
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	group, ws := f.handIn("timing-replay")
	start := time.Date(2026, time.July, 1, 8, 30, 0, 123, time.UTC)
	evidence := []store.Timing{
		{Start: start, End: start.Add(400 * time.Millisecond), Coverage: store.TimingPartial},
		{Start: start, End: start, Coverage: store.TimingComplete},
		{Start: start, Coverage: store.TimingUnknown},
		{EventAt: start, Coverage: store.TimingComplete},
		{Start: start, End: start.Add(time.Second), Coverage: store.TimingUnknown, Version: store.SessionTimingVersion},
	}
	if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
		for i, m := range evidence {
			m.Kind, m.Project, m.Workgroup, m.Workstream, m.Subject = store.TimingSession, f.project, group, ws, "u_observed"
			m.Turn, m.Type, m.Role = "t_observed", "implement", "builder"
			m.Fields = map[string]string{"invocation": fmt.Sprintf("run-%d", i), "reported_model_calls": "0", "prompt": "private request"}
			if err := tx.AppendTiming(m); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	observed := f.telemetryHistory(ws, "session-timing")
	if len(observed) != len(evidence) {
		t.Fatalf("timing history: %+v", observed)
	}
	for _, row := range observed {
		if strings.Contains(string(row.Body), "private request") {
			t.Fatal("the request payload went into timing history")
		}
	}
	f.eventually("the collector refused a telemetry batch", func(server.Board) bool { return rejected.Load() })
	unavailable.Store(false)
	creation := f.timingSpans(collector, "transition", map[string]string{"subject_kind": "workstream", "subject": ws}, 1)[0]
	expectBounds := []string{"interval", "interval", "unknown", "event", "unknown"}
	for i, row := range observed {
		fields := map[string]string{"invocation": fmt.Sprintf("run-%d", i), "workstream": ws}
		span := f.timingSpans(collector, "session-timing", fields, 1)[0]
		m := evidence[i]
		startAt, endAt := m.Start, m.End
		switch expectBounds[i] {
		case "unknown":
			startAt, endAt = row.At, row.At
		case "event":
			startAt, endAt = m.EventAt, m.EventAt
		}
		if span.TraceID != creation.TraceID || span.SpanID != historySpanID(row.Seq) ||
			span.StartTimeUnixNano != strconv.FormatInt(startAt.UnixNano(), 10) || !spanEnd(span, endAt) {
			t.Fatalf("original timing and identity for run %d: %+v", i, span)
		}
		want := map[string]string{
			"timing_version": "1", "timing_bounds": expectBounds[i], "coverage": string(m.Coverage), "invocation": fields["invocation"],
			"project": f.project, "workgroup": group, "workstream": ws, "subject": "u_observed",
			"turn": "t_observed", "type": "implement", "role": "builder", "reported_model_calls": "0",
		}
		if m.Version != "" {
			want["timing_version"] = m.Version
		}
		if expectBounds[i] == "unknown" {
			want["observed_start_unix_nano"] = strconv.FormatInt(start.UnixNano(), 10)
			if !m.End.IsZero() {
				want["observed_end_unix_nano"] = strconv.FormatInt(m.End.UnixNano(), 10)
			}
		}
		if !maps.Equal(span.fields(), want) {
			t.Fatalf("run %d fields %v, want %v", i, span.fields(), want)
		}
	}
	f.stop()
	st, err := store.Open(t.Context(), f.root, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(t.Context(), func(tx *store.Tx) error { return tx.SetSetting("telemetry-cursor", "0") }); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint }))
	for i := range observed {
		fields := map[string]string{"invocation": fmt.Sprintf("run-%d", i), "workstream": ws}
		pair := f.timingSpans(collector, "session-timing", fields, 2)
		if pair[0].TraceID != pair[1].TraceID || pair[0].SpanID != pair[1].SpanID ||
			pair[0].StartTimeUnixNano != pair[1].StartTimeUnixNano || pair[0].EndTimeUnixNano != pair[1].EndTimeUnixNano ||
			!maps.Equal(pair[0].fields(), pair[1].fields()) {
			t.Fatalf("replayed observation differs from the original: %+v", pair)
		}
	}
}

func TestSpansKeepArrivingAfterAFinishedWorkstreamIsDeleted(t *testing.T) {
	collector := newOutside(t)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.server.URL + "/otel" })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))

	_, first := f.handIn("uploads-first")
	f.answer(f.card("ratify"), "ratify", "")
	f.answer(f.card("deliver"), "ready", "")
	f.eventually("the first pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.eventually("the first workstream's spans exported", func(server.Board) bool { return collector.exported(first) })
	f.host.merge(1)
	f.eventually("the first workstream deleted", func(b server.Board) bool { return state(b, first) == "" })

	_, second := f.handIn("uploads-second")
	f.card("ratify")
	f.eventually("the spans of a workstream that started after the deletion exported", func(server.Board) bool { return collector.exported(second) })
}

func TestAnExportPositionAheadOfEveryRowIsRepairedAndSpansArrive(t *testing.T) {
	collector := newOutside(t)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.server.URL + "/otel" })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	if err := f.server.Store.Update(context.Background(), func(tx *store.Tx) error { return tx.SetSetting("telemetry-cursor", "90000") }); err != nil {
		t.Fatal(err)
	}

	_, ws := f.handIn("uploads-ahead")
	f.card("ratify")
	f.eventually("the workstream's spans exported", func(server.Board) bool { return collector.exported(ws) })
	var last int64
	if err := f.server.Store.View(context.Background(), func(r *store.Reader) (err error) { last, err = r.LastSeq(); return }); err != nil {
		t.Fatal(err)
	}
	if last <= 90000 {
		t.Fatalf("the newest history row is numbered %d, want a number past the position the exporter once held", last)
	}
}
