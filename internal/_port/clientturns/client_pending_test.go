package clientturns

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/fleet/client"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestClientDeferredResultCannotDiscardRetriedTurnAcrossRestart(t *testing.T) {
	t.Parallel()
	r := newRig(t, "mason")
	r.backend = "claude"
	r.d.LateWait = 20 * time.Second
	r.turns.Engine = remoteOnlyEngine{}
	r.turns.Select = func(context.Context, coreadapter.Scope) (isolation.Selection, error) {
		return isolation.Selection{Paths: []string{"src"}, Execution: coreadapter.ExecutionSettings{Mode: "none"}}, nil
	}
	delivery := transportDelivery(t, r)
	var state atomic.Value
	state.Store(admission.Actionable)
	r.runner.Now = r.clock.now
	r.runner.Assess = func(context.Context, trace.TurnRequest) admission.Assessment {
		return transportObservation(state.Load().(admission.Disposition))
	}

	node := fleet.Identity{ID: "real-client", Name: "real-client"}
	r.place(node)
	oldReceived, releaseOld := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseOld) }) }
	t.Cleanup(release)
	var allowReturns atomic.Bool
	var acceptedResults atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if turn, ok := api.ViewRoute(req.URL.Path); ok && req.Method == http.MethodPut {
			if !allowReturns.Load() {
				http.Error(w, "the return path is unavailable", http.StatusServiceUnavailable)
				return
			}
			out, refusal := r.transfers.Upload(w, req, turn)
			if refusal != nil {
				clientAnswer(w, nil, refusal)
			} else {
				clientAnswer(w, out, nil)
			}
			return
		}
		lease, rest, _ := api.ClientRouteParts(req.URL.Path)
		if strings.HasSuffix(rest, "/result") {
			var res api.TurnResult
			_ = json.NewDecoder(req.Body).Decode(&res)
			turn := strings.TrimSuffix(strings.TrimPrefix(rest, "turns/"), "/result")
			if res.Admission == nil && !allowReturns.Load() {
				http.Error(w, "the return path is unavailable", http.StatusServiceUnavailable)
				return
			}
			got, err := r.fleet.Result(req.Context(), lease, node, turn, res)
			if res.Admission != nil {
				close(oldReceived)
				select {
				case <-releaseOld:
				case <-req.Context().Done():
					return
				}
			} else if err == nil && got == api.ViewAccepted {
				acceptedResults.Add(1)
			}
			clientAnswer(w, api.TurnResultResponse{Answer: got}, err)
			return
		}
		serveClientProtocol(w, req, r, node)
	}))
	t.Cleanup(server.Close)

	var prepared, invocations atomic.Int32
	engine := &adaptertest.Engine{
		PrepareFor: func(agent.Grants) error {
			if prepared.Add(1) == 1 {
				state.Store(admission.Unknown)
			}
			return nil
		},
		SessionID: func(req agent.Request) string {
			invocations.Add(1)
			put(t, req.Workspace.Directory(), "src/retry.txt", "owned retry effect")
			put(t, req.SessionDir, "session.txt", "owned retry session")
			return "retry-session"
		},
	}
	dir := t.TempDir()
	var cancel context.CancelFunc
	var stopped chan error
	start := func() {
		ctx, stop := context.WithCancel(context.Background())
		cancel, stopped = stop, make(chan error, 1)
		opts := client.Options{Server: server.URL, Slots: 1, Dir: dir, Engine: engine,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), RetryEvery: 50 * time.Millisecond,
			LookPath: func(name string) (string, error) { return "/fake/" + name, nil },
			Command:  func(context.Context, string, ...string) (string, error) { return "fixture 1.0", nil },
			Getenv:   func(string) string { return "" },
		}
		go func() { stopped <- client.Run(ctx, opts) }()
	}
	stop := func() {
		if cancel != nil {
			cancel()
			waitFor(t, stopped, "the client to stop")
			cancel = nil
		}
	}
	t.Cleanup(stop)
	start()
	waitClientCondition(t, "the client to connect", func() bool { _, ok := r.fleet.Client(node.ID); return ok })
	first := r.run(context.Background(), delivery.Request.TurnID)
	waitFor(t, oldReceived, "the deferred result request")
	blocked := waitFor(t, first, "unknown settlement")
	var admissionErr *admission.Blocked
	if !errors.As(blocked.err, &admissionErr) || blocked.turn.Response != nil || invocations.Load() != 0 {
		t.Fatalf("unknown start: %+v, error %v, invocations %d", blocked.turn, blocked.err, invocations.Load())
	}
	oldPath := waitClientResult(t, dir, func(res api.TurnResult) bool { return res.Admission != nil })
	state.Store(admission.Actionable)
	r.clock.advance(time.Minute + time.Second)
	retryCtx, cancelRetry := context.WithCancel(context.Background())
	defer cancelRetry()
	next := r.run(retryCtx, delivery.Request.TurnID)
	newPath := waitClientResult(t, dir, func(res api.TurnResult) bool { return res.Result.Session.ID == "retry-session" })
	if invocations.Load() != 1 || len(r.captures()) != 0 {
		t.Fatalf("retry did not finish locally before capture: invocations %d, captures %d", invocations.Load(), len(r.captures()))
	}
	release()
	waitClientCondition(t, "the old delivery to be discarded", func() bool {
		_, err := os.Stat(oldPath)
		return os.IsNotExist(err)
	})
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("the old acknowledgement discarded the retry's durable result: %v", err)
	}
	stop()
	must(t, r.repo.Close())
	cancelRetry()
	waitFor(t, next, "the stopped service invocation")
	reopened, err := trace.Open(r.root, r.project)
	must(t, err)
	t.Cleanup(func() { reopened.Close() })
	r.start("mason", reopened)
	must(t, r.d.HoldFromTrace(project, reopened))
	if !r.d.Held(delivery.Request.TurnID) {
		t.Fatal("the retry was not held for recovery")
	}
	allowReturns.Store(true)
	start()
	var completed trace.QueuedTurn
	waitClientCondition(t, "the restarted client to deliver the retry", func() bool {
		th, err := r.repo.Thread(stream, "agent")
		if err == nil && len(th.Turns) == 1 && th.Turns[0].Response != nil {
			completed = th.Turns[0]
			return true
		}
		return false
	})
	if completed.Response.Result.Session.ID != "retry-session" || completed.Response.Result.IsError || completed.Request.Task != delivery.Reference || completed.Request.TurnID != delivery.Request.TurnID || len(completed.Attempts) != 2 {
		t.Fatalf("retry adoption: %+v", completed)
	}
	captures := r.captures()
	if len(captures) != 1 || captures[0].files["src/retry.txt"] != "owned retry effect" || acceptedResults.Load() != 1 || invocations.Load() != 1 {
		t.Fatalf("owned effects: captures %+v, accepted %d, invocations %d", captures, acceptedResults.Load(), invocations.Load())
	}
	if got := read(t, filepath.Join(r.root.String(), "sessions", delivery.Request.TurnID), "session.txt"); got != "owned retry session" {
		t.Fatalf("session files were not adopted: %q", got)
	}
	waitClientCondition(t, "all acknowledged client records to be removed", func() bool {
		entries, err := os.ReadDir(filepath.Join(dir, "turns"))
		return err == nil && len(entries) == 0
	})
	stop()
	start()
	stop()
	th, err := r.repo.Thread(stream, "agent")
	must(t, err)
	if len(th.Turns) != 1 || th.Turns[0].Response == nil || len(th.Turns[0].Attempts) != 2 || len(r.captures()) != 1 || acceptedResults.Load() != 1 || invocations.Load() != 1 {
		t.Fatalf("duplicate recovery changed owned history: %+v, captures %d, accepted %d, invocations %d", th, len(r.captures()), acceptedResults.Load(), invocations.Load())
	}
}

