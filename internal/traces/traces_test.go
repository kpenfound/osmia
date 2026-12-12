package traces_test

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/traces"
)

func TestClickHouseReadsAreReadOnlyAndScopedByServiceAndTime(t *testing.T) {
	const operation = "GET /customer's order"
	const password = "reader-password"
	t.Setenv("DB", "applications")
	t.Setenv("PASS", password)
	endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		params := request.URL.Query()
		if request.Method != http.MethodPost || params.Get("readonly") != "1" || params.Get("database") != "applications" {
			t.Error("expected a read-only POST to the configured database")
		}
		if request.Header.Get("X-ClickHouse-User") != "reader" || request.Header.Get("X-ClickHouse-Key") != password || strings.Contains(request.RequestURI, password) {
			t.Error("expected ClickHouse credentials in headers only")
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}
		sql := string(body)
		if params.Get("param_services") != "['checkout']" || params.Get("param_start") != "1000000001" || params.Get("param_end") != "9000000000" {
			t.Error("wrong service or time parameters")
		}
		for _, required := range []string{"FROM otel_traces", "ServiceName IN {services:Array(String)}", "Timestamp >= fromUnixTimestamp64Nano({start:Int64})", "Timestamp < fromUnixTimestamp64Nano({end:Int64})", "LIMIT "} {
			if !strings.Contains(sql, required) {
				t.Errorf("missing %q in query", required)
			}
		}
		if strings.Contains(sql, "checkout") || strings.Contains(sql, operation) || strings.Contains(sql, password) {
			t.Error("query text includes a parameter value or credential")
		}
		switch {
		case strings.Contains(sql, "StatusCode IN ('Error', 'STATUS_CODE_ERROR')"):
			io.WriteString(writer, `{"data":[{"service":"checkout","operation":"charge","count":2,"first":"1970-01-01T00:00:02Z","last":"1970-01-01T00:00:03Z","messages":["timeout"]}]}`)
		case strings.Contains(sql, "quantiles"):
			io.WriteString(writer, `{"data":[{"service":"checkout","operation":"charge","count":"8","p50_ns":100,"p95_ns":300,"p99_ns":450}]}`)
		case strings.Contains(sql, "SpanName = {operation:String}") && params.Get("param_operation") == operation:
			io.WriteString(writer, `{"data":[{"service":"checkout","operation":"GET /customer's order","time":"1970-01-01T00:00:04.000000001Z","duration_ns":"210","status":"Error","message":"timeout","trace_id":"abc","span_attributes":{"http.method":"GET"},"resource_attributes":{"version":"v3"}}]}`)
		default:
			t.Error("unexpected query")
		}
	}))
	defer endpoint.Close()
	reader := traces.Reader{Config: &config.TelemetryRead{URL: endpoint.URL, User: "reader", DatabaseEnv: "DB", PasswordEnv: "PASS"}}
	window := traces.Window{Start: time.Unix(1, 1), End: time.Unix(9, 0)}
	services := []string{"checkout"}
	failures, err := reader.Errors(t.Context(), services, window)
	if err != nil || failures.Window != window || len(failures.Rows) != 1 {
		t.Fatalf("error groups: %+v, %v", failures, err)
	}
	if row := failures.Rows[0]; row.Service != "checkout" || row.Operation != "charge" || row.Count != "2" || row.First.Unix() != 2 || row.Last.Unix() != 3 || len(row.Messages) != 1 || row.Messages[0] != "timeout" {
		t.Errorf("errors: %+v", row)
	}
	latency, err := reader.Latency(t.Context(), services, window)
	if err != nil || latency.Window != window || len(latency.Rows) != 1 {
		t.Fatalf("latency groups: %+v, %v", latency, err)
	}
	if row := latency.Rows[0]; row.Service != "checkout" || row.Count != "8" || row.P50 != 100 || row.P95 != 300 || row.P99 != 450 {
		t.Errorf("latency: %+v", row)
	}
	samples, err := reader.Samples(t.Context(), services, window, operation)
	if err != nil || samples.Window != window || len(samples.Rows) != 1 {
		t.Fatalf("samples: %+v, %v", samples, err)
	}
	if span := samples.Rows[0]; span.Service != "checkout" || span.Operation != operation || span.Time.UnixNano() != 4000000001 || span.DurationNS != "210" || span.TraceID != "abc" || span.Status != "Error" || span.SpanAttributes["http.method"] != "GET" || span.ResourceAttributes["version"] != "v3" {
		t.Errorf("sample: %+v", span)
	}
}

