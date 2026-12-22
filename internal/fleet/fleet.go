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
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/buildinfo"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/sessiontiming"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

// LocalClient is the name of the service's own machine as a client.
const LocalClient = "local"

// Lease is how long the service waits for contact before dropping a client.
const Lease = 2 * time.Minute

// Offer is one turn offered to a client: everything it needs to run the
// session except the view, which it downloads, and the tool handlers, which
// stay with the service. Turn names this one placement of the turn: the
// turn's ID followed by a suffix of the placement's own. The client names it
// in every request about the session, so a request about a placement the
// service stopped waiting for is refused even after the same turn is placed
// on the same client again.
type Offer struct {
	TimingSchema int            `json:"timing_schema,omitempty"`
	BuilderHost  string         `json:"builder_host,omitempty"`
	BuilderID    string         `json:"builder_id,omitempty"`
	Turn         string         `json:"turn"`
	Thread       string         `json:"thread"`
	Attempt      int            `json:"attempt"`
	Type         string         `json:"type"`
	Role         string         `json:"role"`
	Writable     bool           `json:"writable"`
	Execute      bool           `json:"execute"`
	Git          bool           `json:"git,omitempty"`
	Commands     bool           `json:"commands,omitempty"`
	Web          bool           `json:"web"`
	System       string         `json:"system"`
	Prompt       string         `json:"prompt"`
	Skills       []string       `json:"skills,omitempty"`
	Profile      config.Profile `json:"profile"`
	Settings     config.Role    `json:"settings"`
	History      string         `json:"history,omitempty"`
	Tools        []OfferedTool  `json:"tools"`
}

// OfferedTool describes one tool of an offered turn.
type OfferedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Limit reports the reason a session stopped and the reset time, if known.
type Limit struct {
	Why   string    `json:"why"`
	Until time.Time `json:"until,omitzero"`
}

// Outcome is what a client reports when a session ended. The token counts are summed over the agentcore invocations
// that reported usage. Sessions is how many invocations the client ran and
// Unreported how many of them reported no usage. An outcome without Sessions
// is read as one session of unknown usage, because the client that sent it
// did not say whether it ran.
type Outcome struct {
	Timing           *sessiontiming.Batch `json:"timing,omitempty"`
	Reply            string               `json:"reply"`
	Session          string               `json:"session,omitempty"`
	Backend          string               `json:"backend,omitempty"`
	CostUSD          float64              `json:"cost_usd,omitempty"`
	Error            string               `json:"error,omitempty"`
	Limit            *Limit               `json:"limit,omitempty"`
	TokensInput      int64                `json:"tokens_input,omitempty"`
	TokensCacheRead  int64                `json:"tokens_cache_read,omitempty"`
	TokensCacheWrite int64                `json:"tokens_cache_write,omitempty"`
	TokensOutput     int64                `json:"tokens_output,omitempty"`
	Sessions         *int                 `json:"sessions,omitempty"`
	Unreported       int                  `json:"unreported"`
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
	out := Outcome{Error: reason, Sessions: &sessions, Unreported: sessions}
	if p.claimed {
		out.Timing = &sessiontiming.Batch{SchemaVersion: sessiontiming.Schema, Reason: sessiontiming.LostReport}
	}
	return out
}

type placed struct {
	host     store.BuilderHost
	sandbox  string
	handlers map[string][]agent.CallTiming
	req      turns.Request
	offer    Offer
	client   string
	claimed  bool
	returned bool
	upload   string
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
	identity    Identity
	builderHost string
	name        string
	sandbox     string
	git         bool
	gitLimited  bool
	slots       int
	running     int
	seen        time.Time
}

// Fleet places sessions on compatible clients.
type Fleet struct {
	local    client
	sessions turns.Sessions
	now      func() time.Time

	mu      sync.Mutex
	clients map[string]*client
	turns   map[string]*placed
	changed chan struct{}
	next    int
}

func builderHost(r turns.Sessions) string {
	if h, ok := r.(interface{ BuilderHost() string }); ok {
		return h.BuilderHost()
	}
	return ""
}

// New returns a fleet with the local client only.
func New(local turns.Sessions, slots int, sandbox string, git bool, now func() time.Time) *Fleet {
	if now == nil {
		now = time.Now
	}
	return &Fleet{
		local:    client{identity: identity(local), builderHost: builderHost(local), name: LocalClient, slots: slots, sandbox: sandbox, git: git},
		sessions: local, now: now,
		clients: map[string]*client{}, turns: map[string]*placed{}, changed: make(chan struct{}),
	}
}

