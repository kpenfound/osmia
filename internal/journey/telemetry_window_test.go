package journey

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestAnUnrepresentableTelemetryWindowCannotSupportARepeat(test *testing.T) {
	test.Setenv("TRACE_DB", "default")
	test.Setenv("TRACE_PASS", "secret")
	endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		fmt.Fprint(writer, `{"data":[{"service":"upload","operation":"put","count":2,"p50_ns":100,"p95_ns":300,"p99_ns":450}]}`)
	}))
	defer endpoint.Close()
	factory := newFactory(test, func(cfg *config.Config) {
		cfg.TelemetryRead = &config.TelemetryRead{URL: endpoint.URL, User: "reader", DatabaseEnv: "TRACE_DB", PasswordEnv: "TRACE_PASS"}
	})
	earlier, merged := factory.mergeUploadSuggestion()
	factory.request(http.MethodPatch, "/projects/"+factory.project, server.ProjectSettings{TelemetryServices: []string{"upload"}}, http.StatusOK)
	factory.ahead.Add(int64(time.Hour))
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		call(test, request, "list_work", nil)
		call(test, request, "read_suggestions", nil)
		proposal := map[string]any{
			"title": "Retry delays", "problem": "High latency", "work": "Check retries", "why_now": "More traffic",
			"goal": "Fast uploads", "repeat": earlier, "changed": "Latency doubled", "running": "Deployment v2",
		}
		read := func(start time.Time) string {
			return call(test, request, "telemetry", map[string]any{"mode": "latency", "start": start, "end": start.Add(time.Minute)})
		}
		raw := read(time.Date(2610, 1, 1, 0, 0, 0, 0, time.UTC))
		if !strings.HasPrefix(raw, "Refused: ") || !strings.Contains(raw, "2262") {
			test.Errorf("expected a window range refusal, got %s", raw)
		}
		var rows []struct{ ID string }
		citation := raw
		if json.Unmarshal([]byte(raw), &rows) == nil && len(rows) > 0 {
			citation = rows[0].ID
		}
		proposal["observations"] = []string{citation}
		if got := call(test, request, "propose", proposal); !strings.Contains(got, "not returned by this activation") {
			test.Errorf("repeat citing refused read: %s", got)
		}
		if queue := factory.queue(); len(queue) != 0 {
			test.Errorf("queued without post-merge evidence: %+v", queue)
		}
		raw = read(merged.Add(time.Second))
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 {
			return "", fmt.Errorf("expected one post-merge observation, got %s", raw)
		}
		proposal["observations"] = []string{rows[0].ID}
		call(test, request, "propose", proposal)
		return "", nil
	})
	events := factory.activated(factory.initiative("Latency", "telemetry"), "proposed")
	for _, entry := range events {
		if entry.Body.Event == "unavailable" {
			test.Errorf("invalid argument reported as unavailable: %s", entry.Summary)
		}
	}
	brief := factory.document(events[len(events)-1].Body.Design, "brief.md")
	if !strings.Contains(brief, merged.Add(time.Second).Format(time.RFC3339Nano)) {
		test.Errorf("missing post-merge window from brief: %s", brief)
	}
}
