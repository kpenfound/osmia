// Package fleet places agent sessions on clients: the service's own machine
// and any machine that connected with `osmia client`. A client holds a
// session's files and runs the session. The service keeps every tool
// handler, so a remote session's tool calls come back to it.
package fleet

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// LocalClient is the name of the service's own machine as a client.
const LocalClient = "local"

// Lease is how long a client may go without asking for work before the
// service treats it as gone.
const Lease = 2 * time.Minute

// Offer is one turn offered to a client: everything it needs to run the
// session except the view, which it downloads, and the tool handlers, which
// stay with the service. Turn names this one placement of the turn: the
// turn's ID followed by a suffix of the placement's own. The client names it
// in every request about the session, so a request about a placement the
// service stopped waiting for is refused even after the same turn is placed
// on the same client again.
type Offer struct {
	Turn     string         `json:"turn"`
	Thread   string         `json:"thread"`
	Attempt  int            `json:"attempt"`
	Type     string         `json:"type"`
	Role     string         `json:"role"`
	Writable bool           `json:"writable"`
	Execute  bool           `json:"execute"`
	Web      bool           `json:"web"`
	System   string         `json:"system"`
	Prompt   string         `json:"prompt"`
	Skills   []string       `json:"skills,omitempty"`
	Profile  config.Profile `json:"profile"`
	Settings config.Role    `json:"settings"`
	History  string         `json:"history,omitempty"`
	Tools    []OfferedTool  `json:"tools"`
}