// EnableLocalGit admits Git turns after a successful local probe.
func (f *Fleet) EnableLocalGit() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.local.git = true
}

func (f *Fleet) notify() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// Status is one client as the board shows it. Sandbox names what its
// sessions run in.
type Status struct {
	Identity    Identity  `json:"identity,omitzero"`
	Git         bool      `json:"git,omitempty"`
	BuilderHost string    `json:"builder_host,omitempty"`
	Name        string    `json:"name"`
	Sandbox     string    `json:"sandbox"`
	Slots       int       `json:"slots"`
	Running     int       `json:"running"`
	Seen        time.Time `json:"seen,omitzero"`
}

// Clients lists the local client and every connected client.
func (f *Fleet) Clients() []Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []Status{{Identity: f.local.identity, Git: f.local.git, BuilderHost: f.local.builderHost, Name: LocalClient, Sandbox: f.local.sandbox, Slots: f.local.slots, Running: f.local.running}}
	for _, c := range f.clients {
		out = append(out, Status{Identity: c.identity, Git: c.git, BuilderHost: c.builderHost, Name: c.name, Sandbox: c.sandbox, Slots: c.slots, Running: c.running, Seen: c.seen})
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
	if f.sessions != nil {
		slots = f.local.slots
	}
	for _, c := range f.clients {
		slots += c.slots
	}
	return slots
}

func (f *Fleet) expire() {
	now := f.now()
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

// Slot holds a place on one client for a turn and its fallback sessions.
type Slot struct {
	host   store.BuilderHost
	fleet  *Fleet
	client *client
}

// Reserve takes a compatible slot before the scheduler claims the turn.
// It returns nil when the turn must stay queued.
func (f *Fleet) Reserve(prefer string, git bool) *Slot {
	slot, _ := f.ReserveFor(prefer, git, store.BuilderHost{})
	return slot
}

// ReserveFor selects only workers that enforce the requested builder placement.
// It reports false if the requested native environment is unavailable.
func (f *Fleet) ReserveFor(prefer string, git bool, host store.BuilderHost) (*Slot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expire()
	if host.Environment != "" {
		chosen := f.nativeClient(host)
		if chosen == nil {
			return nil, false
		}
		if chosen.running >= chosen.slots {
			return nil, true
		}
		f.next++
		chosen.running++
		return &Slot{host: host, fleet: f, client: chosen}, true
	}

	var available []*client
	consider := func(c *client) {
		if c.running < c.slots && (!git || c.git) {
			available = append(available, c)
		}
	}
	if f.sessions != nil {
		consider(&f.local)
	}
	for _, c := range f.clients {
		consider(c)
	}
	if len(available) == 0 {
		return nil, true
	}
	chosen := available[f.next%len(available)]
	f.next++
	for _, c := range available {
		if c.name == prefer {
			chosen = c
			break
		}
		if !c.git && chosen.git {
			chosen = c
		}
	}
	chosen.running++
	return &Slot{fleet: f, client: chosen}, true
}

// Supports reports whether the requested native environment is present, even if busy.
func (f *Fleet) Supports(host store.BuilderHost) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expire()
	return host.Environment != "" && f.nativeClient(host) != nil
}

func (f *Fleet) nativeClient(host store.BuilderHost) *client {
	if host.Worker == LocalClient {
		if f.sessions != nil && f.local.native() == host {
			return &f.local
		}
		return nil
	}
	if c := f.clients[host.Worker]; c != nil && c.native() == host {
		return c
	}
	return nil
}

// Release makes the slot available to another turn.
func (s *Slot) Release() {
	f := s.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	s.client.running--
}

