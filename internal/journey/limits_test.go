package journey

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestATurnWhoseProfileHasNoCapacityRunsOnItsFallback(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.Profiles["default"] = config.Profile{Agent: "claude", Model: "primary", Fallback: "backup"}
		c.Profiles["backup"] = config.Profile{Agent: "claude", Model: "backup"}
	})
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var refused, onBackup atomic.Int32
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if req.Profile.Model == "primary" {
			refused.Add(1)
			return "", &turns.Limited{Profile: "default", Until: time.Now().Add(time.Hour), Why: "the usage limit was reached"}
		}
		onBackup.Add(1)
		if !strings.Contains(req.Prompt, "fallback profile backup") {
			t.Errorf("the fallback session was not told why it runs:\n%.300s", req.Prompt)
		}
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("built by "+req.Turn.Thread+"\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote a file."})
		return "Done.", nil
	})
	f.handIn("uploads-fallback")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	if refused.Load() != 2 || onBackup.Load() != 2 {
		t.Fatalf("the primary profile was tried %d times and the fallback ran %d sessions for two units", refused.Load(), onBackup.Load())
	}
}

func TestATurnWithNoFallbackWaitsForTheLimitWithoutSpendingRetries(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 0 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		return "", &turns.Limited{Profile: "default", Until: time.Now().Add(time.Hour), Why: "the usage limit was reached"}
	})
	f.handIn("uploads-limited")
	board := f.eventually("the draft turn waiting for the limit to lift", func(b server.Board) bool {
		return len(b.Turns) == 1 && b.Turns[0].State == "queued" && !b.Turns[0].NotBefore.IsZero()
	})
	if wait := time.Until(board.Turns[0].NotBefore); wait < 50*time.Minute {
		t.Fatalf("the turn waits %s for a limit that lifts in an hour", wait)
	}
	time.Sleep(200 * time.Millisecond)
	if ran := len(f.agents.turnsOf("draft")); ran != 1 {
		t.Fatalf("the limited turn started %d times before its limit lifted", ran)
	}
	if open := f.board().Decisions; len(open) != 0 {
		t.Fatalf("a limit opened a %s decision although the turn only has to wait", open[0].Kind)
	}
}

func TestATurnStaysQueuedUntilAMachineHasAFreeSlot(t *testing.T) {
	debateCapacityWait(t, false)
}

func TestAPausedFactoryEndsItsObservedCapacityWait(t *testing.T) {
	debateCapacityWait(t, true)
}

