// Package server composes the service: the store, the state core, the spine,
// the kinds, the scheduler and the HTTP API listed in Routes.
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	corejev "github.com/kpenfound/agentcore/jev"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/decide"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/initiative"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/memory"
	"github.com/kpenfound/osmia/internal/outbox"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/research"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/telemetry"
	"github.com/kpenfound/osmia/internal/traces"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/upgrade"
	"github.com/kpenfound/osmia/internal/workspace"
)

// Options is what a service is built from. Sessions, GitHosts, Pulls, Issues
// and Statuses are the boundaries to the outside: the machines that run
// agents, the repository hosts and the CI services. GitHosts, Pulls and Issues
// are keyed by the repository host a project selects (for example
// flow.GitHubHost); a project with no host selection resolves to GitHub.
type Options struct {
	Root     string
	GitHosts map[string]workspace.Host
	Config   *config.Config
	Sessions turns.Sessions
	Pulls    map[string]pulls.Client
	Issues   map[string]flow.Issues
	Statuses map[string]flow.Statuses
	Sign     flow.Signer
	// Jev, when not nil, answers Jev's questions in place of the
	// configured API.
	Jev corejev.Provider
	// Rerun asks the check service to run a pull request's checks again.
	Rerun flow.Rerunner
	// HTTP sends notifications and Hearsay posts; nil uses the default
	// client.
	HTTP *http.Client
	Now  func() time.Time
	Log  *slog.Logger
	// Tick and Sweep override the scheduler's timers.
	Tick  time.Duration
	Sweep time.Duration
	// OpenAPI returns the document GET /v1/openapi.json serves; nil builds
	// it once from Routes.
	OpenAPI func() ([]byte, error)
}

// Server is one running service.
type Server struct {
	Store     *store.Store
	Core      *core.Core
	Flow      *flow.Factory
	Scheduler *scheduler.Scheduler
	Decider   *decide.Decider
	Fleet     *fleet.Fleet
	Config    *config.Config
	Traces    traces.Reader

	now       func() time.Time
	http      *http.Client
	log       *slog.Logger
	board     atomic.Pointer[Board]
	connectMu sync.Mutex
	rebuildMu sync.Mutex
	dirty     chan struct{}
	paused    atomic.Bool
	events    *hub
	describe  func() ([]byte, error)
	upgrade   func(context.Context)
	retryGit  bool
}

