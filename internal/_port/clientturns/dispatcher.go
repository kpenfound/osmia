// Package clientturns runs turns on clients that connected to the service
// over the tailnet. A turn's session runs on the client's machine, with the
// client's own view and skills; the service keeps everything else: the trace,
// the tool handlers and their audit, every git write, and the capture of the
// view the client returns.
//
// The Dispatcher offers a turn to a client through the fleet registry, hands
// the client its view (a commit to fetch, or an archive), relays the client's
// tool calls to the turn's own MCP endpoint, carries out the view and skill
// operations the tools make on the client's machine, takes the finished view
// and the result back, and answers each return definitively: accepted, already
// recorded or superseded.
package clientturns

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/activity"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/filetransport"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

// The waits of turn dispatch. They are engineering choices, not settings.
const (
	// DefaultOfferWait is how long a client has to claim an offered turn.
	DefaultOfferWait = time.Minute
	// DefaultLateWait is how long the service waits, after a client's lease
	// ends, for the view the client returns, before it starts the recovery of
	// the interrupted turn.
	DefaultLateWait = 3 * time.Minute
	// DefaultViewWait is how long the service waits for a view that a client
	// that sent its result, or was told to cancel, still has to send.
	DefaultViewWait = 30 * time.Second
	// DefaultHold is how long a turn a previous service session started on a
	// client is held for the client to reattach it.
	DefaultHold = fleet.DefaultGrace
)

// The limits on the session files a result returns.
const (
	maxSessionFiles = 64
	maxSessionBytes = 8 << 20
)

// Binding is what a project supplies for turns that finish without the
// goroutine that started them, as after a restart: its trace, its thread
// runner and its capture of a returned view.
type Binding struct {
	Repository *trace.Repository
	Runner     thread.Runner
	Capture    func(context.Context, coreadapter.Scope, *isolation.FileView, coreadapter.SessionResult) error
	// Rehost hosts a turn's tools again, over the files that reach its client,
	// for a turn that reattaches after a restart.
	Rehost func(context.Context, coreadapter.Scope, isolation.Files, coreadapter.Capabilities) (coreadapter.Endpoint, coreadapter.Lease, error)
}

// Dispatcher dispatches turns to the clients of a fleet.
type Dispatcher struct {
	Fleet     *fleet.Registry
	Transfers *filetransport.Registry
	Relay     *Relay
	Activity  *activity.Registry
	// Directory holds a record of every turn offered to a client, which
	// outlives the process: the turn's client, the digest of its token and where
	// its trace is. Views is the directory finished views are kept under until
	// they are captured.
	Directory string
	Views     string
	Now       func() time.Time

	OfferWait, LateWait, ViewWait, Hold time.Duration

	mu       sync.Mutex
	bindings map[config.ProjectID]Binding
	states   map[string]*turnState
	choose   Chooser
}

// Chooser chooses the node a turn runs on. It reports false to run the turn on
// the built-in local client.
type Chooser func(ctx context.Context, scope coreadapter.Scope, profile coreadapter.Profile) (fleet.Identity, bool)

// SetChooser sets how turns are placed. Without one every turn runs on the
// built-in local client.
func (d *Dispatcher) SetChooser(c Chooser) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.choose = c
}

// Placer places each turn on the client the chooser picks. It returns no
// client for a turn that runs on the built-in local client, which the turn's
// own engine then runs in this process.
func (d *Dispatcher) Placer() isolation.Placer {
	return func(ctx context.Context, scope coreadapter.Scope, profile coreadapter.Profile) (isolation.Client, error) {
		d.mu.Lock()
		choose := d.choose
		d.mu.Unlock()
		if choose != nil {
			if node, remote := choose(ctx, scope, profile); remote {
				return d.Remote(node), nil
			}
		}
		return nil, nil
	}
}

// New returns a dispatcher and connects it to its fleet and file transport.
func New(d Dispatcher) *Dispatcher {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.OfferWait <= 0 {
		d.OfferWait = DefaultOfferWait
	}
	if d.LateWait <= 0 {
		d.LateWait = DefaultLateWait
	}
	if d.ViewWait <= 0 {
		d.ViewWait = DefaultViewWait
	}
	if d.Hold <= 0 {
		d.Hold = DefaultHold
	}
	if d.Relay == nil {
		d.Relay = NewRelay()
	}
	out := &Dispatcher{Fleet: d.Fleet, Transfers: d.Transfers, Relay: d.Relay, Activity: d.Activity, Directory: d.Directory, Views: d.Views, Now: d.Now,
		OfferWait: d.OfferWait, LateWait: d.LateWait, ViewWait: d.ViewWait, Hold: d.Hold,
		bindings: map[config.ProjectID]Binding{}, states: map[string]*turnState{}}
	if out.Fleet != nil {
		out.Fleet.SetHooks(out.Hooks())
	}
	if out.Transfers != nil {
		out.Transfers.SetLookup(out.lookup)
	}
	return out
}

