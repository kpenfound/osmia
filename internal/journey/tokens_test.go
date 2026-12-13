package journey

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type exportedSpan struct {
	name  string
	attrs map[string]string
}

func (w *outside) spans() []exportedSpan {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []exportedSpan
	seen := map[string]bool{}
	for _, post := range w.posts["/otel/v1/traces"] {
		resources, _ := post["resourceSpans"].([]any)
		for _, resource := range resources {
			scopes, _ := resource.(map[string]any)["scopeSpans"].([]any)
			for _, scope := range scopes {
				spans, _ := scope.(map[string]any)["spans"].([]any)
				for _, raw := range spans {
					s := raw.(map[string]any)
					spanID := s["spanId"].(string)
					if seen[spanID] {
						continue
					}
					seen[spanID] = true
					span := exportedSpan{name: s["name"].(string), attrs: map[string]string{}}
					attributes, _ := s["attributes"].([]any)
					for _, a := range attributes {
						a := a.(map[string]any)
						span.attrs[a["key"].(string)] = a["value"].(map[string]any)["stringValue"].(string)
					}
					out = append(out, span)
				}
			}
		}
	}
	return out
}

var turnSpans = map[string]bool{"osmia.turn": true, "osmia.turn-retry": true, "osmia.turn-failed": true, "osmia.turn-limited": true, "osmia.turn-fallback": true}

func (w *outside) turnSpansOf(turnType string) []exportedSpan {
	var out []exportedSpan
	for _, s := range w.spans() {
		if turnSpans[s.name] && s.attrs["osmia.type"] == turnType {
			out = append(out, s)
		}
	}
	return out
}

func spanNames(spans []exportedSpan) string {
	var names []string
	for _, s := range spans {
		names = append(names, s.name)
	}
	return strings.Join(names, ", ")
}

func tokens(input, cacheRead, cacheWrite, output int64) *store.Usage {
	return &store.Usage{Input: input, CacheRead: cacheRead, CacheWrite: cacheWrite, Output: output}
}

func wantTokens(t *testing.T, s exportedSpan, sessions, unreported int, counts *store.Usage) {
	t.Helper()
	want := map[string]string{"osmia.tokens_sessions": strconv.Itoa(sessions), "osmia.tokens_unreported": strconv.Itoa(unreported), "osmia.tokens_known": strconv.FormatBool(sessions > 0 && unreported == 0)}
	countKeys := []string{"osmia.tokens_total", "osmia.tokens_input", "osmia.tokens_cache_read", "osmia.tokens_cache_write", "osmia.tokens_output"}
	if counts != nil {
		for i, n := range []int64{counts.Total(), counts.Input, counts.CacheRead, counts.CacheWrite, counts.Output} {
			want[countKeys[i]] = strconv.FormatInt(n, 10)
		}
	}
	for key, value := range want {
		if s.attrs[key] != value {
			t.Errorf("%s has %s = %q, want %q: %v", s.name, key, s.attrs[key], value, s.attrs)
		}
	}
	if counts == nil {
		for _, key := range countKeys {
			if value, ok := s.attrs[key]; ok {
				t.Errorf("%s, none of whose sessions reported usage, has %s = %q", s.name, key, value)
			}
		}
	}
}

func wantNo(t *testing.T, s exportedSpan, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if value, ok := s.attrs[key]; ok {
			t.Errorf("%s has %s = %q, want none", s.name, key, value)
		}
	}
}

func sumTokens(t *testing.T, spans []exportedSpan, key string) int64 {
	t.Helper()
	var sum int64
	for _, s := range spans {
		if value, ok := s.attrs[key]; ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("%s has %s = %q", s.name, key, value)
			}
			sum += n
		}
	}
	return sum
}

func pause(t *testing.T, url string) {
	req, err := http.NewRequest(http.MethodPut, url+server.Prefix+"/pause", nil)
	if err != nil {
		t.Error(err)
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("pausing the factory = %d", resp.StatusCode)
	}
}

var turnTotals = []string{"osmia.turn_tokens_total", "osmia.turn_tokens_unreported", "osmia.turn_tokens_known"}

