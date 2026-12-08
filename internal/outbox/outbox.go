// Package outbox sends the posts of the publish queue: decisions to Hearsay
// and new owner decisions to the notification webhook. A post carries its
// full content, so it is sent whether or not the work that produced it still
// exists, and it stays queued until it is accepted.
package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/store"
)

// The targets of a queued post. A Hearsay target is HearsayPrefix followed
// by the hooks source the post goes to.
const (
	Webhook       = "webhook"
	HearsayPrefix = "hearsay:"
)

// Sender sends queued posts.
type Sender struct {
	Store   *store.Store
	Hearsay config.Hearsay
	Notify  config.Notify
	HTTP    *http.Client
	Log     *slog.Logger
	Now     func() time.Time
	// Every is how often the queue is read when nothing woke the sender,
	// and Backoff the delay before a failed post is tried again, which
	// grows with each attempt up to an hour.
	Every   time.Duration
	Backoff time.Duration
}

func (s *Sender) post(ctx context.Context, target string, header http.Header, payload []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s is unreachable", req.URL.Host)
	}
	defer resp.Body.Close()
	reason, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s answered HTTP %d: %s", req.URL.Host, resp.StatusCode, strings.TrimSpace(string(reason)))
	}
	return nil
}

// permanent is the error of a post nothing will ever accept. It is dropped.
type permanent struct{ why string }

func (e *permanent) Error() string { return e.why }

func (s *Sender) send(ctx context.Context, p store.Post) error {
	switch {
	case p.Target == Webhook:
		if s.Notify.Webhook == "" {
			return &permanent{"no notification webhook is configured"}
		}
		return s.post(ctx, s.Notify.Webhook, http.Header{}, p.Payload)
	case strings.HasPrefix(p.Target, HearsayPrefix):
		if s.Hearsay.URL == "" {
			return &permanent{"Hearsay is not configured"}
		}
		source := strings.TrimPrefix(p.Target, HearsayPrefix)
		base, token := s.Hearsay.URL, s.Hearsay.TokenEnv
		if s.Hearsay.HooksURL != "" {
			base = s.Hearsay.HooksURL
		}
		if s.Hearsay.PublishTokenEnv != "" {
			token = s.Hearsay.PublishTokenEnv
		}
		header := http.Header{"Authorization": {"Bearer " + os.Getenv(token)}}
		return s.post(ctx, strings.TrimRight(base, "/")+"/hooks/"+url.PathEscape(source), header, p.Payload)
	}
	return &permanent{"unknown target " + p.Target}
}

// Pass sends every post that is due once. A post that is refused or cannot
// be delivered is tried again later, with a growing delay.
func (s *Sender) Pass(ctx context.Context) error {
	now := s.Now()
	var due []store.Post
	if err := s.Store.View(ctx, func(r *store.Reader) (err error) { due, err = r.DuePosts(now, 50); return }); err != nil {
		return err
	}
	for _, p := range due {
		err := s.send(ctx, p)
		var drop *permanent
		if err != nil && !asPermanent(err, &drop) {
			delay := time.Duration(p.Attempts+1) * s.Backoff
			if delay > time.Hour {
				delay = time.Hour
			}
			s.Log.Warn("a queued post was not accepted", "target", p.Target, "attempt", p.Attempts+1, "error", err.Error())
			if err := s.Store.Update(ctx, func(tx *store.Tx) error { return tx.Postpone(p.ID, now.Add(delay)) }); err != nil {
				return err
			}
			continue
		}
		if drop != nil {
			s.Log.Warn("a queued post was dropped", "target", p.Target, "reason", drop.why)
		}
		if err := s.Store.Update(ctx, func(tx *store.Tx) error { return tx.Posted(p.ID) }); err != nil {
			return err
		}
	}
	return nil
}

func asPermanent(err error, target **permanent) bool {
	p, ok := err.(*permanent)
	if ok {
		*target = p
	}
	return ok
}

// Run sends queued posts until the context ends.
func (s *Sender) Run(ctx context.Context) {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Every <= 0 {
		s.Every = 15 * time.Second
	}
	if s.Backoff <= 0 {
		s.Backoff = 30 * time.Second
	}
	wake := make(chan struct{}, 1)
	s.Store.Subscribe(func(store.Change) {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	tick := time.NewTicker(s.Every)
	defer tick.Stop()
	for {
		if err := s.Pass(ctx); err != nil && ctx.Err() == nil {
			s.Log.Error("sending queued posts failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-tick.C:
		}
	}
}

// Wire is one Hearsay hooks request body, in the field spelling of
// Hearsay's work source.
type Wire struct {
	Kind        string `json:"kind"`
	Project     string `json:"project"`
	Workstream  string `json:"workstream,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	State       string `json:"state,omitempty"`
	Status      string `json:"status,omitempty"`
	Document    string `json:"document,omitempty"`
	Body        string `json:"body,omitempty"`
	Decision    string `json:"decision,omitempty"`
	Context     string `json:"context,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Rationale   string `json:"rationale,omitempty"`
	Decider     string `json:"decider,omitempty"`
	Author      string `json:"author,omitempty"`
	PullRequest string `json:"pull_request,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
}

// Marshal encodes a wire for the queue.
func (w Wire) Marshal() json.RawMessage {
	data, _ := json.Marshal(w)
	return data
}