func TestMissingTelemetrySettingsMakeNoRequest(t *testing.T) {
	endpoint := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("contacted ClickHouse without a mapping or settings")
	}))
	defer endpoint.Close()
	window := traces.Window{Start: time.Unix(1, 0), End: time.Unix(9, 0)}
	var reader traces.Reader
	check := func(services []string, reason string) {
		t.Helper()
		_, err := reader.Errors(t.Context(), services, window)
		if err == nil || !strings.Contains(err.Error(), reason) || strings.Contains(err.Error(), "secret") {
			t.Errorf("expected reason naming %s, got %v", reason, err)
		}
	}
	services := []string{"checkout"}
	check(services, "telemetry_read")
	reader.Config = &config.TelemetryRead{URL: endpoint.URL, User: "reader", DatabaseEnv: "DB", PasswordEnv: "PASS"}
	t.Setenv("DB", "applications")
	t.Setenv("PASS", "secret")
	check(nil, "telemetry_services")
	t.Setenv("DB", "")
	check(services, "DB")
	t.Setenv("DB", "applications")
	t.Setenv("PASS", "")
	check(services, "PASS")
}

func TestUnrepresentableWindowsNeverReachClickHouse(t *testing.T) {
	t.Setenv("DB", "applications")
	t.Setenv("PASS", "secret")
	endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		params := request.URL.Query()
		t.Errorf("unexpected query from %s to %s", params.Get("param_start"), params.Get("param_end"))
		fmt.Fprint(writer, `{"data":[]}`)
	}))
	defer endpoint.Close()
	reader := traces.Reader{Config: &config.TelemetryRead{URL: endpoint.URL, User: "reader", DatabaseEnv: "DB", PasswordEnv: "PASS"}}
	first := time.Unix(0, math.MinInt64).UTC()
	last := time.Unix(0, math.MaxInt64).UTC()
	for _, window := range []traces.Window{
		{Start: first.Add(-time.Nanosecond), End: first},
		{Start: last, End: last.Add(time.Nanosecond)},
	} {
		_, err := reader.Latency(t.Context(), []string{"checkout"}, window)
		if err == nil || !strings.Contains(err.Error(), first.Format(time.RFC3339Nano)) || !strings.Contains(err.Error(), last.Format(time.RFC3339Nano)) {
			t.Errorf("window %+v: expected refusal naming both bounds, got %v", window, err)
		}
	}
}

func TestClickHouseFailuresDoNotExposeCredentials(t *testing.T) {
	t.Setenv("DB", "applications")
	t.Setenv("PASS", "secret")
	endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/redirect" {
			http.Redirect(writer, request, "/", http.StatusTemporaryRedirect)
			return
		}
		writer.WriteHeader(http.StatusForbidden)
		fmt.Fprint(writer, request.Header.Get("X-ClickHouse-Key"))
	}))
	defer endpoint.Close()
	reader := traces.Reader{Config: &config.TelemetryRead{URL: endpoint.URL, User: "reader", DatabaseEnv: "DB", PasswordEnv: "PASS"}}
	check := func(reason string) {
		t.Helper()
		_, err := reader.Latency(t.Context(), []string{"checkout"}, traces.Window{Start: time.Unix(1, 0), End: time.Unix(9, 0)})
		if err == nil || !strings.Contains(err.Error(), reason) || strings.Contains(err.Error(), "secret") {
			t.Errorf("expected a safe reason with %s, got %v", reason, err)
		}
	}
	check("403")
	reader.Config.URL += "/redirect"
	check("307")
	endpoint.Close()
	check("reach ClickHouse")
}
