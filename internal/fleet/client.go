package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// Worker is the client side: a machine that runs sessions for a service.
type Worker struct {
	// Server is the service's base URL, Name this machine's name and Slots
	// how many sessions it runs at once.
	Server string
	Name   string
	Slots  int
	// Sandbox names what Sessions runs a session in. The service shows it
	// beside the machine.
	Sandbox  string
	Root     string
	Sessions turns.Sessions
	HTTP     *http.Client
	Log      *slog.Logger
	// Poll is how long one request for work waits.
	Poll time.Duration
}

func (w *Worker) do(ctx context.Context, method, path string, body io.Reader, out any) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(w.Server, "/")+"/v1/clients"+path, body)
	if err != nil {
		return nil, err
	}
	client := w.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		resp.Body.Close()
		return nil, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, data)
	}
	if out == nil {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return resp, nil
	}
	return resp, json.NewDecoder(resp.Body).Decode(out)
}

func (w *Worker) post(ctx context.Context, path string, in, out any) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	resp, err := w.do(ctx, http.MethodPost, path, bytes.NewReader(data), out)
	if err == nil && out == nil {
		resp.Body.Close()
	}
	return err
}

// Run connects to the service and runs the turns it places here until the
// context ends.
func (w *Worker) Run(ctx context.Context) error {
	if w.Log == nil {
		w.Log = slog.Default()
	}
	if w.Poll <= 0 {
		w.Poll = 25 * time.Second
	}
	var running sync.WaitGroup
	defer running.Wait()
	var slots chan struct{}
	for ctx.Err() == nil {
		git, limited := sessions.ProbeGit(ctx, w.Sandbox, w.Log)
		client, err := w.connect(ctx, git, limited)
		if slots == nil {
			if err != nil {
				return err
			}
			slots = make(chan struct{}, w.Slots)
			running.Go(func() { w.renew(ctx, client) })
		}
		if err == nil {
			err = w.claim(ctx, client, limited, slots, &running)
		}
		if ctx.Err() != nil {
			break
		}
		w.Log.Warn("asking the service for work failed", "error", err)
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
	}
	return nil
}

func (w *Worker) connect(ctx context.Context, git, limited bool) (string, error) {
	var connected struct {
		Client string `json:"client"`
	}
	in := ConnectRequest{Identity: identity(w.Sessions), BuilderHost: builderHost(w.Sessions), Name: w.Name, Slots: w.Slots, Sandbox: w.Sandbox, Git: git, GitLimited: limited}
	err := w.post(ctx, "/connect", in, &connected)
	return connected.Client, err
}

func (w *Worker) renew(ctx context.Context, client string) {
	tick := time.NewTicker(min(w.Poll, Lease/3))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			bounded, cancel := context.WithTimeout(ctx, Lease/3)
			resp, err := w.do(bounded, http.MethodPost, "/"+client+"/renew", nil, nil)
			cancel()
			if err == nil {
				resp.Body.Close()
			} else if ctx.Err() == nil {
				w.Log.Warn("renewing the client lease failed", "error", err)
			}
		}
	}
}