func clientAnswer(w http.ResponseWriter, out any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Error: api.APIError{Code: api.Unavailable, Message: err.Error()}})
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func serveClientProtocol(w http.ResponseWriter, req *http.Request, r *rig, node fleet.Identity) {
	if req.URL.Path == api.ClientConnectPath {
		var in api.ClientConnectRequest
		_ = json.NewDecoder(req.Body).Decode(&in)
		out, err := r.fleet.Connect(req.Context(), node, in)
		clientAnswer(w, out, err)
		return
	}
	if turn, ok := api.ViewRoute(req.URL.Path); ok {
		if err := r.transfers.Download(w, req, turn); err != nil {
			clientAnswer(w, nil, err)
		}
		return
	}
	lease, rest, _ := api.ClientRouteParts(req.URL.Path)
	switch {
	case rest == "poll":
		var in api.PollRequest
		_ = json.NewDecoder(req.Body).Decode(&in)
		messages, err := r.fleet.Poll(req.Context(), lease, node, in)
		clientAnswer(w, api.PollResponse{Messages: messages}, err)
	case rest == "heartbeat":
		var in api.HeartbeatRequest
		_ = json.NewDecoder(req.Body).Decode(&in)
		out, err := r.fleet.Heartbeat(lease, node, in)
		clientAnswer(w, out, err)
	case rest == "capabilities":
		var in api.CapabilityReport
		_ = json.NewDecoder(req.Body).Decode(&in)
		current, err := r.fleet.Report(lease, node, in)
		clientAnswer(w, api.CapabilityResponse{Current: current}, err)
	case rest == "leave":
		err := r.fleet.Leave(lease, node)
		clientAnswer(w, api.LeaveResponse{Ended: true}, err)
	case strings.HasSuffix(rest, "/claim"):
		var in api.ClaimRequest
		_ = json.NewDecoder(req.Body).Decode(&in)
		turn := strings.TrimSuffix(strings.TrimPrefix(rest, "turns/"), "/claim")
		if in.Start != nil {
			out, err := r.fleet.RefreshStart(req.Context(), lease, node, turn, in)
			clientAnswer(w, out, err)
		} else {
			out, err := r.fleet.Claim(lease, node, turn, in)
			clientAnswer(w, api.ClaimResponse{Answer: out}, err)
		}
	default:
		http.NotFound(w, req)
	}
}

func waitClientCondition(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitClientResult(t *testing.T, dir string, matches func(api.TurnResult) bool) string {
	t.Helper()
	var found string
	waitClientCondition(t, "a finished durable client result", func() bool {
		paths, _ := filepath.Glob(filepath.Join(dir, "turns", "*", "result.json"))
		for _, path := range paths {
			raw, _ := os.ReadFile(path)
			var res api.TurnResult
			var meta struct{ State string }
			data, _ := os.ReadFile(filepath.Join(filepath.Dir(path), "meta.json"))
			if json.Unmarshal(raw, &res) == nil && json.Unmarshal(data, &meta) == nil && meta.State == "finished" && matches(res) {
				found = path
				return true
			}
		}
		return false
	})
	return found
}