// Hooks are the fleet hooks that connect the protocol to turn dispatch.
func (d *Dispatcher) Hooks() fleet.Hooks {
	return fleet.Hooks{BeforeStart: d.beforeStart, Progress: d.progress, Reattach: d.reattach, Result: d.result, LeaseEnded: d.leaseEnded}
}

// Bind supplies what a project's turns need to finish without their
// goroutine.
func (d *Dispatcher) Bind(project config.ProjectID, b Binding) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bindings[project] = b
}

func (d *Dispatcher) binding(project config.ProjectID) (Binding, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.bindings[project]
	return b, ok
}

// Remote returns the client of a tailnet node: turns placed on it run on that
// node's machine.
func (d *Dispatcher) Remote(node fleet.Identity) isolation.Client {
	return &remote{d: d, node: node}
}

type turnRecord struct {
	Task       admission.Reference `json:"task"`
	ClaimToken string              `json:"claim_token,omitempty"`
	Attempt    int                 `json:"attempt,omitempty"`
	Invoked    bool                `json:"invoked,omitempty"`
	Turn       string              `json:"turn"`
	Project    string              `json:"project"`
	Workstream string              `json:"workstream"`
	Unit       string              `json:"unit,omitempty"`
	Thread     string              `json:"thread"`
	Agent      string              `json:"agent"`
	Role       string              `json:"role"`
	Node       string              `json:"node"`
	Name       string              `json:"name,omitempty"`
	TokenSum   string              `json:"token_sum"`
	ReturnView bool                `json:"return_view,omitempty"`
	Directory  string              `json:"session_directory,omitempty"`
	At         time.Time           `json:"at"`
	// Capabilities and Skills are what the turn's tools were granted and whether
	// it was given skills, which hosting them again after a restart needs.
	Capabilities coreadapter.Capabilities `json:"capabilities"`
	Skills       bool                     `json:"skills,omitempty"`
}

func (r turnRecord) scope() coreadapter.Scope {
	return coreadapter.Scope{Project: r.Project, Workstream: r.Workstream, Unit: r.Unit, Thread: r.Thread, Turn: r.Turn, Role: r.Role}
}

func (r turnRecord) viewPrefix() string {
	if r.ClaimToken == "" {
		return "turn-"
	}
	return fmt.Sprintf("turn-%s-%d-", filetransport.TokenSum(r.ClaimToken), r.Attempt)
}

func (d *Dispatcher) recordPath(turn string) string {
	return filepath.Join(d.Directory, "turns", turn+".json")
}

