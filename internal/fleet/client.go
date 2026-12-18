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
	var connected struct {
		Client string `json:"client"`
	}
	connect := func() error {
		gitErr := sessions.CheckGit(ctx, w.Sandbox)
		if gitErr != nil {
			w.Log.Warn("client cannot run Git turns", "error", gitErr)
		}
		return w.post(ctx, "/connect", map[string]any{
			"name": w.Name, "slots": w.Slots, "sandbox": w.Sandbox,
			"git": gitErr == nil,
		}, &connected)
	}
	if err := connect(); err != nil {
		return err
	}
	var running sync.WaitGroup
	defer running.Wait()
	slots := make(chan struct{}, w.Slots)
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		var offer Offer
		resp, err := w.do(ctx, http.MethodPost, fmt.Sprintf("/%s/claim?wait=%s", connected.Client, w.Poll), nil, &offer)
		if err != nil || resp.StatusCode == http.StatusNoContent {
			<-slots
			if err != nil && ctx.Err() == nil {
				w.Log.Warn("asking the service for work failed", "error", err.Error())
				select {
				case <-time.After(2 * time.Second):
				case <-ctx.Done():
				}
				connect()
			}
			continue
		}
		running.Add(1)
		client := connected.Client
		go func() {
			defer running.Done()
			defer func() { <-slots }()
			out := w.session(ctx, client, offer)
			if err := w.post(context.WithoutCancel(ctx), fmt.Sprintf("/%s/turns/%s/result", client, offer.Turn), out, nil); err != nil {
				w.Log.Warn("returning a turn's result failed", "turn", offer.Turn, "error", err.Error())
			}
		}()
	}
	return nil
}

func (w *Worker) session(ctx context.Context, client string, offer Offer) Outcome {
	fail := func(err error) Outcome {
		none := 0
		return Outcome{Error: err.Error(), Sessions: &none}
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
		Turn:   store.Turn{ID: offer.Turn, Thread: offer.Thread, Attempt: offer.Attempt, Type: offer.Type, Role: offer.Role},
		Type:   kind,
		System: offer.System, Prompt: offer.Prompt, Skills: offer.Skills, View: view, Profile: offer.Profile, Role: offer.Settings, History: offer.History,
	}
	for _, tool := range offer.Tools {
		req.Tools = append(req.Tools, turns.Tool{Name: tool.Name, Description: tool.Description, Schema: tool.Schema, Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var out struct {
				Text string `json:"text"`
			}
			err := w.post(ctx, fmt.Sprintf("/%s/turns/%s/tool", client, offer.Turn), map[string]any{"name": tool.Name, "input": input}, &out)
			return out.Text, err
		}})
	}
	result, runErr := w.Sessions.Run(ctx, req)
	out := outcomeOf(result)
	if runErr != nil {
		out.Error = runErr.Error()
		return out
	}
	if offer.Writable {
		reader, writer := io.Pipe()
		go func() { writer.CloseWithError(Pack(view, writer)) }()
		resp, err := w.do(ctx, http.MethodPut, fmt.Sprintf("/%s/turns/%s/view", client, offer.Turn), reader, nil)
		if err != nil {
			out.Error = errors.Join(errors.New("return the view"), err).Error()
			return out
		}
		resp.Body.Close()
	}
	return out
}
