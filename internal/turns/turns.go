// Package turns runs agent sessions. A turn type declares what a session is
// for: its role, its protocol prompt, its view and its permissions. One
// runner builds every request from the turn's type and records what the
// session did. The Sessions interface is the boundary to the machine that
// runs the model.
package turns

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

//go:embed prompts/*.md
var prompts embed.FS

// Protocol returns the protocol prompt of a turn type: what the turn is for,
// what the agent receives, which tools it has and how the turn ends.
func Protocol(name string) (string, error) {
	data, err := prompts.ReadFile("prompts/" + name + ".md")
	if err != nil {
		return "", fmt.Errorf("turn type %s has no protocol prompt", name)
	}
	return strings.TrimSpace(string(data)), nil
}

// Tool is one service tool offered to a session. Call returns the text the
// agent reads. A *core.Refused error is returned to the agent as that text,
// so a refusal never fails the turn.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
	Call        func(ctx context.Context, input json.RawMessage) (string, error)
}

// Prepared is what a turn type supplies for one turn: the task text, the
// directory the session sees, its tools, and how to take a writable view's
// changes back. Release frees the view.
type Prepared struct {
	Prompt  string
	View    string
	Tools   []Tool
	Capture func(ctx context.Context) error
	Release func()
}

// Type declares a turn type.
type Type struct {
	Name string
	Role string
	// Writable gives the session a view it may change. Execute lets it
	// run commands, and Web gives it the backend's own web tools.
	Writable bool
	Execute  bool
	Web      bool
	// Outcome is true for a turn that must end by recording an outcome
	// through one of its tools. A turn that ends without one failed.
	Outcome bool
	Prepare func(ctx context.Context, turn store.Turn) (Prepared, error)
}

// Request is everything a session is given.
type Request struct {
	Turn    store.Turn
	Type    Type
	System  string
	Prompt  string
	Skills  []string
	View    string
	Tools   []Tool
	Profile config.Profile
	Role    config.Role
	// Resume is the saved session to continue. History is the thread's
	// earlier turns as text, for a session that starts fresh.
	Resume  string
	History string
}

// Result is what a session reports when it ends.
type Result struct {
	Reply   string
	Session string
	Backend string
	CostUSD float64
	// Client is the machine the session ran on.
	Client string
	// Profile and Model are what the session ran on; the runner sets them.
	Profile string
	Model   string
}

// Limited is the error of a session that could not run, or stopped, because
// its provider has no capacity for the profile: a usage limit or a rate
// limit. Until is when the limit is expected to lift; the zero time is
// unknown.
type Limited struct {
	Profile string
	Until   time.Time
	Why     string
}

func (e *Limited) Error() string {
	return fmt.Sprintf("profile %s has no capacity: %s", e.Profile, e.Why)
}

// Sessions runs one agent session to its end.
type Sessions interface {
	Run(ctx context.Context, req Request) (Result, error)
}

// Runner runs queued turns.
type Runner struct {
	Store    *store.Store
	Core     *core.Core
	Config   *config.Config
	Sessions Sessions
	Types    map[string]Type
	// Ended is called in the transaction that records a turn's end, for a
	// turn that ended done.
	Ended func(tx *store.Tx, turn store.Turn) error
}

// Register adds turn types.
func (r *Runner) Register(types ...Type) {
	if r.Types == nil {
		r.Types = map[string]Type{}
	}
	for _, t := range types {
		r.Types[t.Name] = t
	}
}

// Record stores the outcome a running turn's tool recorded. The turn's end
// acts on it.
func Record(tx *store.Tx, id, outcome string, report any) error {
	turn, err := tx.Reader().Turn(id)
	if err != nil {
		return err
	}
	if turn.State != store.TurnRunning {
		return &core.Refused{Reason: "this turn has ended, so nothing more can be recorded for it"}
	}
	if turn.Outcome != "" {
		return &core.Refused{Reason: fmt.Sprintf("this turn already recorded its outcome (%s); end the turn now", turn.Outcome)}
	}
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	turn.Outcome, turn.Report = outcome, data
	return tx.SaveTurn(turn, store.TurnRunning)
}

const historyLimit = 48 << 10

