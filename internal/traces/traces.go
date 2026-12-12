// Package traces reads a project's application spans from ClickHouse.
package traces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
)

// Reader uses the service's environment at the time of each read. Its errors
// are safe to report to a session and record in the activity feed.
type Reader struct {
	Config *config.TelemetryRead
}

// Window includes spans starting at or after Start and before End.
type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// ErrWindowRange means a bound cannot be expressed in signed Unix nanoseconds.
var ErrWindowRange = fmt.Errorf("telemetry start and end must both be in the range %s through %s",
	time.Unix(0, math.MinInt64).UTC().Format(time.RFC3339Nano),
	time.Unix(0, math.MaxInt64).UTC().Format(time.RFC3339Nano))

// Result pairs the returned rows with the window the query covered.
type Result[Row any] struct {
	Window Window `json:"window"`
	Rows   []Row  `json:"rows"`
}

// Errors describes the errors of one operation on one service.
type Errors struct {
	Service   string      `json:"service"`
	Operation string      `json:"operation"`
	Count     json.Number `json:"count"`
	First     time.Time   `json:"first"`
	Last      time.Time   `json:"last"`
	Messages  []string    `json:"messages"`
}

// Latency gives duration percentiles in nanoseconds for one operation.
type Latency struct {
	Service   string      `json:"service"`
	Operation string      `json:"operation"`
	Count     json.Number `json:"count"`
	P50       float64     `json:"p50_ns"`
	P95       float64     `json:"p95_ns"`
	P99       float64     `json:"p99_ns"`
}

// Span is one observation of an operation.
type Span struct {
	Service            string            `json:"service"`
	Operation          string            `json:"operation"`
	Time               time.Time         `json:"time"`
	DurationNS         json.Number       `json:"duration_ns"`
	Status             string            `json:"status"`
	Message            string            `json:"message"`
	TraceID            string            `json:"trace_id"`
	SpanID             string            `json:"span_id"`
	Kind               string            `json:"kind"`
	SpanAttributes     map[string]string `json:"span_attributes"`
	ResourceAttributes map[string]string `json:"resource_attributes"`
}

const scope = `
FROM otel_traces
WHERE ServiceName IN {services:Array(String)}
  AND Timestamp >= fromUnixTimestamp64Nano({start:Int64})
  AND Timestamp < fromUnixTimestamp64Nano({end:Int64})`

// Errors returns the operations with the most errors and up to ten distinct
// status messages for each.
func (reader Reader) Errors(ctx context.Context, services []string, window Window) (Result[Errors], error) {
	const sql = `SELECT ServiceName AS service, SpanName AS operation, count() AS count,
  concat(replaceOne(toString(min(Timestamp), 'UTC'), ' ', 'T'), 'Z') AS first,
  concat(replaceOne(toString(max(Timestamp), 'UTC'), ' ', 'T'), 'Z') AS last,
  groupUniqArray(10)(StatusMessage) AS messages` + scope + `
  AND StatusCode IN ('Error', 'STATUS_CODE_ERROR')
GROUP BY ServiceName, SpanName ORDER BY count DESC LIMIT 100 FORMAT JSON`
	return query[Errors](ctx, reader, services, window, sql, url.Values{})
}

// Latency returns the operations with the longest 95th percentile duration.
func (reader Reader) Latency(ctx context.Context, services []string, window Window) (Result[Latency], error) {
	const sql = `WITH quantiles(0.5, 0.95, 0.99)(Duration) AS durations
SELECT ServiceName AS service, SpanName AS operation, count() AS count,
  durations[1] AS p50_ns, durations[2] AS p95_ns, durations[3] AS p99_ns` + scope + `
GROUP BY ServiceName, SpanName ORDER BY p95_ns DESC LIMIT 100 FORMAT JSON`
	return query[Latency](ctx, reader, services, window, sql, url.Values{})
}

// Samples returns the most recent spans of the named operation.
func (reader Reader) Samples(ctx context.Context, services []string, window Window, operation string) (Result[Span], error) {
	const sql = `SELECT ServiceName AS service, SpanName AS operation,
  concat(replaceOne(toString(Timestamp, 'UTC'), ' ', 'T'), 'Z') AS time,
  Duration AS duration_ns, StatusCode AS status, StatusMessage AS message,
  TraceId AS trace_id, SpanId AS span_id, SpanKind AS kind,
  SpanAttributes AS span_attributes, ResourceAttributes AS resource_attributes` + scope + `
  AND SpanName = {operation:String}
ORDER BY Timestamp DESC LIMIT 20 FORMAT JSON`
	return query[Span](ctx, reader, services, window, sql, url.Values{"param_operation": {escape.Replace(operation)}})
}

// Available checks the local prerequisites without contacting ClickHouse.
func (reader Reader) Available(services []string) error {
	_, _, err := reader.credentials(services)
	return err
}

func (reader Reader) credentials(services []string) (database, password string, err error) {
	if reader.Config == nil {
		return "", "", errors.New("[telemetry_read] is not configured")
	}
	if len(services) == 0 {
		return "", "", errors.New("the project has no telemetry_services mapping")
	}
	database = os.Getenv(reader.Config.DatabaseEnv)
	if database == "" {
		return "", "", fmt.Errorf("telemetry_read.database_env: %s is unset", reader.Config.DatabaseEnv)
	}
	password = os.Getenv(reader.Config.PasswordEnv)
	if password == "" {
		return "", "", fmt.Errorf("telemetry_read.password_env: %s is unset", reader.Config.PasswordEnv)
	}
	return database, password, nil
}

var client = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var escape = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`, "\x00", `\0`)

func query[Row any](ctx context.Context, reader Reader, services []string, window Window, sql string, params url.Values) (Result[Row], error) {
	var result Result[Row]
	database, password, err := reader.credentials(services)
	if err != nil {
		return result, err
	}
	start, end := window.Start.UnixNano(), window.End.UnixNano()
	queried := Window{
		Start: time.Unix(0, start).In(window.Start.Location()),
		End:   time.Unix(0, end).In(window.End.Location()),
	}
	if !queried.Start.Equal(window.Start) || !queried.End.Equal(window.End) {
		return result, ErrWindowRange
	}
	if start >= end {
		return result, errors.New("the telemetry window must start before it ends")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, reader.Config.URL, strings.NewReader(sql))
	if err != nil {
		return result, errors.New("invalid telemetry_read.url")
	}
	names := make([]string, len(services))
	for index, name := range services {
		names[index] = "'" + strings.ReplaceAll(escape.Replace(name), "'", `\'`) + "'"
	}
	params.Set("database", database)
	params.Set("readonly", "1")
	params.Set("param_services", "["+strings.Join(names, ",")+"]")
	params.Set("param_start", strconv.FormatInt(start, 10))
	params.Set("param_end", strconv.FormatInt(end, 10))
	request.URL.RawQuery = params.Encode()
	request.Header.Set("X-ClickHouse-User", reader.Config.User)
	request.Header.Set("X-ClickHouse-Key", password)
	response, err := client.Do(request)
	if err != nil {
		return result, errors.New("could not reach ClickHouse")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result, fmt.Errorf("ClickHouse refused the query (HTTP %d)", response.StatusCode)
	}
	var reply struct {
		Data      []Row  `json:"data"`
		Exception string `json:"exception"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&reply); err != nil || reply.Data == nil || reply.Exception != "" {
		return result, errors.New("ClickHouse did not return a complete result")
	}
	result.Window = queried
	result.Rows = reply.Data
	return result, nil
}