func TestATurnThatFallsBackAndThenReachesALimitReportsEachSessionsTokensOnceAcrossARestart(t *testing.T) {
	collector := newOutside(t)
	tune := func(c *config.Config) {
		c.Telemetry.Endpoint = collector.server.URL + "/otel"
		c.Profiles["default"] = config.Profile{Agent: "claude", Model: "primary", Fallback: "backup"}
		c.Profiles["backup"] = config.Profile{Agent: "claude", Model: "backup"}
	}
	f := newFactory(t, tune)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	onPrimary, onBackup, zero := tokens(1200, 30000, 4000, 900), tokens(700, 0, 2500, 300), tokens(0, 0, 0, 0)
	var drafts atomic.Int32
	before := f.url
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		if n := drafts.Add(1); n <= 2 {
			if n == 2 {
				pause(t, before)
			}
			return "", &turns.Limited{Profile: req.Turn.Role, Until: time.Now().Add(time.Second), Why: "the usage limit was reached"}
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))}})
		return "Drafted.", nil
	})
	var reported atomic.Int32
	f.agents.reports("draft", func(req turns.Request) (*store.Usage, float64) {
		switch reported.Add(1) {
		case 1:
			return onPrimary, 0.5
		case 2:
			return onBackup, 0.25
		}
		return zero, 0
	})
	f.handIn("uploads-fallback-limit")
	f.eventually("the draft turn waiting for its fallback's limit to lift in a paused factory", func(b server.Board) bool {
		return b.Paused && len(b.Turns) == 1 && b.Turns[0].State == "queued" && !b.Turns[0].NotBefore.IsZero()
	})
	f.stop()
	if ran := drafts.Load(); ran != 2 {
		t.Fatalf("%d draft sessions ran before the restart, want the limited one and its fallback", ran)
	}
	f.start(journeyConfig(tune))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("ratify")
	var spans []exportedSpan
	f.eventually("the draft turn's spans exported", func(server.Board) bool {
		spans = collector.turnSpansOf("draft")
		return len(spans) >= 3
	})
	if spanNames(spans) != "osmia.turn-fallback, osmia.turn-limited, osmia.turn" {
		t.Fatalf("the draft turn exported %s, want its fallback, its limit and its end", spanNames(spans))
	}
	fallback, limited, ended := spans[0], spans[1], spans[2]
	for _, key := range []string{"osmia.turn", "osmia.type", "osmia.role"} {
		if fallback.attrs[key] == "" || fallback.attrs[key] != limited.attrs[key] || fallback.attrs[key] != ended.attrs[key] {
			t.Errorf("the turn spans disagree on %s: %q, %q, %q", key, fallback.attrs[key], limited.attrs[key], ended.attrs[key])
		}
	}
	want := map[string]string{"osmia.attempt": "1", "osmia.profile": "default", "osmia.model": "primary", "osmia.agent": "scripted", "osmia.client": fleet.LocalClient}
	for key, value := range want {
		if fallback.attrs[key] != value {
			t.Errorf("osmia.turn-fallback has %s = %q, want %q", key, fallback.attrs[key], value)
		}
	}
	wantNo(t, fallback, "osmia.cost_usd", "osmia.cost_known", "osmia.outcome", "osmia.wait_ms")
	wantTokens(t, fallback, 1, 0, onPrimary)
	if limited.attrs["osmia.attempt"] != "0" || limited.attrs["osmia.profile"] != "backup" || limited.attrs["osmia.model"] != "backup" {
		t.Errorf("osmia.turn-limited has attempt %q on %s/%s, want attempt 0 on the fallback profile backup", limited.attrs["osmia.attempt"], limited.attrs["osmia.profile"], limited.attrs["osmia.model"])
	}
	if limited.attrs["osmia.outcome"] != "queued" {
		t.Errorf("osmia.turn-limited lost its outcome: %v", limited.attrs)
	}
	for _, span := range []exportedSpan{limited, ended} {
		if span.attrs["osmia.cost_known"] != "true" || span.attrs["osmia.cost_usd"] != "0.75" {
			t.Errorf("%s: want the cost of both limited sessions exactly once, got %v", span.name, span.attrs)
		}
	}
	wantTokens(t, limited, 1, 0, onBackup)
	if ended.attrs["osmia.attempt"] != "1" || ended.attrs["osmia.profile"] != "default" {
		t.Errorf("osmia.turn has attempt %q on profile %q, want the reused attempt 1 on default", ended.attrs["osmia.attempt"], ended.attrs["osmia.profile"])
	}
	wantTokens(t, ended, 1, 0, zero)
	for _, s := range []exportedSpan{fallback, limited} {
		wantNo(t, s, turnTotals...)
	}
	limitedTotal := onPrimary.Add(*onBackup).Total()
	if got := ended.attrs["osmia.turn_tokens_total"]; got != strconv.FormatInt(limitedTotal, 10) {
		t.Errorf("osmia.turn has turn_tokens_total %q, want %d over every session of the turn", got, limitedTotal)
	}
	if ended.attrs["osmia.turn_tokens_unreported"] != "0" || ended.attrs["osmia.turn_tokens_known"] != "true" {
		t.Errorf("osmia.turn has turn_tokens_unreported %q and turn_tokens_known %q", ended.attrs["osmia.turn_tokens_unreported"], ended.attrs["osmia.turn_tokens_known"])
	}
	if sum := sumTokens(t, spans, "osmia.tokens_total"); sum != limitedTotal {
		t.Errorf("the draft turn's spans sum to %d tokens, want the %d its sessions reported", sum, limitedTotal)
	}
}

