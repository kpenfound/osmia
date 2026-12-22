package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The states of a turn.
const (
	TurnQueued    = "queued"
	TurnRunning   = "running"
	TurnDone      = "done"
	TurnFailed    = "failed"
	TurnCancelled = "cancelled"
)

// Turn is one agent session run for one purpose.
type Turn struct {
	IntentRevision string          `json:"intent_revision,omitempty"`
	Assignment     json.RawMessage `json:"assignment,omitempty"`
	ID             string          `json:"id"`
	Design         int             `json:"design,omitempty"`
	Subject        string          `json:"subject"`
	Project        string          `json:"project,omitempty"`
	Workgroup      string          `json:"workgroup,omitempty"`
	Workstream     string          `json:"workstream,omitempty"`
	Type           string          `json:"type"`
	Role           string          `json:"role"`
	// Thread is the durable conversation the turn belongs to.
	Thread  string `json:"thread"`
	State   string `json:"state"`
	Attempt int    `json:"attempt"`
	// Note is what the turn is told beyond its standing task: a send-back,
	// an answer, the note of a move or the initiative at activation start.
	Note string `json:"note,omitempty"`
	// Cause names the history entry or decision that queued the turn.
	Cause string `json:"cause,omitempty"`
	// BudgetChange records the result of the owner's one adjustment so a
	// retried manager session can report it without applying it again.
	BudgetChange string `json:"-"`
	// Request and Response are blob references of what the session was
	// sent and what it replied.
	Request  string `json:"request,omitempty"`
	Response string `json:"response,omitempty"`
	// Outcome is the outcome the turn's tool recorded, and Report its
	// payload.
	Outcome string          `json:"outcome,omitempty"`
	Report  json.RawMessage `json:"report,omitempty"`
	Error   string          `json:"error,omitempty"`
	Client  string          `json:"client,omitempty"`
	Session string          `json:"session,omitempty"`
	Backend string          `json:"backend,omitempty"`
	// Profile and Model are the profile and model the last session ran on.
	Profile string  `json:"profile,omitempty"`
	Model   string  `json:"model,omitempty"`
	CostUSD float64 `json:"cost_usd,omitempty"`
	// Tokens is the usage of every session the turn ran, across its
	// attempts and fallbacks. It is kept with the turn and reported in
	// history only, so it is not part of the turn's JSON. TokensPartial is
	// whether some of the turn's history rows were written without token
	// counts, so Tokens leaves out the usage of their sessions.
	Tokens        Usage     `json:"-"`
	TokensPartial bool      `json:"-"`
	Queued        time.Time `json:"queued"`
	// NotBefore is the earliest time a queued turn may start, set when its
	// provider had no capacity.
	NotBefore time.Time `json:"not_before,omitzero"`
	Started   time.Time `json:"started,omitzero"`
	Ended     time.Time `json:"ended,omitzero"`
}

// Scopes lists what a change to the turn touches.
func (u Turn) Scopes() []string { return []string{u.Workstream, u.Workgroup, u.Project} }

// Active reports whether the turn is queued or running.
func (u Turn) Active() bool { return u.State == TurnQueued || u.State == TurnRunning }

type turnBody struct {
	IntentRevision string          `json:"intent_revision,omitempty"`
	Assignment     json.RawMessage `json:"assignment,omitempty"`
	Design         int             `json:"design,omitempty"`
	BudgetChange   string          `json:"budget_change,omitempty"`
	Note           string          `json:"note,omitempty"`
	Cause          string          `json:"cause,omitempty"`
	Request        string          `json:"request,omitempty"`
	Response       string          `json:"response,omitempty"`
	Outcome        string          `json:"outcome,omitempty"`
	Report         json.RawMessage `json:"report,omitempty"`
	Error          string          `json:"error,omitempty"`
	Client         string          `json:"client,omitempty"`
	Session        string          `json:"session,omitempty"`
	Backend        string          `json:"backend,omitempty"`
	CostUSD        float64         `json:"cost_usd,omitempty"`
	NotBefore      time.Time       `json:"not_before,omitzero"`
	Profile        string          `json:"profile,omitempty"`
	Model          string          `json:"model,omitempty"`
	Tokens         *Usage          `json:"tokens,omitempty"`
	Partial        bool            `json:"tokens_partial,omitempty"`
}

func (u Turn) body() (string, error) {
	return encode(turnBody{u.IntentRevision, u.Assignment, u.Design, u.BudgetChange, u.Note, u.Cause, u.Request, u.Response, u.Outcome, u.Report, u.Error, u.Client, u.Session, u.Backend, u.CostUSD, u.NotBefore, u.Profile, u.Model, &u.Tokens, u.TokensPartial})
}

