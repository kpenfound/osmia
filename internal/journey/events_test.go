package journey

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
)

func TestTheEventStreamNamesTheBoardCurrentOnConnectingAndALaterBoardAfterAChange(t *testing.T) {
	var mu sync.Mutex
	clock := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f := &factory{t: t, root: filepath.Join(t.TempDir(), "root"), agents: &agents{t: t, scripts: map[string]script{}}, host: &host{pulls: map[int]*pulls.PullRequest{}}, checks: &checks{}, evaluator: &scoreFile{},
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			clock = clock.Add(time.Second)
			return clock
		}}
	f.start(config.Default())

	const bound = 10 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	silent := time.AfterFunc(bound, cancel)
	defer silent.Stop()

	connecting := f.board().AsOf
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+server.Prefix+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the stream sent no event within %s of connecting: %v", bound, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /events = %d with Content-Type %q and Cache-Control %q", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
	}
	lines := bufio.NewReader(resp.Body)
	next := func(since string) string {
		t.Helper()
		var frame strings.Builder
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("the stream sent no event within %s of %s: %v", bound, since, err)
			}
			frame.WriteString(line)
			if line == "\n" {
				return frame.String()
			}
		}
	}
	frameFor := func(at time.Time) string {
		return fmt.Sprintf("event: board\ndata: {\"as_of\":%q}\n\n", at.Format(time.RFC3339Nano))
	}

	if got := next("connecting"); got != frameFor(connecting) {
		t.Fatalf("the event sent on connecting is %q, want the board read before connecting, %q", got, frameFor(connecting))
	}
	if b := f.board(); !b.AsOf.Equal(connecting) {
		t.Fatalf("GET /board is as of %s after the first event, want %s: the board changed while connecting", b.AsOf, connecting)
	}
	silent.Reset(bound)

	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	if b := f.board(); !b.Paused || !b.AsOf.After(connecting) {
		t.Fatalf("GET /board after pausing is paused %v as of %s, want paused and later than %s", b.Paused, b.AsOf, connecting)
	}
	got := next("pausing")
	var at time.Time
	if err := at.UnmarshalJSON([]byte(strings.TrimSuffix(strings.TrimPrefix(got, "event: board\ndata: {\"as_of\":"), "}\n\n"))); err != nil || got != frameFor(at) || !at.After(connecting) {
		t.Fatalf("the event after pausing is %q, want a board event as of later than %s", got, connecting)
	}
}