func retriedDraft(f *factory) {
	var drafts, reported atomic.Int32
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		switch drafts.Add(1) {
		case 1:
			return "", errors.New("the session ended in error: error_during_execution")
		case 2:
			return "I stopped before drafting.", nil
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))}})
		return "Drafted.", nil
	})
	f.agents.reports("draft", func(req turns.Request) (*store.Usage, float64) {
		switch reported.Add(1) {
		case 1:
			return tokens(500, 8000, 1000, 250), 0
		case 2:
			return tokens(100, 2000, 0, 50), 0
		}
		return nil, 0
	})
}

func tokenAttributes(s exportedSpan) map[string]string {
	out := map[string]string{"span": s.name, "attempt": s.attrs["osmia.attempt"]}
	for key, value := range s.attrs {
		if strings.HasPrefix(key, "osmia.tokens_") || strings.HasPrefix(key, "osmia.turn_tokens_") {
			out[key] = value
		}
	}
	return out
}

func TestASessionOnAClientReportsTheSameTokensAsOnTheServiceAndNamesTheClient(t *testing.T) {
	run := func(remote bool) []exportedSpan {
		collector := newOutside(t)
		none := 0
		f := newFactory(t, func(c *config.Config) {
			c.Telemetry.Endpoint = collector.server.URL + "/otel"
			c.Budget.Retries = 2
			if remote {
				c.Capacity.LocalSlots = &none
			}
		})
		f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
		retriedDraft(f)
		if remote {
			ctx, stop := context.WithCancel(context.Background())
			done := make(chan error, 1)
			worker := &fleet.Worker{Server: f.url, Name: "workshop", Slots: 1, Sandbox: "confined", Root: t.TempDir(), Sessions: f.agents, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			go func() { done <- worker.Run(ctx) }()
			t.Cleanup(func() { stop(); <-done })
		}
		f.handIn(fmt.Sprintf("uploads-tokens-%t", remote))
		f.card("ratify")
		var spans []exportedSpan
		f.eventually("the draft turn's spans exported", func(server.Board) bool {
			spans = collector.turnSpansOf("draft")
			return len(spans) >= 3
		})
		return spans
	}
	local, remote := run(false), run(true)
	if spanNames(remote) != "osmia.turn-retry, osmia.turn-retry, osmia.turn" {
		t.Fatalf("the remote draft turn exported %s, want two retries and its end", spanNames(remote))
	}
	for i := range remote {
		if remote[i].attrs["osmia.cost_known"] != "false" || remote[i].attrs["osmia.cost_usd"] != "0" {
			t.Errorf("%s: want unknown cost, got %v", remote[i].name, remote[i].attrs)
		}
		if remote[i].attrs["osmia.client"] != "workshop" {
			t.Errorf("%s names the client %q, want workshop", remote[i].name, remote[i].attrs["osmia.client"])
		}
		if i >= len(local) || !maps.Equal(tokenAttributes(local[i]), tokenAttributes(remote[i])) {
			var want map[string]string
			if i < len(local) {
				want = tokenAttributes(local[i])
			}
			t.Errorf("the remote %s reports %v, the same span run locally %v", remote[i].name, tokenAttributes(remote[i]), want)
		}
	}
	errored, unrecorded, ended := remote[0], remote[1], remote[2]
	wantTokens(t, errored, 1, 0, tokens(500, 8000, 1000, 250))
	wantTokens(t, unrecorded, 1, 0, tokens(100, 2000, 0, 50))
	wantTokens(t, ended, 1, 1, nil)
	wantNo(t, errored, turnTotals...)
	wantNo(t, unrecorded, turnTotals...)
	if ended.attrs["osmia.turn_tokens_total"] != "11900" || ended.attrs["osmia.turn_tokens_unreported"] != "1" || ended.attrs["osmia.turn_tokens_known"] != "false" {
		t.Errorf("the ending span's turn totals: %v", tokenAttributes(ended))
	}
}