// OfferedTool describes one tool of an offered turn.
type OfferedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Outcome is what a client reports when a session ended. The token counts are summed over the agentcore invocations
// that reported usage. Sessions is how many invocations the client ran and
// Unreported how many of them reported no usage. An outcome without Sessions
// is read as one session of unknown usage, because the client that sent it
// did not say whether it ran.
type Outcome struct {
	Reply            string  `json:"reply"`
	Session          string  `json:"session,omitempty"`
	Backend          string  `json:"backend,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
	Error            string  `json:"error,omitempty"`
	TokensInput      int64   `json:"tokens_input,omitempty"`
	TokensCacheRead  int64   `json:"tokens_cache_read,omitempty"`
	TokensCacheWrite int64   `json:"tokens_cache_write,omitempty"`
	TokensOutput     int64   `json:"tokens_output,omitempty"`
	Sessions         *int    `json:"sessions,omitempty"`
	Unreported       int     `json:"unreported"`
}

func outcomeOf(result turns.Result) Outcome {
	u := result.Usage
	return Outcome{Reply: result.Reply, Session: result.Session, Backend: result.Backend, CostUSD: result.CostUSD,
		TokensInput: u.Input, TokensCacheRead: u.CacheRead, TokensCacheWrite: u.CacheWrite, TokensOutput: u.Output, Sessions: &u.Sessions, Unreported: u.Unreported}
}

func (o Outcome) usage() store.Usage {
	if o.Sessions == nil {
		return unreported
	}
	return store.Usage{Input: o.TokensInput, CacheRead: o.TokensCacheRead, CacheWrite: o.TokensCacheWrite, Output: o.TokensOutput, Sessions: *o.Sessions, Unreported: o.Unreported}
}

var unreported = store.Usage{Sessions: 1, Unreported: 1}

func abandoned(p *placed, reason string) Outcome {
	sessions := 0
	if p.claimed {
		sessions = 1
	}
	return Outcome{Error: reason, Sessions: &sessions, Unreported: sessions}
}

type placed struct {
	req      turns.Request
	offer    Offer
	client   string
	claimed  bool
	returned bool
	done     chan Outcome
}

func (f *Fleet) settle(p *placed, out Outcome) {
	if p.returned {
		return
	}
	p.returned = true
	delete(f.turns, p.offer.Turn)
	p.done <- out
}

type client struct {
	name    string
	sandbox string
	slots   int
	running int
	seen    time.Time
}

// Fleet places sessions. It implements turns.Sessions.
type Fleet struct {
	// Local runs sessions on the service's machine, and LocalSlots is how
	// many it runs at once; zero runs none there.
	Local      turns.Sessions
	LocalSlots int
	// Sandbox names what the local client's sessions run in.
	Sandbox string
	Now     func() time.Time

	mu           sync.Mutex
	clients      map[string]*client
	turns        map[string]*placed
	localRunning int
	changed      chan struct{}
	next         int
}

// New returns a fleet with the local client only.
func New(local turns.Sessions, localSlots int, now func() time.Time) *Fleet {
	if now == nil {
		now = time.Now
	}
	return &Fleet{Local: local, LocalSlots: localSlots, Now: now, clients: map[string]*client{}, turns: map[string]*placed{}, changed: make(chan struct{})}
}

func (f *Fleet) notify() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// Status is one client as the board shows it. Sandbox names what its
// sessions run in.
type Status struct {
	Name    string    `json:"name"`
	Sandbox string    `json:"sandbox"`
	Slots   int       `json:"slots"`
	Running int       `json:"running"`
	Seen    time.Time `json:"seen,omitzero"`
}

// Clients lists the local client and every connected client.
func (f *Fleet) Clients() []Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []Status{{Name: LocalClient, Sandbox: f.Sandbox, Slots: f.LocalSlots, Running: f.localRunning}}
	for _, c := range f.clients {
		out = append(out, Status{Name: c.name, Sandbox: c.sandbox, Slots: c.slots, Running: c.running, Seen: c.seen})
	}
	return out
}

// Slots is how many sessions the local client and every connected client run
// at once, together.
func (f *Fleet) Slots() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expire()
	slots := 0
	if f.Local != nil {
		slots = f.LocalSlots
	}
	for _, c := range f.clients {
		slots += c.slots
	}
	return slots
}

func (f *Fleet) expire() {
	now := f.Now()
	for id, c := range f.clients {
		if now.Sub(c.seen) < Lease {
			continue
		}
		delete(f.clients, id)
		for _, p := range f.turns {
			if p.client == id {
				f.settle(p, abandoned(p, fmt.Sprintf("client %s stopped answering while it ran the session", c.name)))
			}
		}
	}
}

func (f *Fleet) choose(prefer string) (string, bool) {
	f.expire()
	free := func(name string) bool {
		if name == LocalClient {
			return f.Local != nil && f.localRunning < f.LocalSlots
		}
		c, ok := f.clients[name]
		return ok && c.running < c.slots
	}
	if prefer != "" && free(prefer) {
		return prefer, true
	}
	names := []string{LocalClient}
	for id := range f.clients {
		names = append(names, id)
	}
	for i := range names {
		name := names[(f.next+i)%len(names)]
		if free(name) {
			f.next = (f.next + i + 1) % len(names)
			return name, true
		}
	}
	return "", false
}

// Run places one session on a client and waits for it to end. A session that
// resumes a saved one goes back to the client that holds it when that client
// has a free slot.
func (f *Fleet) Run(ctx context.Context, req turns.Request) (turns.Result, error) {
	var where string
	for {
		f.mu.Lock()
		name, ok := f.choose(req.Turn.Client)
		if ok {
			where = name
			if name == LocalClient {
				f.localRunning++
			} else {
				f.clients[name].running++
			}
			f.mu.Unlock()
			break
		}
		wait := f.changed
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return turns.Result{}, ctx.Err()
		case <-wait:
		case <-time.After(5 * time.Second):
		}
	}
	if where == LocalClient {
		defer func() {
			f.mu.Lock()
			f.localRunning--
			f.notify()
			f.mu.Unlock()
		}()
		result, err := f.Local.Run(ctx, req)
		result.Client = LocalClient
		return result, err
	}
	p := &placed{req: req, client: where, done: make(chan Outcome, 1), offer: Offer{
		Turn: req.Turn.ID + "-" + strings.ToLower(rand.Text()[:10]), Thread: req.Turn.Thread, Attempt: req.Turn.Attempt, Type: req.Type.Name, Role: req.Type.Role, Writable: req.Type.Writable, Execute: req.Type.Execute, Web: req.Type.Web,
		System: req.System, Prompt: req.Prompt, Skills: req.Skills, Profile: req.Profile, Settings: req.Role, History: req.History,
	}}
	for _, tool := range req.Tools {
		p.offer.Tools = append(p.offer.Tools, OfferedTool{tool.Name, tool.Description, tool.Schema})
	}
	f.mu.Lock()
	f.turns[p.offer.Turn] = p
	f.notify()
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.turns, p.offer.Turn)
		if c := f.clients[where]; c != nil {
			c.running--
		}
		f.notify()
		f.mu.Unlock()
	}()
	var out Outcome
	select {
	case out = <-p.done:
	case <-ctx.Done():
		f.mu.Lock()
		gaveUp := !p.returned
		f.settle(p, abandoned(p, ""))
		f.mu.Unlock()
		out = <-p.done
		if gaveUp {
			result := turns.Result{Usage: out.usage()}
			if p.claimed {
				result.Abandoned = where
			}
			return result, ctx.Err()
		}
	}
	result := turns.Result{Reply: out.Reply, Session: out.Session, Backend: out.Backend, CostUSD: out.CostUSD, Client: where, Usage: out.usage()}
	if out.Error != "" {
		return result, errors.New(out.Error)
	}
	return result, nil
}

// Connect adds a client that runs up to slots sessions at once, each in the
// sandbox it names, or renews one that is connected. It returns the
// identifier the client uses in its later requests.
func (f *Fleet) Connect(name string, slots int, sandbox string) (string, error) {
	if name == "" || name == LocalClient || slots < 1 || sandbox == "" {
		return "", &core.Refused{Reason: "a client needs a name other than local, at least one slot and the sandbox its sessions run in"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if existing, ok := f.clients[name]; ok {
		existing.slots, existing.sandbox, existing.seen = slots, sandbox, f.Now()
		return name, nil
	}
	f.clients[name] = &client{name: name, sandbox: sandbox, slots: slots, seen: f.Now()}
	f.notify()
	return name, nil
}

// Claim waits up to wait for a turn placed on the client and returns its
// offer. Each call renews the client's lease.
func (f *Fleet) Claim(ctx context.Context, id string, wait time.Duration) (*Offer, error) {
	deadline := time.After(wait)
	for {
		f.mu.Lock()
		c, ok := f.clients[id]
		if !ok {
			f.mu.Unlock()
			return nil, &core.Refused{Reason: "this client is not connected; connect again"}
		}
		c.seen = f.Now()
		for _, p := range f.turns {
			if p.client == id && !p.claimed {
				p.claimed = true
				offer := p.offer
				f.mu.Unlock()
				return &offer, nil
			}
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, nil
		case <-changed:
		}
	}
}

func (f *Fleet) placed(id, turn string) (*placed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookup(id, turn)
}

func (f *Fleet) lookup(id, turn string) (*placed, error) {
	if c := f.clients[id]; c != nil {
		c.seen = f.Now()
	}
	p, ok := f.turns[turn]
	if !ok || p.client != id || p.returned {
		return nil, &core.Refused{Reason: "that turn is not running on this client; its result is not needed"}
	}
	return p, nil
}

// View writes the archive of a placed turn's view.
func (f *Fleet) View(id, turn string, w http.ResponseWriter) error {
	p, err := f.placed(id, turn)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/gzip")
	return Pack(p.req.View, w)
}

// Tool runs one tool call of a placed turn and returns the text the agent
// reads.
func (f *Fleet) Tool(ctx context.Context, id, turn, name string, input json.RawMessage) (string, error) {
	p, err := f.placed(id, turn)
	if err != nil {
		return "", err
	}
	for _, tool := range p.req.Tools {
		if tool.Name == name {
			return tool.Call(ctx, input)
		}
	}
	return "", &core.Refused{Reason: fmt.Sprintf("this turn has no tool %s", name)}
}

// MaxView is the largest archive a client may return a view in.
const MaxView = 4 << 30

// Return takes back a writable turn's view from the client.
func (f *Fleet) Return(id, turn string, r *http.Request) error {
	p, err := f.placed(id, turn)
	if err != nil {
		return err
	}
	if !p.req.Type.Writable {
		return &core.Refused{Reason: "this turn's view is read-only, so it is not taken back"}
	}
	return Unpack(http.MaxBytesReader(nil, r.Body, MaxView), p.req.View)
}

// Finish records the end of a placed turn's session. The turn is named as
// its offer named it, so an outcome of a placement the service stopped
// waiting for is refused.
func (f *Fleet) Finish(id, turn string, out Outcome) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.lookup(id, turn)
	if err != nil {
		return err
	}
	if !p.claimed {
		return &core.Refused{Reason: "no client claimed that turn, so it has no result yet"}
	}
	f.settle(p, out)
	return nil
}
