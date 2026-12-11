package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type ended struct {
	result turns.Result
	err    error
}

func place(ctx context.Context, f *Fleet, turn string) chan ended {
	done := make(chan ended, 1)
	go func() {
		result, err := f.Run(ctx, turns.Request{Turn: store.Turn{ID: turn}})
		done <- ended{result, err}
	}()
	return done
}

func waitPlaced(t *testing.T, f *Fleet, turn string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.mu.Lock()
		found := false
		for _, p := range f.turns {
			found = found || p.req.Turn.ID == turn
		}
		f.mu.Unlock()
		if found {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("turn %s was never placed", turn)
		}
		time.Sleep(time.Millisecond)
	}
}

func claim(t *testing.T, f *Fleet) *Offer {
	t.Helper()
	offer, err := f.Claim(context.Background(), "workshop", 10*time.Second)
	if err != nil || offer == nil {
		t.Fatalf("claim = %v, %v", offer, err)
	}
	return offer
}

func connected(t *testing.T, now func() time.Time) *Fleet {
	t.Helper()
	f := New(nil, 0, now)
	if _, err := f.Connect("workshop", 1, "confined"); err != nil {
		t.Fatal(err)
	}
	return f
}

func receive(t *testing.T, done chan ended) ended {
	t.Helper()
	select {
	case out := <-done:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("the session never ended")
		return ended{}
	}
}

func TestTheServiceCountsTheSessionsARemoteOutcomeReports(t *testing.T) {
	zero, two := 0, 2
	for _, tc := range []struct {
		name    string
		outcome Outcome
		want    store.Usage
	}{
		{"reported", Outcome{TokensInput: 10, TokensCacheRead: 20, TokensCacheWrite: 30, TokensOutput: 40, Sessions: &two, Unreported: 1}, store.Usage{Input: 10, CacheRead: 20, CacheWrite: 30, Output: 40, Sessions: 2, Unreported: 1}},
		{"failed before running", Outcome{Error: "unpack the view: no space left", Sessions: &zero}, store.Usage{}},
		{"from a client that does not count sessions", Outcome{Reply: "Done."}, store.Usage{Sessions: 1, Unreported: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := connected(t, nil)
			done := place(context.Background(), f, "t1")
			offer := claim(t, f)
			if err := f.Finish("workshop", offer.Turn, tc.outcome); err != nil {
				t.Fatal(err)
			}
			out := receive(t, done)
			if out.result.Usage != tc.want || out.result.Client != "workshop" {
				t.Fatalf("usage %+v on client %q, want %+v on workshop", out.result.Usage, out.result.Client, tc.want)
			}
		})
	}
}

func TestASessionTheServiceStopsWaitingForCountsOnlyWhenAClientClaimedIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		claimed bool
		expire  bool
	}{
		{"claimed, context ended", true, false},
		{"never claimed, context ended", false, false},
		{"claimed, client stopped answering", true, true},
		{"never claimed, client stopped answering", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{now: time.Unix(1_000_000, 0)}
			f := connected(t, c.Now)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := place(ctx, f, "t1")
			waitPlaced(t, f, "t1")
			var offer *Offer
			if tc.claimed {
				offer = claim(t, f)
			}
			if tc.expire {
				c.advance(Lease)
				ended, stop := context.WithCancel(context.Background())
				stop()
				f.Run(ended, turns.Request{Turn: store.Turn{ID: "t2"}})
			} else {
				cancel()
			}
			out := receive(t, done)
			want := store.Usage{}
			if tc.claimed {
				want = unreported
			}
			if out.err == nil || out.result.Usage != want {
				t.Fatalf("usage %+v and error %v, want %+v and an error", out.result.Usage, out.err, want)
			}
			if named := cmp.Or(out.result.Client, out.result.Abandoned); tc.claimed && named != "workshop" {
				t.Fatalf("the claimed session is attributed to %q, want workshop", named)
			}
			if !tc.expire && out.result.Client != "" {
				t.Fatalf("the turn's next attempt prefers %q, a client the service stopped waiting for", out.result.Client)
			}
			if offer != nil {
				if err := f.Finish("workshop", offer.Turn, Outcome{Reply: "late"}); err == nil {
					t.Fatal("a result sent after the service stopped waiting was taken")
				}
			}
		})
	}
}