// Run places one session on the reserved client and waits for it to end.
func (s *Slot) Run(ctx context.Context, req turns.Request) (turns.Result, error) {
	f := s.fleet
	if s.host.Environment != "" && !turns.BuilderPlacement(req.Type.Name, req.Type.Role) {
		return turns.Result{}, errors.New("native placement is for builder assignments only")
	}
	req.BuilderHost = s.host.Environment
	if s.client == &f.local {
		result, err := f.sessions.Run(ctx, req)
		result.Client = LocalClient
		return result, err
	}
	where := s.client.name
	p := &placed{host: s.host, req: req, client: where, done: make(chan Outcome, 1), offer: Offer{
		BuilderID: s.host.BuilderID, BuilderHost: req.BuilderHost, Turn: req.Turn.ID + "-" + strings.ToLower(rand.Text()[:10]), Thread: req.Turn.Thread, Attempt: req.Turn.Attempt, Type: req.Type.Name, Role: req.Type.Role, Writable: req.Type.Writable, Execute: req.Type.Execute, Web: req.Type.Web,
		Git: req.Type.Git, Commands: req.Type.Commands,
		System: req.System, Prompt: req.Prompt, Skills: req.Skills, Profile: req.Profile, Settings: req.Role, History: req.History,
	}}
	if req.Timing != nil {
		p.offer.TimingSchema = sessiontiming.Schema
	}
	for _, tool := range req.Tools {
		p.offer.Tools = append(p.offer.Tools, OfferedTool{tool.Name, tool.Description, tool.Schema})
	}
	f.mu.Lock()
	if f.clients[where] != s.client {
		f.mu.Unlock()
		return turns.Result{}, fmt.Errorf("client %s became unavailable before the session started", where)
	}
	if req.BuilderHost != "" && s.client.native() != s.host {
		f.mu.Unlock()
		return turns.Result{}, fmt.Errorf("client %s no longer supports %s", where, req.BuilderHost)
	}
	if req.BuilderHost == "" && req.Type.UsesGit() && !s.client.git {
		out := s.client.noGit(p)
		f.mu.Unlock()
		return out.result(where, req.Role.Profile)
	}
	p.sandbox = s.client.sandbox
	if p.host.Environment != "" {
		p.sandbox = config.SandboxConfined
	}
	f.turns[p.offer.Turn] = p
	f.notify()
	f.mu.Unlock()
	var out Outcome
	gaveUp := false
	select {
	case out = <-p.done:
	case <-ctx.Done():
		f.mu.Lock()
		gaveUp = !p.returned
		f.settle(p, abandoned(p, ""))
		f.mu.Unlock()
		out = <-p.done
	}
	if req.Timing != nil {
		req.Timing(p.timing(out.Timing))
	}
	if p.upload != "" {
		defer os.RemoveAll(p.upload)
	}
	if gaveUp {
		result := turns.Result{Usage: out.usage()}
		if p.claimed {
			result.Abandoned = where
		}
		return result, ctx.Err()
	}
	if out.Error == "" && p.upload != "" {
		if err := workspace.MirrorProject(p.upload, req.View); err != nil {
			out.Error = "keep returned files: " + err.Error()
		}
	}
	return out.result(where, req.Role.Profile)
}

func (out Outcome) result(where, profile string) (turns.Result, error) {
	result := turns.Result{Reply: out.Reply, Session: out.Session, Backend: out.Backend, CostUSD: out.CostUSD, Client: where, Usage: out.usage()}
	if out.Error != "" {
		return result, errors.New(out.Error)
	}
	if out.Limit != nil {
		return result, &turns.Limited{Profile: profile, Why: out.Limit.Why, Until: out.Limit.Until}
	}
	return result, nil
}

func (c *client) noGit(p *placed) Outcome {
	if c.gitLimited {
		return Outcome{Limit: &Limit{Why: sessions.RegistryLimit}, Sessions: new(int)}
	}
	return abandoned(p, "the client reconnected without Git support")
}

// Identity describes the worker binary and host, not the software inside a sandbox.
type Identity struct {
	BuilderID string `json:"builder_id,omitempty"`
	Platform  string `json:"platform"`
	Version   string `json:"version"`
	Commit    string `json:"commit"`
}

func identity(s turns.Sessions) Identity {
	var id string
	if h, ok := s.(interface{ BuilderID() string }); ok {
		id = h.BuilderID()
	}
	return Identity{BuilderID: id, Platform: runtime.GOOS + "/" + runtime.GOARCH, Version: buildinfo.Version, Commit: buildinfo.Commit}
}

// Native returns the worker's eligible native environment or the zero value.
func (s Status) Native() store.BuilderHost {
	os, arch, _ := strings.Cut(s.Identity.Platform, "/")
	platform, capability, _ := strings.Cut(s.BuilderHost, "/")
	if s.Slots < 1 || s.Sandbox != config.SandboxSbx || s.Identity.BuilderID == "" || arch == "" || (os != "darwin" && os != "linux") || os != platform || capability == "" || strings.ContainsAny(capability, "/ \t\r\n") {
		return store.BuilderHost{}
	}
	return store.BuilderHost{Worker: s.Name, Platform: s.Identity.Platform, Environment: s.BuilderHost, BuilderID: s.Identity.BuilderID}
}