func (r *Runner) history(ctx context.Context, turn store.Turn) (resume, backend, client, text string, err error) {
	var earlier []store.Turn
	if err := r.Store.View(ctx, func(rd *store.Reader) (err error) { earlier, err = rd.Thread(turn.Thread); return }); err != nil {
		return "", "", "", "", err
	}
	var parts []string
	for _, e := range earlier {
		if e.ID == turn.ID || e.State != store.TurnDone {
			continue
		}
		resume, backend, client = e.Session, e.Backend, e.Client
		var said []string
		for _, ref := range []string{e.Request, e.Response} {
			if ref == "" {
				continue
			}
			body, err := r.Store.Blob(ref)
			if err != nil {
				return "", "", "", "", err
			}
			said = append(said, string(body))
		}
		parts = append(parts, strings.Join(said, "\n\nYou replied:\n\n"))
	}
	text = strings.Join(parts, "\n\n---\n\n")
	if len(text) > historyLimit {
		text = "[earlier turns left out]\n\n" + text[len(text)-historyLimit:]
	}
	return resume, backend, client, text, nil
}

func (r *Runner) skills(t Type) []string {
	out := append([]string{}, r.Config.Roles[t.Role].Skills...)
	return append(out, r.Config.Turns[t.Name].Skills...)
}