func TestAResultFromAPlacementTheServiceStoppedWaitingForIsRefusedWhenTheTurnIsPlacedAgain(t *testing.T) {
	f := connected(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	first := place(ctx, f, "t1")
	old := claim(t, f)
	cancel()
	if out := receive(t, first); out.result.Usage != unreported {
		t.Fatalf("the abandoned placement counts %+v, want one unreported session", out.result.Usage)
	}
	again := place(context.Background(), f, "t1")
	waitPlaced(t, f, "t1")
	two := 2
	for _, late := range []Outcome{{Reply: "late"}, {Reply: "late", TokensOutput: 900, Sessions: &two}} {
		if err := f.Finish("workshop", old.Turn, late); err == nil {
			t.Fatalf("the abandoned placement's result %+v was taken before the new placement was claimed", late)
		}
	}
	current := claim(t, f)
	if current.Turn == old.Turn {
		t.Fatalf("the turn was placed again under its earlier name %s", old.Turn)
	}
	for _, late := range []Outcome{{Reply: "late"}, {Reply: "late", TokensOutput: 900, Sessions: &two}} {
		if err := f.Finish("workshop", old.Turn, late); err == nil {
			t.Fatalf("the abandoned placement's result %+v was taken after the new placement was claimed", late)
		}
	}
	if err := f.Finish("workshop", current.Turn, Outcome{Reply: "Done."}); err != nil {
		t.Fatal(err)
	}
	if out := receive(t, again); out.err != nil || out.result.Reply != "Done." || out.result.Usage != unreported {
		t.Fatalf("result %+v and error %v, want only the new placement's outcome", out.result, out.err)
	}
}

func TestAnOutcomeAcceptedAsTheContextEndsKeepsItsUsage(t *testing.T) {
	one := 1
	reported := store.Usage{Input: 7, Sessions: 1}
	for range 100 {
		f := connected(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := place(ctx, f, "t1")
		offer := claim(t, f)
		finished := make(chan error, 1)
		go func() {
			finished <- f.Finish("workshop", offer.Turn, Outcome{Reply: "Done.", TokensInput: 7, Sessions: &one})
		}()
		cancel()
		out := receive(t, done)
		accepted := <-finished == nil
		if accepted && (out.err != nil || out.result.Usage != reported) {
			t.Fatalf("the service accepted the outcome but the session ended with %+v and error %v", out.result.Usage, out.err)
		}
		if !accepted && out.result.Usage != unreported {
			t.Fatalf("the service refused the outcome of a claimed session but counts %+v", out.result.Usage)
		}
	}
}

func TestAClaimAsTheContextEndsCountsExactlyWhenTheClientGotTheOffer(t *testing.T) {
	for range 100 {
		f := connected(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := place(ctx, f, "t1")
		waitPlaced(t, f, "t1")
		claimed := make(chan *Offer, 1)
		go func() {
			offer, _ := f.Claim(context.Background(), "workshop", 20*time.Millisecond)
			claimed <- offer
		}()
		cancel()
		out := receive(t, done)
		offer := <-claimed
		if offer != nil && out.result.Usage != unreported {
			t.Fatalf("a client got the offer but the session counts %+v", out.result.Usage)
		}
		if offer == nil && out.result.Usage != (store.Usage{}) {
			t.Fatalf("no client got the offer but the session counts %+v", out.result.Usage)
		}
		if again, err := f.Claim(context.Background(), "workshop", time.Millisecond); err != nil || again != nil {
			t.Fatalf("claim after the service stopped waiting = %v, %v, want nothing", again, err)
		}
	}
}

func TestTheWorkerReturnsExplicitCountsUnderTheNameItsOfferGave(t *testing.T) {
	results := make(chan map[string]any, 1)
	var offered sync.Once
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/clients/connect":
			json.NewEncoder(w).Encode(map[string]string{"client": "workshop"})
		case "/v1/clients/workshop/claim":
			sent := false
			offered.Do(func() {
				sent = true
				json.NewEncoder(w).Encode(Offer{Turn: "t1-p1"})
			})
			if !sent {
				w.WriteHeader(http.StatusNoContent)
			}
		case "/v1/clients/workshop/turns/t1-p1/result":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			results <- body
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "the view is gone", http.StatusInternalServerError)
		}
	}))
	defer service.Close()
	ctx, cancel := context.WithCancel(context.Background())
	w := &Worker{Server: service.URL, Name: "workshop", Slots: 1, Sandbox: "confined", Root: t.TempDir(), Poll: 10 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stopped := make(chan error, 1)
	go func() { stopped <- w.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	select {
	case body := <-results:
		if body["error"] == nil || body["error"] == "" || body["sessions"] != float64(0) || body["unreported"] != float64(0) {
			t.Fatalf("result %v, want an error with sessions 0 and unreported 0", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the worker never returned a result")
	}
}