// Usage is the tokens a set of agent sessions reported. The four counts are
// disjoint and summed over the sessions that reported usage. Sessions is how
// many sessions the set covers and Unreported how many of them reported none.
type Usage struct {
	Input      int64 `json:"input,omitempty"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
	Output     int64 `json:"output,omitempty"`
	Sessions   int   `json:"sessions,omitempty"`
	Unreported int   `json:"unreported,omitempty"`
}

// Total is the sum of the four counts.
func (u Usage) Total() int64 { return u.Input + u.CacheRead + u.CacheWrite + u.Output }

// Reported is whether at least one session of the set reported usage.
func (u Usage) Reported() bool { return u.Sessions > u.Unreported }

// Known is whether the set covers at least one session and every one of them
// reported usage.
func (u Usage) Known() bool { return u.Sessions > 0 && u.Unreported == 0 }

// Add returns the usage of both sets.
func (u Usage) Add(v Usage) Usage {
	return Usage{Input: u.Input + v.Input, CacheRead: u.CacheRead + v.CacheRead, CacheWrite: u.CacheWrite + v.CacheWrite, Output: u.Output + v.Output,
		Sessions: u.Sessions + v.Sessions, Unreported: u.Unreported + v.Unreported}
}

// QueueTurn inserts a queued turn.
func (t *Tx) QueueTurn(u Turn) (Turn, error) {
	u.State, u.Queued = TurnQueued, t.at
	body, err := u.body()
	if err != nil {
		return u, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO turns (id, subject, project, workgroup, workstream, type, role, thread, state, attempt, body, queued_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.Subject, u.Project, u.Workgroup, u.Workstream, u.Type, u.Role, u.Thread, u.State, u.Attempt, body, stamp(t.at))
	if err != nil {
		return u, fmt.Errorf("queue turn %s: %w", u.ID, err)
	}
	t.touch(u.Scopes()...)
	return u, nil
}

// SaveTurn writes a turn's state, attempt, times and body, provided the
// stored turn is still in the state from.
func (t *Tx) SaveTurn(u Turn, from string) error {
	body, err := u.body()
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE turns SET state = ?, attempt = ?, body = ?, started_at = ?, ended_at = ? WHERE id = ? AND state = ?`,
		u.State, u.Attempt, body, stamp(u.Started), stamp(u.Ended), u.ID, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("turn %s is not %s: %w", u.ID, from, ErrConflict)
	}
	t.touch(u.Scopes()...)
	return nil
}

const turnColumns = `id, subject, project, workgroup, workstream, type, role, thread, state, attempt, body, queued_at, started_at, ended_at`

func scanTurn(row interface{ Scan(...any) error }) (Turn, error) {
	var u Turn
	var body string
	var queued, started, ended int64
	err := row.Scan(&u.ID, &u.Subject, &u.Project, &u.Workgroup, &u.Workstream, &u.Type, &u.Role, &u.Thread, &u.State, &u.Attempt, &body, &queued, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	var b turnBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return u, err
	}
	u.Note, u.Cause, u.Request, u.Response, u.Outcome, u.Report, u.Error, u.Client, u.Session, u.Backend, u.CostUSD, u.NotBefore, u.Profile, u.Model = b.Note, b.Cause, b.Request, b.Response, b.Outcome, b.Report, b.Error, b.Client, b.Session, b.Backend, b.CostUSD, b.NotBefore, b.Profile, b.Model
	u.IntentRevision, u.Design, u.Assignment = b.IntentRevision, b.Design, b.Assignment
	u.BudgetChange = b.BudgetChange
	u.TokensPartial = b.Partial
	if b.Tokens != nil {
		u.Tokens = *b.Tokens
	} else if u.Attempt > 0 || u.Error != "" || !u.NotBefore.IsZero() {
		u.TokensPartial = true
	}
	u.Queued, u.Started, u.Ended = unstamp(queued), unstamp(started), unstamp(ended)
	return u, nil
}

// Turn reads one turn.
func (r *Reader) Turn(id string) (Turn, error) {
	u, err := scanTurn(r.q.QueryRowContext(r.ctx, `SELECT `+turnColumns+` FROM turns WHERE id = ?`, id))
	if err != nil {
		return u, fmt.Errorf("turn %s: %w", id, err)
	}
	return u, nil
}