// New opens the store under the root and wires the service. It fails when
// the transition table names something nothing implements.
func New(ctx context.Context, o Options) (*Server, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Config == nil {
		o.Config = config.Default()
	}
	if o.OpenAPI == nil {
		o.OpenAPI = sync.OnceValues(func() ([]byte, error) { return BuildOpenAPI(Routes) })
	}
	root, err := filepath.Abs(o.Root)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(ctx, root, o.Now)
	if err != nil {
		return nil, err
	}
	if err := st.CleanFlakeOutputs(ctx, ""); err != nil {
		o.Log.Error("cleanup of deleted flake output failed", "error", err)
	}
	c := core.New(machine.Spine())
	c.StallAfter = o.Config.Budget.StallAfter.D()
	slots := o.Config.Capacity.Turns
	if o.Config.Capacity.LocalSlots != nil {
		slots = *o.Config.Capacity.LocalSlots
	}
	var localGit, retryGit bool
	if o.Sessions != nil && slots > 0 {
		localGit, retryGit = sessions.ProbeGit(ctx, o.Config.Sandbox.Provider, o.Log)
	}
	placement := fleet.New(o.Sessions, slots, o.Config.Sandbox.Provider, localGit, o.Now)
	web, err := research.New(o.Config.Research, o.HTTP)
	if err != nil {
		st.Close()
		return nil, err
	}
	runner := &turns.Runner{Store: st, Core: c, Config: o.Config, Research: web}
	f := flow.New(&flow.Factory{Workers: func() any { return placement.Clients() }, Root: root, GitHosts: o.GitHosts, Store: st, Core: c, Config: o.Config, Turns: runner, Pulls: o.Pulls, Issues: o.Issues, Statuses: o.Statuses, Sign: o.Sign, Rerun: o.Rerun, Memory: memory.New(o.Config.Hearsay, o.HTTP), Now: o.Now})
	features := feature.Register(f)
	runUpgrade, err := upgrade.Prepare(ctx, f, o.Log)
	if err != nil {
		st.Close()
		return nil, err
	}
	if err := c.Ready(); err != nil {
		st.Close()
		return nil, err
	}
	s := &Server{Store: st, Core: c, Flow: f, Fleet: placement, Config: o.Config, now: o.Now, http: o.HTTP, log: o.Log, dirty: make(chan struct{}, 1), events: newHub(), describe: o.OpenAPI}
	s.upgrade = runUpgrade
	s.retryGit = retryGit
	s.Traces = traces.Reader{Config: o.Config.TelemetryRead}
	initiative.Register(f, s.Traces)
	judge := decide.NewJudge(o.Config.Jev, o.Jev)
	s.Decider = decide.New(st, c, o.Config.Jev, judge, o.Log)
	c.Jev = s.Decider.Enabled()
	s.Scheduler = &scheduler.Scheduler{Store: st, Core: c, Config: o.Config, Turns: runner, Flow: f, Log: o.Log, Now: o.Now, Tick: o.Tick, Sweep: o.Sweep, Fleet: placement}
	s.Scheduler.Init(s.paused.Load)
	if err := st.Update(ctx, features.Resume); err != nil {
		st.Close()
		return nil, err
	}
	if err := st.Update(ctx, f.RefreshDeliveryDecisions); err != nil {
		st.Close()
		return nil, err
	}
	if err := st.Update(ctx, s.retireFlakeFixes); err != nil {
		st.Close()
		return nil, err
	}
	if err := st.Update(ctx, f.RefreshBudgetQuotes); err != nil {
		st.Close()
		return nil, err
	}
	local := placement.Clients()[0]
	if err := st.Update(ctx, func(tx *store.Tx) error { return tx.AdvertiseBuilder(local.Name, local.Native()) }); err != nil {
		st.Close()
		return nil, err
	}
	if err := s.logWaitingProjects(ctx); err != nil {
		st.Close()
		return nil, err
	}
	if err := s.loadPause(ctx); err != nil {
		st.Close()
		return nil, err
	}
	if err := s.rebuild(ctx); err != nil {
		st.Close()
		return nil, err
	}
	st.Subscribe(func(store.Change) {
		select {
		case s.dirty <- struct{}{}:
		default:
		}
	})
	return s, nil
}

func (s *Server) logWaitingProjects(ctx context.Context) error {
	return s.Store.View(ctx, func(r *store.Reader) error {
		projects, err := r.ByKind(string(machine.Project))
		if err != nil {
			return err
		}
		for _, project := range projects {
			var data flow.ProjectData
			if err := project.Decode(&data); err != nil {
				return err
			}
			if _, err := s.Flow.GitHostOf(data); err != nil {
				s.log.Warn("project waits for its repository host", "project", project.ID, "name", project.Name, "host", data.Host, "error", err.Error())
			}
		}
		return nil
	})
}