func (w *Worker) retryGit(ctx context.Context) {
	git := sessions.RetryGit(ctx, w.Sandbox, w.Log)
	for ctx.Err() == nil {
		if _, err := w.connect(ctx, git, false); err == nil {
			return
		} else if ctx.Err() == nil {
			w.Log.Warn("reporting Git support failed", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func (w *Worker) claim(ctx context.Context, client string, limited bool, slots chan struct{}, running *sync.WaitGroup) error {
	if limited {
		probe, cancel := context.WithCancel(ctx)
		var retry sync.WaitGroup
		retry.Go(func() { w.retryGit(probe) })
		defer retry.Wait()
		defer cancel()
	}
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		var offer Offer
		resp, err := w.do(ctx, http.MethodPost, fmt.Sprintf("/%s/claim?wait=%s", client, w.Poll), nil, &offer)
		if err != nil {
			<-slots
			return err
		}
		if resp.StatusCode == http.StatusNoContent {
			<-slots
			continue
		}
		running.Go(func() {
			defer func() { <-slots }()
			out := w.session(ctx, client, offer)
			if err := w.post(context.WithoutCancel(ctx), fmt.Sprintf("/%s/turns/%s/result", client, offer.Turn), fitTiming(out), nil); err != nil {
				w.Log.Warn("returning a turn's result failed", "turn", offer.Turn, "error", err.Error())
			}
		})
	}
}

func (w *Worker) session(ctx context.Context, client string, offer Offer) Outcome {
	var timing *sessiontiming.Batch
	if offer.TimingSchema == sessiontiming.Schema {
		timing = &sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, NotRun: 1, Reason: sessiontiming.NoLaunch}
	}
	fail := func(err error) Outcome {
		none := 0
		return Outcome{Error: err.Error(), Sessions: &none, Timing: timing}
	}
	if offer.BuilderHost != "" && (!turns.BuilderPlacement(offer.Type, offer.Role) || offer.BuilderHost != builderHost(w.Sessions) || offer.BuilderID == "" || offer.BuilderID != identity(w.Sessions).BuilderID) {
		return fail(fmt.Errorf("unavailable builder environment %s", offer.BuilderHost))
	}
	view := filepath.Join(w.Root, "views", offer.Turn)
	defer os.RemoveAll(view)
	resp, err := w.do(ctx, http.MethodGet, fmt.Sprintf("/%s/turns/%s/view", client, offer.Turn), nil, nil)
	if err != nil {
		return fail(err)
	}
	kind := turns.Type{Name: offer.Type, Role: offer.Role, Writable: offer.Writable, Execute: offer.Execute, Git: offer.Git, Commands: offer.Commands, Web: offer.Web}
	err = unpack(resp.Body, view, kind.UsesGit())
	resp.Body.Close()
	if err != nil {
		return fail(fmt.Errorf("unpack the view: %w", err))
	}
	req := turns.Request{
		BuilderHost: offer.BuilderHost,
		Turn:        store.Turn{ID: offer.Turn, Thread: offer.Thread, Attempt: offer.Attempt, Type: offer.Type, Role: offer.Role},
		Type:        kind,
		System:      offer.System, Prompt: offer.Prompt, Skills: offer.Skills, View: view, Profile: offer.Profile, Role: offer.Settings, History: offer.History,
	}
	if timing != nil {
		timing.NotRun, timing.Reason = 0, sessiontiming.NoReport
		req.Placement, req.Forwarded = offer.Turn, true
		req.Timing = func(observed sessiontiming.Observation) {
			clean := sessiontiming.CleanBatch(observed.Batch, offer.Profile.Agent, observed.Sandbox)
			timing = &clean
		}
	}
	for _, tool := range offer.Tools {
		req.Tools = append(req.Tools, turns.Tool{Name: tool.Name, Description: tool.Description, Schema: tool.Schema, Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var out struct {
				Text string `json:"text"`
			}
			in := map[string]any{"name": tool.Name, "input": input}
			if token := sessiontiming.ForwardToken(ctx); req.Forwarded && token != "" {
				in["timing_token"] = token
			}
			err := w.post(ctx, fmt.Sprintf("/%s/turns/%s/tool", client, offer.Turn), in, &out)
			return out.Text, err
		}})
	}
	result, runErr := w.Sessions.Run(ctx, req)
	out := outcomeOf(result)
	out.Timing = timing
	var limited *turns.Limited
	if runErr != nil && !errors.As(runErr, &limited) {
		out.Error = runErr.Error()
		return out
	}
	if offer.Writable {
		if err := w.returnView(ctx, client, offer.Turn, view); err != nil {
			out.Error = "return the view: " + err.Error()
			return out
		}
	}
	if limited != nil {
		out.Limit = &Limit{Why: limited.Why, Until: limited.Until}
	}
	return out
}

func (w *Worker) returnView(ctx context.Context, client, turn, view string) error {
	reader, writer := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := Pack(view, writer)
		writer.CloseWithError(err)
		packed <- err
	}()
	resp, err := w.do(ctx, http.MethodPut, fmt.Sprintf("/%s/turns/%s/view", client, turn), reader, nil)
	reader.Close()
	if err == nil {
		resp.Body.Close()
	}
	return errors.Join(err, <-packed)
}
