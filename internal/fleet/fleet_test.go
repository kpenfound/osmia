package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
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
		slot := f.Reserve("", false)
		result, err := slot.Run(ctx, turns.Request{Turn: store.Turn{ID: turn}})
		slot.Release()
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
	f := New(nil, 0, "", false, now)
	if _, err := f.Connect(ConnectRequest{Name: "workshop", Slots: 1, Sandbox: "confined", Git: false}); err != nil {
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

func TestLosingANativeEnvironmentWithdrawsAnUnclaimedOffer(t *testing.T) {
	f := New(nil, 0, "", false, nil)
	host := store.BuilderHost{Worker: "workshop", Environment: "darwin/ios", Platform: "darwin/arm64", BuilderID: "workshop-a"}
	client := ConnectRequest{Identity: Identity{Platform: host.Platform, BuilderID: host.BuilderID}, Name: host.Worker, Sandbox: config.SandboxSbx, BuilderHost: host.Environment, Slots: 1}
	if _, err := f.Connect(client); err != nil {
		t.Fatal(err)
	}
	slot, present := f.ReserveFor("", true, host)
	if slot == nil || !present {
		t.Fatal("native host not matched")
	}
	defer slot.Release()
	if busySlot, present := f.ReserveFor("", false, host); busySlot != nil || !present {
		t.Fatal("busy host should be known but unavailable")
	}
	done := make(chan ended, 1)
	go func() {
		result, err := slot.Run(t.Context(), turns.Request{Turn: store.Turn{ID: "check"}, Type: turns.Type{Name: "investigate", Role: "builder"}})
		done <- ended{result, err}
	}()
	waitPlaced(t, f, "check")
	client.Identity.BuilderID = "workshop-b"
	if _, err := f.Connect(client); err != nil {
		t.Fatal(err)
	}
	if out := receive(t, done); out.err == nil || out.result.Usage.Sessions != 0 {
		t.Fatalf("unexpected session: %+v", out)
	}
	if offer, err := f.Claim(t.Context(), "workshop", time.Millisecond); err != nil || offer != nil {
		t.Fatalf("stale offer: %+v, %v", offer, err)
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
				f.Slots()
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

func TestWorkerAdvertisesGitOnlyWhenItRunsInTheSavedTemplate(t *testing.T) {
	bin := filepath.Dir(agenttest.Sbx(t, "PWD"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	advertised := make(chan bool, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var capabilities struct {
			Git bool `json:"git"`
		}
		if err := json.NewDecoder(r.Body).Decode(&capabilities); err != nil {
			t.Error(err)
		}
		advertised <- capabilities.Git
		http.Error(w, "stop after connect", http.StatusServiceUnavailable)
	}))
	defer service.Close()
	worker := Worker{Server: service.URL, Name: "workshop", Slots: 1, Sandbox: "sbx", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, available := range []bool{true, false} {
		if !available {
			if err := os.WriteFile(filepath.Join(bin, "fail-setup"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := worker.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "stop after connect") {
			t.Fatalf("connect: %v", err)
		}
		if got := <-advertised; got != available {
			t.Errorf("advertised Git %t when available %t", got, available)
		}
	}
}

func TestTheWorkerReturnsExplicitCountsUnderTheNameItsOfferGave(t *testing.T) {
	results := make(chan map[string]any, 1)
	var offered sync.Once
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/clients/connect":
			var capabilities struct {
				Git bool `json:"git"`
			}
			if err := json.NewDecoder(r.Body).Decode(&capabilities); err != nil || !capabilities.Git {
				t.Errorf("Git capability missing from connect: %v", err)
			}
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
		if _, sent := body["timing"]; sent {
			t.Fatal("the worker sent timing without a schema offer")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the worker never returned a result")
	}
}

type remoteGitSession struct {
	t        *testing.T
	writable bool
}

func (s remoteGitSession) Run(ctx context.Context, req turns.Request) (turns.Result, error) {
	if req.Type.Writable != s.writable || req.Type.Commands == s.writable || !req.Type.UsesGit() {
		s.t.Errorf("wrong client permissions: %+v", req.Type)
	}
	out, err := exec.CommandContext(ctx, "git", "-C", req.View, "show", "osmia-base:tracked").CombinedOutput()
	if err != nil || string(out) != "original" {
		s.t.Errorf("client Git view: %s, %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(req.View, "tracked"), []byte("edited"), 0600); err != nil {
		return turns.Result{}, err
	}
	if err := os.WriteFile(filepath.Join(req.View, ".git", "config"), []byte("untrusted"), 0600); err != nil {
		return turns.Result{}, err
	}
	return turns.Result{Reply: "report"}, nil
}

func TestOnlyCapableClientsReceiveGitAndOnlyProjectFilesComeBack(t *testing.T) {
	for _, writable := range []bool{true, false} {
		kind := turns.Type{Name: "review", Commands: true}
		if writable {
			kind = turns.Type{Name: "builder", Git: true, Writable: true, Execute: true}
		}
		t.Run(kind.Name, func(t *testing.T) {
			f := connected(t, nil)
			if _, err := f.Connect(ConnectRequest{Name: "capable", Slots: 1, Sandbox: "confined", Git: true}); err != nil {
				t.Fatal(err)
			}
			view := t.TempDir()
			if err := os.WriteFile(filepath.Join(view, "tracked"), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"init", "--template="}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-m", "base"}, {"tag", "osmia-base"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = view
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			done := make(chan ended, 1)
			go func() {
				slot := f.Reserve("workshop", kind.UsesGit())
				defer slot.Release()
				result, err := slot.Run(t.Context(), turns.Request{Turn: store.Turn{ID: "git", Client: "workshop"}, Type: kind, View: view})
				done <- ended{result, err}
			}()
			waitPlaced(t, f, "git")
			if offer, err := f.Claim(t.Context(), "workshop", 0); err != nil || offer != nil {
				t.Fatalf("client without Git: %+v, %v", offer, err)
			}
			offer, err := f.Claim(t.Context(), "capable", time.Second)
			if err != nil || offer == nil {
				t.Fatalf("capable client: %+v, %v", offer, err)
			}
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				if r.Method == http.MethodGet {
					err = f.View("capable", offer.Turn, w)
				} else {
					err = f.Return("capable", offer.Turn, r)
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
				}
			}))
			defer service.Close()
			worker := Worker{Root: t.TempDir(), Server: service.URL, Sessions: remoteGitSession{t, writable}}
			out := worker.session(t.Context(), "capable", *offer)
			if err := f.Finish("capable", offer.Turn, out); err != nil {
				t.Fatal(err)
			}
			if got := receive(t, done); got.err != nil || got.result.Reply != "report" {
				t.Fatalf("result: %+v", got)
			}
			want := "original"
			if writable {
				want = "edited"
			}
			if data, err := os.ReadFile(filepath.Join(view, "tracked")); err != nil || string(data) != want {
				t.Errorf("returned %q, want %q: %v", data, want, err)
			}
			if data, err := os.ReadFile(filepath.Join(view, ".git", "config")); err != nil || strings.Contains(string(data), "untrusted") {
				t.Errorf("metadata returned: %s, %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(worker.Root, "views", offer.Turn)); !os.IsNotExist(err) {
				t.Errorf("client retained the repository: %v", err)
			}
		})
	}
}