func (s *Server) retireFlakeFixes(tx *store.Tx) error {
	open, err := tx.Reader().OpenDecisions()
	if err != nil {
		return err
	}
	for _, decision := range open {
		if decision.Kind == "flake" {
			if err := s.Core.Withdraw(tx, decision.ID, "flaky checks require no decision"); err != nil {
				return err
			}
		}
	}
	projects, err := tx.Reader().ByKind(string(machine.Project))
	if err != nil {
		return err
	}
	for _, project := range projects {
		var data map[string]json.RawMessage
		if err := project.Decode(&data); err != nil {
			return err
		}
		if _, ok := data["flake_fixes"]; ok {
			delete(data, "flake_fixes")
			if _, err := tx.SetData(project, data); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run runs the scheduler and keeps the board current until the context ends.
func (s *Server) Run(ctx context.Context) error {
	if s.retryGit {
		var probe sync.WaitGroup
		probe.Go(func() {
			if sessions.RetryGit(ctx, s.Config.Sandbox.Provider, s.log) {
				s.Fleet.EnableLocalGit()
				s.Scheduler.Wake()
			}
		})
		defer probe.Wait()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.dirty:
				if err := s.rebuild(ctx); err != nil && ctx.Err() == nil {
					s.log.Error("board rebuild failed", "error", err.Error())
				}
			}
		}
	}()
	sending := make(chan struct{})
	go func() {
		defer close(sending)
		(&outbox.Sender{Store: s.Store, Hearsay: s.Config.Hearsay, Notify: s.Config.Notify, Log: s.log, Now: s.now, HTTP: s.http, Every: s.Scheduler.Tick, Backoff: s.Scheduler.Tick}).Run(ctx)
	}()
	exporting := make(chan struct{})
	go func() {
		defer close(exporting)
		(&telemetry.Exporter{Store: s.Store, Endpoint: s.Config.Telemetry.Endpoint, HTTP: s.http, Log: s.log, Every: s.Scheduler.Tick}).Run(ctx)
	}()
	deciding := make(chan struct{})
	go func() { defer close(deciding); s.Decider.Run(ctx) }()
	upgraded := make(chan struct{})
	go func() { defer close(upgraded); s.upgrade(ctx) }()
	err := s.Scheduler.Run(ctx)
	<-upgraded
	<-done
	<-deciding
	<-sending
	<-exporting
	return err
}

// Close closes the store.
func (s *Server) Close() error { return s.Store.Close() }

// Board is the current state the API serves reads from: every subject, open
// decision, active turn and active operation, as of one commit. Queue lists
// the designs waiting in the factory queue, front first.
type Board struct {
	Sandbox      string                       `json:"sandbox,omitempty"`
	BuilderHosts map[string]store.BuilderHost `json:"builder_hosts,omitempty"`
	AsOf         time.Time                    `json:"as_of"`
	Paused       bool                         `json:"paused"`
	Subjects     []store.Subject              `json:"subjects"`
	Decisions    []store.Decision             `json:"decisions"`
	Turns        []store.Turn                 `json:"turns"`
	Operations   []store.Operation            `json:"operations"`
	Queue        []flow.QueueItem             `json:"queue"`
}

func (s *Server) rebuild(ctx context.Context) error {
	s.rebuildMu.Lock()
	defer s.rebuildMu.Unlock()
	b := &Board{AsOf: s.now().UTC(), Sandbox: s.Config.Sandbox.Provider}
	err := s.Store.View(ctx, func(r *store.Reader) (err error) {
		paused, err := r.Setting(flow.PausedSetting)
		if err != nil {
			return err
		}
		s.paused.Store(paused == "true")
		b.Paused = paused == "true"
		if b.BuilderHosts, err = r.BuilderHosts(); err != nil {
			return err
		}
		if b.Subjects, err = r.All(); err != nil {
			return err
		}
		if b.Decisions, err = r.OpenDecisions(); err != nil {
			return err
		}
		if b.Turns, err = r.ActiveTurns(); err != nil {
			return err
		}
		b.Operations, err = r.ActiveOperations()
		return err
	})
	if err != nil {
		return err
	}
	if b.Subjects == nil {
		b.Subjects = []store.Subject{}
	}
	for i, subject := range b.Subjects {
		if subject.Kind != string(machine.Project) {
			continue
		}
		var data flow.ProjectData
		if err := subject.Decode(&data); err != nil {
			return err
		}
		if b.Subjects[i].Data, err = json.Marshal(data); err != nil {
			return err
		}
	}
	if b.Queue, err = flow.QueueOrder(b.Subjects); err != nil {
		return err
	}
	if b.Queue == nil {
		b.Queue = []flow.QueueItem{}
	}
	if b.Decisions == nil {
		b.Decisions = []store.Decision{}
	}
	if b.Turns == nil {
		b.Turns = []store.Turn{}
	}
	if b.Operations == nil {
		b.Operations = []store.Operation{}
	}
	s.board.Store(b)
	s.events.publish()
	return nil
}

// Current returns the board. It takes no lock and reads no database.
func (s *Server) Current() *Board { return s.board.Load() }

func (s *Server) loadPause(ctx context.Context) error {
	return s.Store.View(ctx, func(r *store.Reader) error {
		value, err := r.Setting(flow.PausedSetting)
		s.paused.Store(value == "true")
		return err
	})
}

// SetPaused pauses or resumes the factory. A paused factory starts no turn
// and no operation; what is running finishes.
func (s *Server) SetPaused(ctx context.Context, paused bool) error {
	value := "false"
	if paused {
		value = "true"
	}
	if err := s.Store.Update(ctx, func(tx *store.Tx) error { return tx.SetSetting(flow.PausedSetting, value) }); err != nil {
		return err
	}
	s.paused.Store(paused)
	s.Scheduler.Wake()
	return s.rebuild(ctx)
}