func (c *client) native() store.BuilderHost {
	return Status{Name: c.name, Identity: c.identity, Slots: c.slots, Sandbox: c.sandbox, BuilderHost: c.builderHost}.Native()
}

// ConnectRequest advertises one machine's sandbox, slots and Git capability.
type ConnectRequest struct {
	Identity    Identity `json:"identity,omitzero"`
	BuilderHost string   `json:"builder_host,omitempty"`
	Git         bool     `json:"git,omitempty"`
	GitLimited  bool     `json:"git_limited,omitempty"`
	Name        string   `json:"name"`
	Sandbox     string   `json:"sandbox"`
	Slots       int      `json:"slots"`
}

// Connect adds a client that runs up to slots sessions at once, each in the
// sandbox it names, or renews one that is connected. It returns the
// identifier the client uses in its later requests.
func (f *Fleet) Connect(in ConnectRequest) (string, error) {
	if in.Name == "" || in.Name == LocalClient || in.Slots < 1 || in.Sandbox == "" {
		return "", &core.Refused{Reason: "a client needs a name other than local, at least one slot and the sandbox its sessions run in"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expire()
	c := f.clients[in.Name]
	if c == nil {
		c = &client{name: in.Name}
		f.clients[in.Name] = c
	}
	c.identity, c.builderHost = in.Identity, in.BuilderHost
	c.slots, c.sandbox, c.seen = in.Slots, in.Sandbox, f.now()
	c.git, c.gitLimited = in.Git && !in.GitLimited, in.GitLimited
	for _, p := range f.turns {
		if p.client != in.Name || p.claimed {
			continue
		}
		if p.req.BuilderHost != "" {
			if p.host != c.native() {
				f.settle(p, abandoned(p, "the client reconnected without its requested builder environment"))
			}
		} else if !c.git && p.req.Type.UsesGit() {
			f.settle(p, c.noGit(p))
		}
	}
	f.notify()
	return in.Name, nil
}

// Renew keeps a connected client's placements without claiming another turn.
func (f *Fleet) Renew(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.renew(id)
}

func (f *Fleet) renew(id string) error {
	f.expire()
	c := f.clients[id]
	if c == nil {
		return &core.Refused{Reason: "this client is not connected; connect again"}
	}
	c.seen = f.now()
	return nil
}

// Claim waits up to wait for a turn placed on the client and returns its
// offer. Each call renews the client's lease.
func (f *Fleet) Claim(ctx context.Context, id string, wait time.Duration) (*Offer, error) {
	if err := f.Renew(id); err != nil {
		return nil, err
	}
	deadline := time.After(wait)
	for {
		f.mu.Lock()
		for _, p := range f.turns {
			if p.client == id && !p.claimed {
				p.claimed = true
				if p.host.Environment == "" {
					p.sandbox = f.clients[id].sandbox
				}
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
	if err := f.renew(id); err != nil {
		return nil, err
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
	return pack(p.req.View, w, p.req.Type.UsesGit())
}

// Tool runs one tool call of a placed turn and returns the text the agent
// reads.
func (f *Fleet) Tool(ctx context.Context, id, turn, name string, input json.RawMessage) (string, error) {
	p, err := f.placed(id, turn)
	if err != nil {
		return "", err
	}
	for _, tool := range p.req.Tools {
		if tool.Name != name {
			continue
		}
		token := sessiontiming.ForwardToken(ctx)
		if token == "" {
			return tool.Call(ctx, input)
		}
		start := time.Now()
		text, err := tool.Call(ctx, input)
		f.recordHandler(p, token, time.Since(start), err)
		return text, err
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
	dir, err := os.MkdirTemp("", "osmia-return-")
	if err != nil {
		return err
	}
	if err := Unpack(http.MaxBytesReader(nil, r.Body, MaxView), dir); err != nil {
		os.RemoveAll(dir)
		return err
	}
	f.mu.Lock()
	if p.returned || p.upload != "" {
		f.mu.Unlock()
		os.RemoveAll(dir)
		return &core.Refused{Reason: "the service is no longer waiting for this view"}
	}
	p.upload = dir
	f.mu.Unlock()
	return nil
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
	if out.Error == "" && p.req.Type.Writable && p.upload == "" {
		out.Error = "the session did not return its writable view"
	}
	f.settle(p, out)
	return nil
}