func (d *Dispatcher) saveRecord(r turnRecord) error {
	if d.Directory == "" {
		return nil
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeDurable(d.recordPath(r.Turn), data)
}

func (d *Dispatcher) resultPath(turn string) string {
	return filepath.Join(d.Directory, "results", turn+".json")
}

// saveResult stores a turn's complete result, flushed to disk, so that a
// result the service answered as accepted survives a restart.
func (d *Dispatcher) saveResult(rec turnRecord, res api.TurnResult) error {
	if d.Directory == "" {
		return errors.New("the service has no directory to keep a returned result in")
	}
	data, err := json.Marshal(storedResult{TurnResult: res, ClaimToken: rec.ClaimToken, Attempt: rec.Attempt})
	if err != nil {
		return err
	}
	return writeDurable(d.resultPath(rec.Turn), data)
}

type storedResult struct {
	api.TurnResult
	ClaimToken string `json:"claim_token,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
}

func (d *Dispatcher) loadResult(rec turnRecord) (api.TurnResult, bool) {
	turn := rec.Turn
	if d.Directory == "" || turn == "" || strings.ContainsAny(turn, "/\\") {
		return api.TurnResult{}, false
	}
	data, err := os.ReadFile(d.resultPath(turn))
	if err != nil {
		return api.TurnResult{}, false
	}
	var res storedResult
	if json.Unmarshal(data, &res) != nil {
		return api.TurnResult{}, false
	}
	if res.ClaimToken != rec.ClaimToken || res.Attempt != rec.Attempt {
		return api.TurnResult{}, false
	}
	return res.TurnResult, true
}

// writeDurable writes data to path through a temporary file that is flushed
// before it replaces path, and flushes the directory entry as well.
func writeDurable(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (d *Dispatcher) loadRecord(turn string) (turnRecord, bool) {
	if d.Directory == "" || turn == "" || strings.ContainsAny(turn, "/\\") {
		return turnRecord{}, false
	}
	data, err := os.ReadFile(d.recordPath(turn))
	if err != nil {
		return turnRecord{}, false
	}
	var r turnRecord
	if json.Unmarshal(data, &r) != nil || r.Turn != turn {
		return turnRecord{}, false
	}
	return r, true
}

type turnState struct {
	d       *Dispatcher
	rec     turnRecord
	refresh admission.Refresh

	mu          sync.Mutex
	viewReady   chan struct{}
	resultReady chan struct{}
	lost        chan struct{}
	lostOnce    sync.Once
	result      *api.TurnResult
	viewDir     string
	viewTaken   bool
	resultTaken bool
	finished    bool
	adopted     bool
	reattached  bool
	leaseLost   bool
	deadline    time.Time
	endedAt     time.Time
	release     []func()
	activity    *activity.Handle
	lastPhase   string
	lastFrac    *float64
	startedAt   time.Time
}

func newState(d *Dispatcher, rec turnRecord) *turnState {
	return &turnState{d: d, rec: rec, viewReady: make(chan struct{}), resultReady: make(chan struct{}), lost: make(chan struct{})}
}

func (d *Dispatcher) liveState(turn string) *turnState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.states[turn]
}

func (d *Dispatcher) state(turn string) *turnState {
	if st := d.liveState(turn); st != nil {
		return st
	}
	rec, ok := d.loadRecord(turn)
	if !ok {
		return nil
	}
	st := newState(d, rec)
	st.finished = true
	if b, ok := d.binding(config.ProjectID(rec.Project)); ok {
		events, err := b.Repository.ClientEvents(config.WorkstreamID(rec.Workstream), turn)
		if err == nil {
			for _, e := range events {
				if e.Kind != trace.ClientReturned {
					continue
				}
				switch e.What {
				case "view":
					st.viewTaken = true
				case "result":
					st.resultTaken = true
				}
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if live := d.states[turn]; live != nil {
		return live
	}
	d.states[turn] = st
	return st
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (st *turnState) recordEvent(ctx context.Context, kind, what string, n int, answer api.ViewAnswer) {
	b, ok := st.d.binding(config.ProjectID(st.rec.Project))
	if !ok || b.Repository == nil {
		return
	}
	stream := config.WorkstreamID(st.rec.Workstream)
	if kind == trace.ClientLate {
		events, _ := b.Repository.ClientEvents(stream, st.rec.Turn)
		for _, e := range events {
			if e.Kind == trace.ClientLate {
				n++
			}
		}
	}
	_, _ = b.Repository.RecordClientEvent(context.WithoutCancel(ctx), stream, st.rec.Unit, n, trace.ClientEvent{Kind: kind, Turn: st.rec.Turn, Thread: st.rec.Thread,
		Client: st.rec.Node, Name: st.rec.Name, What: what, Answer: string(answer), At: st.d.Now().UTC()})
}

func (st *turnState) late(ctx context.Context, what string) api.ViewAnswer {
	st.recordEvent(ctx, trace.ClientLate, what, 1, api.ViewSuperseded)
	return api.ViewSuperseded
}

func (st *turnState) takeView(ctx context.Context, staging string) (api.ViewAnswer, error) {
	st.mu.Lock()
	switch {
	case st.viewTaken:
		st.mu.Unlock()
		return api.ViewAlreadyRecorded, nil
	case st.finished:
		st.mu.Unlock()
		return st.late(ctx, "view"), nil
	}
	dir, err := st.store(staging)
	if err != nil {
		st.mu.Unlock()
		return "", err
	}
	st.viewDir, st.viewTaken = dir, true
	close(st.viewReady)
	st.mu.Unlock()
	st.recordEvent(ctx, trace.ClientReturned, "view", 2, api.ViewAccepted)
	st.d.maybeFinish(ctx, st)
	return api.ViewAccepted, nil
}

func (st *turnState) store(staging string) (string, error) {
	parent := filepath.Join(st.d.Views, st.rec.Project, st.rec.Workstream, st.rec.Thread, st.rec.Turn)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, st.rec.viewPrefix())
	if err != nil {
		return "", err
	}
	if err := os.Remove(dir); err != nil {
		return "", err
	}
	if err := os.Rename(staging, dir); err != nil {
		return "", err
	}
	if err := syncDirectory(parent); err != nil {
		return "", err
	}
	if err := writeDurable(filepath.Join(parent, "ready"), []byte(filepath.Base(dir))); err != nil {
		return "", err
	}
	return dir, nil
}

func (st *turnState) takeResult(ctx context.Context, res api.TurnResult) (api.ViewAnswer, error) {
	st.mu.Lock()
	switch {
	case st.resultTaken:
		st.mu.Unlock()
		return api.ViewAlreadyRecorded, nil
	case st.finished:
		st.mu.Unlock()
		return st.late(ctx, "result"), nil
	}
	if err := st.keepSessionFiles(res.SessionFiles); err != nil {
		st.mu.Unlock()
		return "", &api.APIError{Code: api.Malformed, Message: err.Error()}
	}
	if err := st.d.saveResult(st.rec, res); err != nil {
		st.mu.Unlock()
		return "", err
	}
	st.result, st.resultTaken = &res, true
	close(st.resultReady)
	st.mu.Unlock()
	st.recordEvent(ctx, trace.ClientReturned, "result", 1, api.ViewAccepted)
	st.d.maybeFinish(ctx, st)
	return api.ViewAccepted, nil
}

func (st *turnState) keepSessionFiles(files []api.SessionFile) error {
	if len(files) == 0 || st.rec.Directory == "" {
		return nil
	}
	if len(files) > maxSessionFiles {
		return fmt.Errorf("a result returns at most %d session files", maxSessionFiles)
	}
	total := 0
	for _, f := range files {
		total += len(f.Data)
		if f.Name == "" || f.Name != filepath.Base(f.Name) || strings.HasPrefix(f.Name, ".") || strings.ContainsAny(f.Name, "\x00\\") {
			return fmt.Errorf("session file %q is not a plain file name", f.Name)
		}
	}
	if total > maxSessionBytes {
		return fmt.Errorf("a result returns at most %d bytes of session files", maxSessionBytes)
	}
	if err := os.MkdirAll(st.rec.Directory, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(st.rec.Directory, f.Name), f.Data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (st *turnState) waitView(ctx context.Context, wait time.Duration) {
	if !st.rec.ReturnView {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-st.viewReady:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func (st *turnState) keep(release func()) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.release = append(st.release, release)
}

func (st *turnState) begin() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.startActivity("running on " + st.name())
}

func (st *turnState) startActivity(phase string) {
	st.activity = st.d.Activity.Start("client-turn-"+st.rec.Turn, api.ActivityClientTurn, config.ProjectID(st.rec.Project), config.WorkstreamID(st.rec.Workstream), phase)
	if st.lastPhase != "" || st.lastFrac != nil {
		st.showProgress()
	}
}

func (st *turnState) end() {
	st.mu.Lock()
	st.finished = true
	if st.endedAt.IsZero() {
		st.endedAt = st.d.Now()
	}
	release, handle := st.release, st.activity
	st.release = nil
	st.mu.Unlock()
	for _, f := range release {
		f()
	}
	handle.Finish(nil)
	st.d.Fleet.Release(st.rec.Node, st.rec.Turn)
}

func (d *Dispatcher) progress(client fleet.Client, p api.TurnProgress) {
	st := d.liveState(p.Turn)
	if st == nil || st.rec.Node != client.Identity.ID {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.finished && !st.adopted {
		return
	}
	if p.Phase == st.lastPhase && sameProgress(p.Progress, st.lastFrac) {
		return
	}
	st.lastPhase, st.lastFrac = p.Phase, p.Progress
	st.showProgress()
}

func (st *turnState) showProgress() {
	phase := st.lastPhase
	if phase == "" {
		phase = "running on " + st.name()
	}
	st.activity.Progress(phase, st.lastFrac)
}

func sameProgress(a, b *float64) bool {
	switch {
	case a == nil || b == nil:
		return a == b
	}
	return *a == *b
}

func (st *turnState) name() string {
	if st.rec.Name != "" {
		return st.rec.Name
	}
	return st.rec.Node
}

func (d *Dispatcher) leaseEnded(_ fleet.Client, turns []string) {
	for _, turn := range turns {
		st := d.liveState(turn)
		if st == nil {
			continue
		}
		st.mu.Lock()
		if st.adopted && !st.finished && !st.leaseLost {
			st.leaseLost = true
			st.deadline = d.Now().Add(d.LateWait)
		}
		st.mu.Unlock()
		st.lostOnce.Do(func() { close(st.lost) })
	}
}

func (d *Dispatcher) result(ctx context.Context, client fleet.Client, turn string, res api.TurnResult) (api.ViewAnswer, error) {
	st := d.state(turn)
	if st == nil {
		return api.ViewSuperseded, nil
	}
	if st.rec.Node != client.Identity.ID {
		return "", &api.APIError{Code: api.Forbidden, Message: "the turn was offered to another client"}
	}
	st.mu.Lock()
	wrongToken := res.Token != "" && filetransport.TokenSum(res.Token) != st.rec.TokenSum
	st.mu.Unlock()
	if wrongToken {
		return api.ViewSuperseded, nil
	}
	st.mu.Lock()
	unstarted := st.rec.ClaimToken != "" && !st.rec.Invoked
	st.mu.Unlock()
	if unstarted && res.Admission == nil && res.Result.Session.ID == "" && res.Result.Records == 0 && res.Result.FinalResponse == "" && res.Result.Outcome == nil && res.Result.Usage.Turns == 0 && res.Result.Usage.CostUSD == 0 {
		observed := admission.Assessment{Disposition: admission.Unknown, Explanation: "client returned before final-start authorization"}.Normalize(d.Now())
		res.Result, res.SessionFiles, res.Admission = coreadapter.SessionResult{}, nil, &observed
	}
	return st.takeResult(ctx, res)
}

func (d *Dispatcher) lookup(turn string) (filetransport.Turn, bool) {
	rec, ok := d.loadRecord(turn)
	if !ok || rec.TokenSum == "" {
		return filetransport.Turn{}, false
	}
	t := filetransport.Turn{TokenSum: rec.TokenSum}
	if rec.ReturnView {
		t.Upload = d.upload
	}
	return t, true
}

func (d *Dispatcher) upload(ctx context.Context, turn, staging string) (api.ViewAnswer, error) {
	st := d.state(turn)
	if st == nil {
		return api.ViewSuperseded, nil
	}
	return st.takeView(ctx, staging)
}

func (d *Dispatcher) maybeFinish(ctx context.Context, st *turnState) {
	st.mu.Lock()
	if !st.adopted || st.finished || !st.resultTaken || st.result.Admission == nil && st.rec.ReturnView && !st.viewTaken {
		st.mu.Unlock()
		return
	}
	st.finished = true
	res, dir := *st.result, st.viewDir
	st.mu.Unlock()
	defer st.end()
	ctx = context.WithoutCancel(ctx)
	b, ok := d.binding(config.ProjectID(st.rec.Project))
	if !ok {
		return
	}
	result := res.Result
	result.Client = st.rec.Node
	var runErr error
	if res.Admission != nil {
		runErr = &admission.Blocked{Assessment: *res.Admission}
	}
	if dir != "" && res.Admission == nil {
		view, err := isolation.AdoptView(dir, coreadapter.ReadWrite)
		if err == nil {
			if b.Capture != nil {
				err = b.Capture(ctx, st.rec.scope(), view, result)
			}
			err = errors.Join(err, view.Release(ctx))
		}
		runErr = err
	}
	_, err := b.Runner.Adopt(ctx, config.WorkstreamID(st.rec.Workstream), st.rec.Agent, st.rec.Turn, result, runErr)
	var blocked *admission.Blocked
	if err != nil && !errors.As(err, &blocked) {
		ghlog.Logger(ctx).Warn("cannot record the result of a turn that reattached after a restart", "turn", st.rec.Turn, "error", err.Error())
	}
}

// Held reports whether a turn that a previous service session started is still
// held for its client to reattach it.
func (d *Dispatcher) Held(turn string) bool {
	st := d.liveState(turn)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.adopted && !st.finished && !d.expiredLocked(st)
}

// expiredLocked reports whether a held turn's wait is over. Before its client
// reattaches, the turn waits until the startup hold deadline. Once reattached,
// it lives as long as its client's lease; when that lease ends, it waits a
// bounded time for the returned view, as any turn whose lease ended does.
func (d *Dispatcher) expiredLocked(st *turnState) bool {
	if st.leaseLost && (!st.rec.ReturnView || st.viewTaken) {
		return true
	}
	if st.reattached && !st.leaseLost {
		return false
	}
	return !d.Now().Before(st.deadline)
}

// HoldFromTrace holds the turns that a previous service session started on a
// remote client and never captured a result for, so the clients that run them
// can reattach within the hold window. A turn whose view the previous session
// accepted keeps that view, and one whose result it accepted keeps that
// result; a turn left with both is recorded as it originally ended. It must
// run before the service recovers its interrupted turns.
func (d *Dispatcher) HoldFromTrace(project config.ProjectID, repo *trace.Repository) error {
	var rebuilt []*turnState
	defer func() {
		for _, st := range rebuilt {
			d.maybeFinish(context.Background(), st)
		}
	}()
	streams, err := repo.Workstreams()
	if err != nil {
		return err
	}
	for _, stream := range streams {
		threads, err := repo.Threads(stream)
		if err != nil {
			return err
		}
		for _, th := range threads {
			for _, q := range th.Turns {
				if q.Claim == nil || q.Response != nil || th.Active != q.Request.TurnID {
					continue
				}
				rec, ok := d.loadRecord(q.Request.TurnID)
				if !ok || rec.Project != string(project) || rec.Workstream != string(stream) || rec.ClaimToken != "" && (rec.ClaimToken != q.Claim.Token || rec.Attempt != len(q.Attempts)) {
					continue
				}
				rec.Agent = th.Identity.ID
				st := newState(d, rec)
				if b, ok := d.binding(project); ok {
					st.refresh = b.Runner.StartRefresh(q.Request)
				}
				st.adopted, st.deadline = true, d.Now().Add(d.Hold)
				d.restoreView(st)
				d.restoreResult(st)
				st.startedAt = q.Claim.At
				d.mu.Lock()
				d.states[rec.Turn] = st
				d.mu.Unlock()
				rebuilt = append(rebuilt, st)
			}
		}
	}
	return nil
}

// restoreView gives a rebuilt turn the view its previous session accepted: the
// archive stored under the turn's views directory, which the service stores
// before it answers a view as accepted.
func (d *Dispatcher) restoreView(st *turnState) {
	if !st.rec.ReturnView {
		return
	}
	parent := filepath.Join(d.Views, st.rec.Project, st.rec.Workstream, st.rec.Thread, st.rec.Turn)
	ready, err := os.ReadFile(filepath.Join(parent, "ready"))
	if err != nil || !strings.HasPrefix(string(ready), st.rec.viewPrefix()) || string(ready) != filepath.Base(string(ready)) {
		return
	}
	dir := filepath.Join(parent, string(ready))
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	st.viewDir, st.viewTaken = dir, true
	close(st.viewReady)
}

// restoreResult gives a rebuilt turn the result its previous session
// accepted, which the service stores before it answers a result as accepted.
// A turn that has its result and its view finishes and records its original
// outcome once; one that still lacks its view waits for it.
func (d *Dispatcher) restoreResult(st *turnState) {
	res, ok := d.loadResult(st.rec)
	if !ok {
		return
	}
	st.result, st.resultTaken = &res, true
	close(st.resultReady)
}

// Expired is a held turn whose client did not reattach it in time.
type Expired struct {
	Project    config.ProjectID
	Workstream config.WorkstreamID
	// Agent is the ID of the turn's thread in the trace.
	Agent string
	Turn  string
}

// Sweep ends the hold of every turn whose window passed, and returns them so
// the service recovers them as it does any turn a restart interrupted.
func (d *Dispatcher) Sweep() []Expired {
	d.mu.Lock()
	var states []*turnState
	for _, st := range d.states {
		states = append(states, st)
	}
	d.mu.Unlock()
	var out []Expired
	for _, st := range states {
		st.mu.Lock()
		if st.finished && !st.endedAt.IsZero() && d.Now().Sub(st.endedAt) > time.Hour {
			d.mu.Lock()
			delete(d.states, st.rec.Turn)
			d.mu.Unlock()
		}
		expired := st.adopted && !st.finished && d.expiredLocked(st)
		if expired && st.rec.ClaimToken != "" && !st.rec.Invoked && !st.resultTaken {
			observed := admission.Assessment{Disposition: admission.Unknown, Explanation: "client did not reattach before final-start authorization"}.Normalize(d.Now())
			res := api.TurnResult{Admission: &observed}
			if err := d.saveResult(st.rec, res); err != nil {
				st.mu.Unlock()
				continue
			}
			st.result, st.resultTaken = &res, true
			close(st.resultReady)
			st.mu.Unlock()
			d.maybeFinish(context.Background(), st)
			continue
		}
		if expired {
			st.finished = true
		}
		st.mu.Unlock()
		if expired {
			if err := d.relinquish(st); err != nil {
				st.mu.Lock()
				st.finished = false
				st.mu.Unlock()
				ghlog.Logger(context.Background()).Warn("cannot release an expired remote turn's claim", "turn", st.rec.Turn, "error", err.Error())
				continue
			}
			st.end()
			out = append(out, Expired{Project: config.ProjectID(st.rec.Project), Workstream: config.WorkstreamID(st.rec.Workstream), Agent: st.rec.Agent, Turn: st.rec.Turn})
		}
	}
	slices.SortFunc(out, func(a, b Expired) int { return strings.Compare(a.Turn, b.Turn) })
	return out
}

func (d *Dispatcher) relinquish(st *turnState) error {
	b, ok := d.binding(config.ProjectID(st.rec.Project))
	if !ok {
		return fmt.Errorf("project %s is not bound", st.rec.Project)
	}
	return b.Repository.RelinquishTurn(context.Background(), config.WorkstreamID(st.rec.Workstream), st.rec.Agent, st.rec.Turn)
}

func (d *Dispatcher) reattach(ctx context.Context, ident fleet.Identity, turn string) (string, bool) {
	st := d.liveState(turn)
	if st == nil {
		return "", false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.adopted || st.finished || st.leaseLost || st.rec.Node != ident.ID || !st.reattached && !d.Now().Before(st.deadline) {
		return "", false
	}
	token := randomToken()
	if b, ok := d.binding(config.ProjectID(st.rec.Project)); ok && b.Rehost != nil && len(st.rec.Capabilities.Tools) != 0 {
		if _, err := b.Repository.ReclaimTurn(ctx, config.WorkstreamID(st.rec.Workstream), st.rec.Agent, st.rec.Turn); err != nil {
			ghlog.Logger(ctx).Warn("cannot reclaim a reattached turn", "turn", turn, "error", err.Error())
			return "", false
		}
		endpoint, lease, err := d.rehost(b, st, ident)
		if err != nil {
			ghlog.Logger(ctx).Warn("cannot host a reattached turn's tools again", "turn", turn, "error", err.Error())
			return "", false
		}
		token = endpoint.Token
		release, err := d.Relay.Register(turn, endpoint.URL, token)
		if err != nil {
			_ = lease.Release(context.WithoutCancel(ctx))
			return "", false
		}
		st.release = append(st.release, release, func() { _ = lease.Release(context.Background()) })
	}
	st.reattached, st.deadline = true, time.Time{}
	st.rec.TokenSum = filetransport.TokenSum(token)
	_ = d.saveRecord(st.rec)
	if st.rec.ReturnView {
		st.release = append(st.release, d.Transfers.Register(turn, filetransport.Turn{Token: token, Upload: d.upload}))
	}
	if st.activity == nil {
		st.startActivity("reattached to " + st.name())
	}
	return token, true
}

// rehost hosts the tools of a reattached turn again over the client's files, for
// as long as the turn is held.
func (d *Dispatcher) rehost(b Binding, st *turnState, ident fleet.Identity) (coreadapter.Endpoint, coreadapter.Lease, error) {
	rec := st.rec
	ctx, cancel := context.WithCancel(context.Background())
	c := &remote{d: d, node: ident}
	files := isolation.Files{View: remoteFiles{ctx: ctx, call: c.call(rec.Turn)}}
	if rec.Skills {
		files.Skills = remoteSkills{call: c.call(rec.Turn)}
	}
	endpoint, lease, err := b.Rehost(ctx, rec.scope(), files, rec.Capabilities)
	if err != nil {
		cancel()
		return coreadapter.Endpoint{}, nil, err
	}
	return endpoint, stopped{lease, cancel}, nil
}

type stopped struct {
	coreadapter.Lease
	cancel context.CancelFunc
}

func (s stopped) Release(ctx context.Context) error {
	s.cancel()
	return s.Lease.Release(ctx)
}