// Run runs one queued turn to its end and records the result. A turn that
// fails is queued again until its retry budget is spent; then it is failed
// and its subject gets a work-stuck decision.
func (r *Runner) Run(ctx context.Context, id string) error {
	var turn store.Turn
	err := r.Store.Update(ctx, func(tx *store.Tx) (err error) {
		if turn, err = tx.Reader().Turn(id); err != nil {
			return err
		}
		turn.State, turn.Started, turn.Attempt = store.TurnRunning, tx.Now(), turn.Attempt+1
		turn.Outcome, turn.Report, turn.Error = "", nil, ""
		return tx.SaveTurn(turn, store.TurnQueued)
	})
	if err != nil {
		return err
	}
	result, response, runErr := r.session(ctx, turn)
	return r.Store.Update(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		current, err := tx.Reader().Turn(id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		if current.State != store.TurnRunning {
			return nil
		}
		t := r.Types[current.Type]
		current.Session, current.Backend, current.Client, current.CostUSD, current.Ended = result.Session, result.Backend, result.Client, current.CostUSD+result.CostUSD, tx.Now()
		current.Profile, current.Model = result.Profile, result.Model
		current.Response = response
		if runErr == nil && t.Outcome && current.Outcome == "" {
			runErr = errors.New("the session ended without recording an outcome")
		}
		if runErr != nil {
			return r.failed(tx, current, runErr)
		}
		current.State = store.TurnDone
		if err := tx.SaveTurn(current, store.TurnRunning); err != nil {
			return err
		}
		if err := tx.Append(store.Event{Project: current.Project, Workgroup: current.Workgroup, Workstream: current.Workstream, Subject: current.Subject, Kind: "turn", Actor: current.Role,
			Summary: fmt.Sprintf("%s turn ended: %s", current.Type, firstNonEmpty(current.Outcome, "done")), Blob: current.Response, Body: facts(current)}); err != nil {
			return err
		}
		if r.Ended == nil {
			return nil
		}
		return r.Ended(tx, current)
	})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (r *Runner) failed(tx *store.Tx, turn store.Turn, cause error) error {
	turn.Error = cause.Error()
	var limited *Limited
	if errors.As(cause, &limited) {
		until := limited.Until
		if !until.After(tx.Now()) {
			until = tx.Now().Add(15 * time.Minute)
		}
		turn.State, turn.Started, turn.Ended, turn.NotBefore = store.TurnQueued, time.Time{}, time.Time{}, until
		if turn.Attempt > 0 {
			turn.Attempt--
		}
		if err := tx.SaveTurn(turn, store.TurnRunning); err != nil {
			return err
		}
		return tx.Append(store.Event{Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Subject: turn.Subject, Kind: "turn-limited", Actor: turn.Role, Body: facts(turn),
			Summary: fmt.Sprintf("%s turn waits until %s: %s", turn.Type, until.Format(time.Kitchen), turn.Error)})
	}
	summary := fmt.Sprintf("%s turn failed (attempt %d): %s", turn.Type, turn.Attempt, turn.Error)
	if turn.Attempt <= r.Config.Budget.Retries {
		turn.State, turn.Started, turn.Ended = store.TurnQueued, time.Time{}, time.Time{}
		if err := tx.SaveTurn(turn, store.TurnRunning); err != nil {
			return err
		}
		return tx.Append(store.Event{Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Subject: turn.Subject, Kind: "turn-retry", Actor: turn.Role, Summary: summary, Body: facts(turn)})
	}
	turn.State = store.TurnFailed
	if err := tx.SaveTurn(turn, store.TurnRunning); err != nil {
		return err
	}
	if err := tx.Append(store.Event{Project: turn.Project, Workgroup: turn.Workgroup, Workstream: turn.Workstream, Subject: turn.Subject, Kind: "turn-failed", Actor: turn.Role, Summary: summary, Body: facts(turn)}); err != nil {
		return err
	}
	_, err := r.Core.Open(tx, core.Ask{Kind: machine.WorkStuck, Subject: turn.Subject,
		Question: fmt.Sprintf("The %s turn failed %d times and will not run again by itself.", turn.Type, turn.Attempt), Detail: turn.Error})
	return err
}

func (r *Runner) session(ctx context.Context, turn store.Turn) (result Result, response string, err error) {
	t, ok := r.Types[turn.Type]
	if !ok {
		return Result{}, "", fmt.Errorf("unknown turn type %s", turn.Type)
	}
	system, err := Protocol(t.Name)
	if err != nil {
		return Result{}, "", err
	}
	prepared, err := t.Prepare(ctx, turn)
	if err != nil {
		return Result{}, "", fmt.Errorf("prepare: %w", err)
	}
	if prepared.Release != nil {
		defer prepared.Release()
	}
	scope := firstNonEmpty(turn.Workstream, turn.Workgroup, turn.Subject)
	request, err := r.Store.PutBlob(scope, []byte(prepared.Prompt))
	if err != nil {
		return Result{}, "", err
	}
	resume, backend, client, history, err := r.history(ctx, turn)
	if err != nil {
		return Result{}, "", err
	}
	role := r.Config.Roles[t.Role]
	profile := r.Config.Profiles[role.Profile]
	replay := history
	if resume != "" && backend == profile.Agent {
		history = ""
		turn.Client = client
	} else {
		resume = ""
	}
	if err := r.Store.Update(ctx, func(tx *store.Tx) error {
		current, err := tx.Reader().Turn(turn.ID)
		if err != nil {
			return err
		}
		current.Request = request
		return tx.SaveTurn(current, store.TurnRunning)
	}); err != nil {
		return Result{}, "", err
	}
	tools := make([]Tool, len(prepared.Tools))
	for i, tool := range prepared.Tools {
		call := tool.Call
		tool.Call = func(ctx context.Context, input json.RawMessage) (string, error) {
			out, err := call(ctx, input)
			var refused *core.Refused
			if errors.As(err, &refused) {
				return "Refused: " + refused.Reason, nil
			}
			return out, err
		}
		tools[i] = tool
	}
	run := func(req Request) (Result, error) {
		limit := req.Profile.Timeout.D()
		if limit <= 0 {
			limit = config.DefaultTurnTimeout
		}
		bounded, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		out, err := r.Sessions.Run(bounded, req)
		if bounded.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			return out, fmt.Errorf("the session ran past its %s timeout and was stopped", limit)
		}
		return out, err
	}
	session := Request{Turn: turn, Type: t, System: system, Prompt: prepared.Prompt, Skills: r.skills(t), View: prepared.View, Tools: tools, Profile: profile, Role: role, Resume: resume, History: history}
	used := role.Profile
	result, err = run(session)
	var limited *Limited
	for name, tried := profile.Fallback, map[string]bool{role.Profile: true}; errors.As(err, &limited) && name != "" && !tried[name]; {
		tried[name] = true
		next, ok := r.Config.Profiles[name]
		if !ok {
			break
		}
		if session.Resume != "" && next.Agent != profile.Agent {
			session.Resume, session.History = "", replay
		}
		session.Profile, session.Prompt = next, fmt.Sprintf("This turn runs on the fallback profile %s because %s had no capacity.\n\n%s", name, role.Profile, prepared.Prompt)
		used = name
		result, err = run(session)
		name = next.Fallback
	}
	result.Profile, result.Model = used, session.Profile.Model
	if result.Reply != "" {
		if ref, blobErr := r.Store.PutBlob(scope, []byte(result.Reply)); blobErr == nil {
			response = ref
		}
	}
	if err != nil {
		return result, response, err
	}
	if prepared.Capture != nil {
		if err := prepared.Capture(ctx); err != nil {
			return result, response, fmt.Errorf("capture: %w", err)
		}
	}
	return result, response, nil
}

// facts is the body of a turn's history rows: what telemetry reports about
// one attempt.
func facts(turn store.Turn) json.RawMessage {
	body := map[string]any{
		"turn": turn.ID, "type": turn.Type, "role": turn.Role, "attempt": turn.Attempt, "outcome": firstNonEmpty(turn.Outcome, turn.State),
		"profile": turn.Profile, "model": turn.Model, "agent": turn.Backend, "client": turn.Client, "cost_usd": turn.CostUSD, "cost_known": turn.CostUSD > 0,
	}
	if !turn.Started.IsZero() {
		body["started"] = turn.Started
		body["wait_ms"] = turn.Started.Sub(turn.Queued).Milliseconds()
	}
	data, _ := json.Marshal(body)
	return data
}