func debateCapacityWait(t *testing.T, pause bool) {
	t.Helper()
	one := 1
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Capacity.LocalSlots, c.Shed.Committee = &one, 2
		c.Telemetry.Endpoint = collector.endpoint
	})
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.mu.Lock()
	debate := f.agents.scripts["debate"]
	f.agents.mu.Unlock()
	entered, held := make(chan struct{}, 2), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	f.agents.on("debate", func(t *testing.T, req turns.Request) (string, error) {
		entered <- struct{}{}
		<-held
		return debate(t, req)
	})
	group, stream := f.handIn("uploads-slots")
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no committee member's session started")
	}
	var queued string
	f.eventually("one debate running and one queued", func(b server.Board) bool {
		var running, waiting int
		for _, turn := range b.Turns {
			if turn.Type != "debate" {
				continue
			}
			switch turn.State {
			case store.TurnRunning:
				running++
			case store.TurnQueued:
				waiting++
				queued = turn.ID
			}
		}
		return running == 1 && waiting == 1
	})
	if clients := string(f.request(http.MethodGet, "/clients", nil, http.StatusOK)); !strings.Contains(clients, `"limit":1`) {
		t.Fatalf("the client list: %s", clients)
	}

	want := map[string]string{
		"project": f.project, "workgroup": group, "workstream": stream, "subject": stream, "turn": queued,
		"type": "debate", "role": "committee",
		"coverage": "complete", "timing_bounds": "interval", "timing_version": "1",
		"cause": "global-capacity", "outcome": "dispatched",
	}
	if pause {
		f.request(http.MethodPut, "/pause", nil, http.StatusOK)
		want["outcome"], want["coverage"] = "paused", "partial"
		f.timingSpans(collector, "scheduler-wait", map[string]string{"turn": queued}, 1)
	}
	release()
	var resuming time.Time
	if pause {
		f.eventually("the first debate finished while the next is paused", func(b server.Board) bool {
			return b.Paused && len(b.Turns) == 1 && b.Turns[0].ID == queued && b.Turns[0].State == "queued"
		})
		resuming = f.now()
		f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	}
	f.card("ratify")
	if ran := len(f.agents.turnsOf("debate")); ran != 2 {
		t.Fatalf("%d committee members debated once the slot was free, want 2", ran)
	}
	waits := f.timingSpans(collector, "scheduler-wait", map[string]string{"turn": queued, "outcome": want["outcome"]}, 1)
	if len(waits) != 1 || !maps.Equal(waits[0].fields(), want) {
		t.Fatalf("scheduler wait = %+v, want one span with %v", waits, want)
	}
	start, startErr := strconv.ParseInt(waits[0].StartTimeUnixNano, 10, 64)
	end, endErr := strconv.ParseInt(waits[0].EndTimeUnixNano, 10, 64)
	if startErr != nil || endErr != nil || end < start || !pause && end == start {
		t.Fatalf("scheduler wait has invalid bounds %q to %q", waits[0].StartTimeUnixNano, waits[0].EndTimeUnixNano)
	}
	var intervals []store.Event
	for _, event := range f.telemetryHistory(stream, "scheduler-wait") {
		if timing, ok := event.Timing(); ok && timing.Turn == queued {
			if pause && timing.Fields["outcome"] != "paused" {
				if timing.Start.Before(resuming) {
					t.Errorf("capacity observation started during pause: %+v", timing)
				}
				continue
			}
			if timing.Start.UnixNano() != start || timing.End.UnixNano() != end {
				t.Fatalf("stored timing = %+v, want exported boundaries %d to %d", timing, start, end)
			}
			intervals = append(intervals, event)
		}
	}
	if len(intervals) != 1 || historySpanID(intervals[0].Seq) != waits[0].SpanID {
		t.Fatalf("stored scheduler waits = %+v, want the row for span %s", intervals, waits[0].SpanID)
	}
}

func TestASessionThatRunsPastItsTimeoutIsStoppedAndRetried(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.Profiles["default"] = config.Profile{Agent: "claude", Timeout: config.Duration(100 * time.Millisecond)}
	})
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var drafts atomic.Int32
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		if drafts.Add(1) == 1 {
			<-hung
			return "", nil
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))}})
		return "Drafted.", nil
	})
	workgroup, workstream := f.handIn("uploads-timeout")
	_ = workgroup
	f.card("ratify")
	history := string(f.request(http.MethodGet, "/history/"+workstream, nil, http.StatusOK))
	if drafts.Load() != 2 || !strings.Contains(history, "ran past its 100ms timeout and was stopped") {
		t.Fatalf("%d draft sessions; history: %.1500s", drafts.Load(), history)
	}
}

func TestADictatedClipComesBackAsText(t *testing.T) {
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, _, err := r.FormFile("file")
		if err != nil || r.FormValue("model") != "large-v3" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		clip, _ := io.ReadAll(file)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"text": " heard ` + string(clip) + ` "}`))
	}))
	defer whisper.Close()
	f := newFactory(t, func(c *config.Config) { c.Transcribe = config.Transcribe{URL: whisper.URL, Model: "large-v3"} })
	resp, err := http.Post(f.url+server.Prefix+"/transcribe", "audio/webm", bytes.NewReader([]byte("ship it")))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"text":"heard ship it"`) {
		t.Fatalf("transcribe = %d %s", resp.StatusCode, body)
	}
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"dictation":true`) {
		t.Fatalf("health does not say dictation is on: %s", health)
	}
}