func (r *Reader) turns(where string, args ...any) ([]Turn, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT `+turnColumns+` FROM turns WHERE `+where+` ORDER BY queued_at, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Turn
	for rows.Next() {
		u, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CompletedTurns lists a workstream's completed turns in queue order.
func (r *Reader) CompletedTurns(workstream string) ([]Turn, error) {
	return r.turns(`workstream = ? AND state = ?`, workstream, TurnDone)
}

// ActiveTurns lists every queued or running turn.
func (r *Reader) ActiveTurns() ([]Turn, error) {
	return r.turns(`state IN ('queued', 'running')`)
}

// ActiveTurnsOn lists the queued or running turns of a subject.
func (r *Reader) ActiveTurnsOn(subject string) ([]Turn, error) {
	return r.turns(`subject = ? AND state IN ('queued', 'running')`, subject)
}

// Thread lists every turn of a thread, oldest first.
func (r *Reader) Thread(thread string) ([]Turn, error) { return r.turns(`thread = ?`, thread) }

// TurnsOn lists every turn of a subject, oldest first.
func (r *Reader) TurnsOn(subject string) ([]Turn, error) { return r.turns(`subject = ?`, subject) }

// The states of an operation.
const (
	OperationPending   = "pending"
	OperationRunning   = "running"
	OperationSucceeded = "succeeded"
	OperationFailed    = "failed"
)

// Operation is a side effect the service carries out and reconciles.
type Operation struct {
	ID         string          `json:"id"`
	Subject    string          `json:"subject"`
	Project    string          `json:"project,omitempty"`
	Workgroup  string          `json:"workgroup,omitempty"`
	Workstream string          `json:"workstream,omitempty"`
	Action     string          `json:"action"`
	State      string          `json:"state"`
	Attempts   int             `json:"attempts"`
	Input      json.RawMessage `json:"input,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	// Retry is when a pending operation that failed an attempt runs again.
	Retry   time.Time `json:"retry,omitzero"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
}

// Scopes lists what a change to the operation touches.
func (o Operation) Scopes() []string { return []string{o.Workstream, o.Workgroup, o.Project} }

// Active reports whether the operation is pending or running.
func (o Operation) Active() bool { return o.State == OperationPending || o.State == OperationRunning }

type operationBody struct {
	Input  json.RawMessage `json:"input,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// StartOperation inserts a pending operation.
func (t *Tx) StartOperation(o Operation) (Operation, error) {
	o.State, o.Started = OperationPending, t.at
	body, err := encode(operationBody{o.Input, o.Result, o.Error})
	if err != nil {
		return o, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO operations (id, subject, project, workgroup, workstream, action, state, attempts, body, retry_at, started_at) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, 0, ?)`,
		o.ID, o.Subject, o.Project, o.Workgroup, o.Workstream, o.Action, o.State, body, stamp(t.at))
	if err != nil {
		return o, fmt.Errorf("start operation %s: %w", o.ID, err)
	}
	t.touch(o.Scopes()...)
	return o, nil
}

// SaveOperation writes an operation's state, attempts, retry time and body,
// provided the stored operation is still in the state from.
func (t *Tx) SaveOperation(o Operation, from string) error {
	body, err := encode(operationBody{o.Input, o.Result, o.Error})
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE operations SET state = ?, attempts = ?, body = ?, retry_at = ?, ended_at = ? WHERE id = ? AND state = ?`,
		o.State, o.Attempts, body, stamp(o.Retry), stamp(o.Ended), o.ID, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("operation %s is not %s: %w", o.ID, from, ErrConflict)
	}
	t.touch(o.Scopes()...)
	return nil
}

const operationColumns = `id, subject, project, workgroup, workstream, action, state, attempts, body, retry_at, started_at, ended_at`

func scanOperation(row interface{ Scan(...any) error }) (Operation, error) {
	var o Operation
	var body string
	var retry, started, ended int64
	err := row.Scan(&o.ID, &o.Subject, &o.Project, &o.Workgroup, &o.Workstream, &o.Action, &o.State, &o.Attempts, &body, &retry, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	if err != nil {
		return o, err
	}
	var b operationBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return o, err
	}
	o.Input, o.Result, o.Error = b.Input, b.Result, b.Error
	o.Retry, o.Started, o.Ended = unstamp(retry), unstamp(started), unstamp(ended)
	return o, nil
}

// Operation reads one operation.
func (r *Reader) Operation(id string) (Operation, error) {
	o, err := scanOperation(r.q.QueryRowContext(r.ctx, `SELECT `+operationColumns+` FROM operations WHERE id = ?`, id))
	if err != nil {
		return o, fmt.Errorf("operation %s: %w", id, err)
	}
	return o, nil
}

func (r *Reader) operations(where string, args ...any) ([]Operation, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT `+operationColumns+` FROM operations WHERE `+where+` ORDER BY started_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Operation
	for rows.Next() {
		o, err := scanOperation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ActiveOperations lists every pending or running operation.
func (r *Reader) ActiveOperations() ([]Operation, error) {
	return r.operations(`state IN ('pending', 'running')`)
}

// ActiveOperationsIn lists the pending or running operations of a workstream.
func (r *Reader) ActiveOperationsIn(workstream string) ([]Operation, error) {
	return r.operations(`workstream = ? AND state IN ('pending', 'running')`, workstream)
}

// OperationsOn lists every operation of a subject, oldest first.
func (r *Reader) OperationsOn(subject string) ([]Operation, error) {
	return r.operations(`subject = ?`, subject)
}

// TurnIDs lists the ID of every stored turn, ended ones included.
func (r *Reader) TurnIDs() (map[string]bool, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT id FROM turns`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
