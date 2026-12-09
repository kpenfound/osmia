// Package telemetry exports the factory's history as OpenTelemetry spans to
// a collector the owner runs. A span is named osmia.<row kind>. Its
// attributes are the row's scope and actor and every scalar field of the
// row's body, each under osmia.<field>. A row whose body has a started time
// spans from then to the row's own time. It follows the history stream from where it
// last stopped, so the state core never calls it and an unreachable
// collector delays nothing.
package telemetry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/store"
)

const cursorSetting = "telemetry-cursor"

// Exporter sends history rows to an OTLP/HTTP endpoint as spans.
type Exporter struct {
	Store *store.Store
	// Endpoint is the collector's base URL; spans go to <Endpoint>/v1/traces.
	Endpoint string
	HTTP     *http.Client
	Log      *slog.Logger
	Every    time.Duration
}

type attribute struct {
	Key   string `json:"key"`
	Value struct {
		StringValue string `json:"stringValue"`
	} `json:"value"`
}

func attr(key, value string) attribute {
	a := attribute{Key: key}
	a.Value.StringValue = value
	return a
}

type span struct {
	TraceID           string      `json:"traceId"`
	SpanID            string      `json:"spanId"`
	Name              string      `json:"name"`
	Kind              int         `json:"kind"`
	StartTimeUnixNano string      `json:"startTimeUnixNano"`
	EndTimeUnixNano   string      `json:"endTimeUnixNano"`
	Attributes        []attribute `json:"attributes"`
}

func id(seed string, bytes int) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:bytes])
}

// TraceID is the trace a workstream's spans belong to. A row outside any
// workstream belongs to its workgroup's or project's trace.
func TraceID(e store.Event) string {
	return id("trace:"+firstNonEmpty(e.Workstream, e.Workgroup, e.Project, "factory"), 16)
}

// Traceparent is the W3C trace header for a call made on behalf of a
// workstream, or of a project when there is no workstream. A service that
// receives it records its own spans in that trace.
func Traceparent(workstream, project string) string {
	return "00-" + TraceID(store.Event{Workstream: workstream, Project: project}) + "-" + id("span:outside", 8) + "-01"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func toSpan(e store.Event) span {
	start := e.At
	var body struct {
		Started time.Time `json:"started"`
	}
	if json.Unmarshal(e.Body, &body) == nil && !body.Started.IsZero() && body.Started.Before(e.At) {
		start = body.Started
	}
	nanos := func(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }
	s := span{TraceID: TraceID(e), SpanID: id(fmt.Sprintf("span:%d", e.Seq), 8), Name: "osmia." + e.Kind, Kind: 1, StartTimeUnixNano: nanos(start), EndTimeUnixNano: nanos(e.At)}
	var fields map[string]any
	if json.Unmarshal(e.Body, &fields) == nil {
		for key, value := range fields {
			switch v := value.(type) {
			case string:
				if v != "" && key != "started" && len(v) <= 512 {
					s.Attributes = append(s.Attributes, attr("osmia."+key, v))
				}
			case float64:
				s.Attributes = append(s.Attributes, attr("osmia."+key, strconv.FormatFloat(v, 'f', -1, 64)))
			case bool:
				s.Attributes = append(s.Attributes, attr("osmia."+key, strconv.FormatBool(v)))
			}
		}
	}
	for key, value := range map[string]string{"osmia.project": e.Project, "osmia.workgroup": e.Workgroup, "osmia.workstream": e.Workstream, "osmia.subject": e.Subject, "osmia.actor": e.Actor, "osmia.summary": e.Summary} {
		if value != "" {
			s.Attributes = append(s.Attributes, attr(key, value))
		}
	}
	return s
}

func (x *Exporter) send(ctx context.Context, events []store.Event) error {
	spans := make([]span, len(events))
	for i, e := range events {
		spans[i] = toSpan(e)
	}
	payload, err := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": []attribute{attr("service.name", "osmia")}},
		"scopeSpans": []any{map[string]any{"scope": map[string]string{"name": "osmia"}, "spans": spans}},
	}}})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(x.Endpoint, "/")+"/v1/traces", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := x.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the collector answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// Pass exports the history rows written since the last exported one. Rows
// are exported in order, and the position moves only past rows the collector
// accepted. A position beyond every row ever numbered belongs to a store
// whose rows were numbered again from a lower number: every row it holds is
// exported, and later rows are numbered past that position.
func (x *Exporter) Pass(ctx context.Context) error {
	for {
		var events []store.Event
		var cursor, last int64
		err := x.Store.View(ctx, func(r *store.Reader) error {
			value, err := r.Setting(cursorSetting)
			if err != nil {
				return err
			}
			cursor, _ = strconv.ParseInt(value, 10, 64)
			if last, err = r.LastSeq(); err != nil {
				return err
			}
			events, err = r.HistoryAfter(cursor, 200)
			return err
		})
		if err != nil {
			return err
		}
		if cursor > last {
			if err := x.Store.Update(ctx, func(tx *store.Tx) error {
				if err := tx.SkipSeq(cursor); err != nil {
					return err
				}
				return tx.SetSetting(cursorSetting, "0")
			}); err != nil {
				return err
			}
			continue
		}
		if len(events) == 0 {
			return nil
		}
		if err := x.send(ctx, events); err != nil {
			return err
		}
		last = events[len(events)-1].Seq
		if err := x.Store.Update(ctx, func(tx *store.Tx) error { return tx.SetSetting(cursorSetting, strconv.FormatInt(last, 10)) }); err != nil {
			return err
		}
	}
}

// Run exports history until the context ends. With no endpoint it returns at
// once.
func (x *Exporter) Run(ctx context.Context) {
	if x.Endpoint == "" {
		return
	}
	if x.Every <= 0 {
		x.Every = 10 * time.Second
	}
	tick := time.NewTicker(x.Every)
	defer tick.Stop()
	failing := false
	for {
		if err := x.Pass(ctx); err != nil && ctx.Err() == nil {
			if !failing {
				x.Log.Warn("telemetry is not being exported", "error", err.Error())
			}
			failing = true
		} else {
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
