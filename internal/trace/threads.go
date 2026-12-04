package trace

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
)

var ErrNoTurn = errors.New("thread has no eligible turn")

// Thread retains accepted requests in durable sequence order, including finished
// turns. Active is a turn ID. Interrupted active turns remain reserved on reopen.
type Thread struct {
	Identity Agent                      `json:"identity"`
	Session  coreadapter.BackendSession `json:"session"`
	Status   string                     `json:"status"`
	Active   string                     `json:"active,omitempty"`
	// Epoch is the first sequence number of the thread's current run of turns,
	// or zero when the thread has one run only. Turns before it belong to a
	// conversation the thread's backend session and replayed history no longer
	// continue: a design session that began on this thread starts the manager's
	// own conversation from its brief.
	Epoch uint64       `json:"epoch,omitempty"`
	Turns []QueuedTurn `json:"turns,omitempty"`
}

// Parked reports whether the thread's last turn ended waiting and no turn has
// been queued since. A parked thread holds no turn and is not scheduled; the
// next queued turn unparks it.
func (t Thread) Parked() bool {
	if t.Status != "waiting" {
		return false
	}
	for _, q := range t.Turns {
		if q.CompletedAt.IsZero() {
			return false
		}
	}
	return true
}

type QueuedTurn struct {
	// HistoryOrder orders claims and admission settlements independently of queue
	// position. Zero uses Sequence for traces without an explicit order.
	HistoryOrder uint64                `json:"history_order,omitempty"`
	Admission    *admission.Settlement `json:"admission,omitempty"`
	Attempts     []TurnAttempt         `json:"attempts,omitempty"`
	Sequence     uint64                `json:"sequence"`
	Request      TurnRequest           `json:"request"`
	Claim        *TurnClaim            `json:"claim,omitempty"`
	Response     *TurnResponse         `json:"response,omitempty"`
	CompletedAt  time.Time             `json:"completed_at,omitempty"`
}
type TurnClaim struct {
	Token            string    `json:"token"`
	ServiceSession   string    `json:"service_session"`
	SessionDirectory string    `json:"session_directory"`
	At               time.Time `json:"at"`
}

func (q QueuedTurn) historyOrder() uint64 {
	if q.HistoryOrder != 0 {
		return q.HistoryOrder
	}
	return q.Sequence
}

func (t Thread) orderedTurns() []QueuedTurn {
	turns := slices.Clone(t.Turns)
	slices.SortFunc(turns, func(a, b QueuedTurn) int { return cmp.Compare(a.historyOrder(), b.historyOrder()) })
	return turns
}

func (t Thread) nextHistoryOrder() uint64 {
	order := uint64(len(t.Turns))
	for _, q := range t.Turns {
		order = max(order, q.historyOrder())
	}
	return order + 1
}

// CompletedBefore returns completed turns in owned history order within the
// current epoch. A claimed or completed sequence bounds the history at that
// turn; an unclaimed or deferred request observes all completed history.
func (t Thread) CompletedBefore(sequence uint64) []QueuedTurn {
	before := t.nextHistoryOrder()
	for _, q := range t.Turns {
		if q.Sequence == sequence && q.Admission == nil && (q.Claim != nil || !q.CompletedAt.IsZero()) {
			before = q.historyOrder()
			break
		}
	}
	turns := t.orderedTurns()
	return slices.DeleteFunc(turns, func(q QueuedTurn) bool {
		return q.Sequence == sequence || q.Sequence < t.Epoch || q.historyOrder() >= before || q.CompletedAt.IsZero() || q.Response == nil
	})
}

func threadSession(t Thread) coreadapter.BackendSession {
	session := t.Identity.Session
	for _, q := range t.orderedTurns() {
		if q.Response != nil && q.Response.Result.Session != (coreadapter.BackendSession{}) {
			session = q.Response.Result.Session
		}
	}
	return session
}

// Status reports one turn's execution state: running, captured, or the thread
// status its completion retains.
func (t QueuedTurn) Status() string {
	if t.Admission != nil {
		if t.Admission.Assessment.Disposition == admission.Obsolete {
			return admission.SuppressedOutcome
		}
		return admission.DeferredOutcome
	}
	if t.Response == nil {
		return "running"
	}
	if t.CompletedAt.IsZero() {
		return "captured"
	}
	r := t.Response
	switch {
	case r.Result.Cancelled:
		return "interrupted"
	case r.Failure != "" || r.Result.IsError || r.Result.TimedOut || r.Result.ExitCode != 0 || r.Result.Signal != 0:
		return "failed"
	case r.Result.Outcome != nil && r.Result.Outcome.Status == "waiting":
		return "waiting"
	default:
		return "idle"
	}
}

type storedThread struct {
	Identity Agent                      `json:"identity"`
	Session  coreadapter.BackendSession `json:"session"`
	Status   string                     `json:"status"`
	Active   string                     `json:"active,omitempty"`
	Epoch    uint64                     `json:"epoch,omitempty"`
	Turns    []storedTurn               `json:"turns,omitempty"`
}

type storedTurn struct {
	HistoryOrder uint64                `json:"history_order,omitempty"`
	Admission    *admission.Settlement `json:"admission,omitempty"`
	Attempts     []TurnAttempt         `json:"attempts,omitempty"`
	Sequence     uint64                `json:"sequence"`
	RequestID    string                `json:"request_id,omitempty"`
	Claim        *TurnClaim            `json:"claim,omitempty"`
	ResponseID   string                `json:"response_id,omitempty"`
	CompletedAt  time.Time             `json:"completed_at,omitempty"`
}

func storeThreads(threads map[string]Thread) map[string]storedThread {
	if len(threads) == 0 {
		return nil
	}
	stored := make(map[string]storedThread, len(threads))
	for id, t := range threads {
		s := storedThread{Identity: t.Identity, Session: t.Session, Status: t.Status, Active: t.Active, Epoch: t.Epoch}
		for _, q := range t.Turns {
			turn := storedTurn{HistoryOrder: q.HistoryOrder, Admission: q.Admission, Attempts: q.Attempts, Sequence: q.Sequence, RequestID: q.Request.ID, Claim: q.Claim, CompletedAt: q.CompletedAt}
			if q.Response != nil {
				turn.ResponseID = q.Response.ID
			}
			s.Turns = append(s.Turns, turn)
		}
		stored[id] = s
	}
	return stored
}

func loadThreads(stored map[string]storedThread, records []Record, stream config.WorkstreamID) (map[string]Thread, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	requests, responses := map[string]TurnRequest{}, map[string]TurnResponse{}
	for _, rec := range records {
		switch v := rec.(type) {
		case TurnRequest:
			if v.Workstream == stream && v.Revision == 1 {
				requests[v.ID] = v
			}
		case TurnResponse:
			if v.Workstream == stream && v.Revision == 1 {
				responses[v.ID] = v
			}
		}
	}
	threads := make(map[string]Thread, len(stored))
	for id, s := range stored {
		t := Thread{Identity: s.Identity, Session: s.Session, Status: s.Status, Active: s.Active, Epoch: s.Epoch}
		for _, turn := range s.Turns {
			q := QueuedTurn{HistoryOrder: turn.HistoryOrder, Admission: turn.Admission, Attempts: turn.Attempts, Sequence: turn.Sequence, Claim: turn.Claim, CompletedAt: turn.CompletedAt}
			if turn.RequestID == "" {
				return nil, fmt.Errorf("invalid queued turn")
			}
			req, ok := requests[turn.RequestID]
			if !ok {
				return nil, fmt.Errorf("owned thread record missing")
			}
			q.Request = req
			if turn.ResponseID != "" {
				res, ok := responses[turn.ResponseID]
				if !ok {
					return nil, fmt.Errorf("owned thread record missing")
				}
				q.Response = &res
			}
			t.Turns = append(t.Turns, q)
		}
		threads[id] = t
	}
	return threads, nil
}

func validateThreads(threads map[string]Thread, records []Record, project config.ProjectID, stream config.WorkstreamID, compare map[string]bool) error {
	expected := map[string]Record{}
	for id, t := range threads {
		a := t.Identity
		if id != a.ID || (a.Project != project && a.Role != Manager) || a.Workstream != stream || a.Revision != 1 {
			return fmt.Errorf("invalid thread identity")
		}
		if err := validate(a); err != nil {
			return err
		}
		expected[recordKey(a)] = a
		active := ""
		seenTurns, seenTokens := map[string]bool{}, map[string]bool{}
		seenOrders := map[uint64]bool{}
		for i, q := range t.Turns {
			req := q.Request
			if err := validateAttempts(q); err != nil {
				return err
			}
			if err := validateAttemptHistory(t, q); err != nil {
				return err
			}
			if err := validate(req); err != nil {
				return err
			}
			if (req.Project != project && (a.Role != Manager || req.Project != a.Project)) || req.Workstream != stream || req.AgentID != id || req.ThreadID != a.ThreadID || req.Revision != 1 || q.Sequence != uint64(i+1) || seenTurns[req.TurnID] {
				return fmt.Errorf("invalid queued turn")
			}
			seenTurns[req.TurnID] = true
			if q.HistoryOrder != 0 && (seenOrders[q.HistoryOrder] || q.Claim == nil && q.Admission == nil) {
				return fmt.Errorf("invalid turn history order")
			}
			seenOrders[q.historyOrder()] = true
			if _, ok := expected[recordKey(req)]; ok {
				return ErrConflict
			}
			expected[recordKey(req)] = req
			if q.Admission != nil {
				a := q.Admission.Assessment
				if q.Response != nil || q.Admission.At.Before(req.At) || q.Admission.At.IsZero() ||
					(a.Disposition != admission.Pending && a.Disposition != admission.Unknown && a.Disposition != admission.Obsolete) ||
					(a.Disposition == admission.Obsolete) != !q.CompletedAt.IsZero() ||
					(a.Disposition != admission.Obsolete && !a.NextObservation.After(q.Admission.At)) {
					return fmt.Errorf("invalid admission settlement")
				}
				if q.Claim != nil && (!key(q.Claim.Token) || !key(q.Claim.ServiceSession) || q.Claim.At.Before(req.At) || seenTokens[q.Claim.Token]) {
					return ErrClaim
				}
				if q.Claim != nil {
					seenTokens[q.Claim.Token] = true
				}
				continue
			}
			if q.Claim == nil {
				if q.Response != nil || !q.CompletedAt.IsZero() {
					return fmt.Errorf("unclaimed turn has result")
				}
				continue
			}
			c := q.Claim
			if !key(c.Token) || !key(c.ServiceSession) || !present(c.SessionDirectory) || c.At.IsZero() || c.At.Before(req.At) || seenTokens[c.Token] {
				return fmt.Errorf("invalid turn claim or ordering")
			}
			seenTokens[c.Token] = true
			if q.Response != nil {
				res := *q.Response
				if err := validate(res); err != nil {
					return err
				}
				if (res.Project != req.Project && (a.Role != Manager || res.Project != project)) || res.Workstream != stream || res.Unit != req.Unit || res.AgentID != id || res.ThreadID != a.ThreadID || res.TurnID != req.TurnID || res.RequestID != req.ID || res.RequestRevision != req.Revision || res.Revision != 1 || res.Cause != req.Cause || res.Depth != req.Depth || res.At.Before(c.At) || res.Result.SessionDirectory != c.SessionDirectory || (res.Result.Session.Backend != "" && res.Result.Session.Backend != responseProfile(q).Backend) {
					return fmt.Errorf("invalid captured response provenance")
				}
				if _, ok := expected[recordKey(res)]; ok {
					return ErrConflict
				}
				expected[recordKey(res)] = res
			}
			if q.CompletedAt.IsZero() {
				if active != "" {
					return fmt.Errorf("multiple active turn claims")
				}
				active = req.TurnID
			} else if q.Response == nil || q.CompletedAt.Before(q.Response.At) {
				return fmt.Errorf("invalid turn completion")
			}
		}
		if t.Active != active || t.Status != threadStatus(t) || t.Session != threadSession(t) {
			return fmt.Errorf("thread state differs from turn history")
		}
	}
	found := map[string]bool{}
	for _, rec := range records {
		if rec.header().Workstream != stream {
			continue
		}
		var agentID string
		switch v := rec.(type) {
		case Agent:
			agentID = v.ID
		case TurnRequest:
			agentID = v.AgentID
		case TurnResponse:
			agentID = v.AgentID
		default:
			continue
		}
		if _, managed := threads[agentID]; !managed {
			continue
		}
		k := recordKey(rec)
		want, ok := expected[k]
		_, identity := rec.(Agent)
		if !ok || found[k] || ((identity || compare[k]) && !equalJSON(want, rec)) {
			return fmt.Errorf("owned thread log differs from workflow: %w", ErrConflict)
		}
		found[k] = true
	}
	if len(found) != len(expected) {
		return fmt.Errorf("owned thread record missing")
	}
	return nil
}

// CreateThread atomically records identity and an empty durable queue. An exact
// retry is harmless; an existing identity cannot be rebound to another role.
func (r *Repository) CreateThread(ctx context.Context, agent Agent) error {
	r, err := r.scoped(agent.Workstream)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := validate(agent); err != nil {
		return err
	}
	if agent.Project != r.project || agent.Revision != 1 {
		return ErrConflict
	}
	log, _, err := r.loadWorkflow(agent.Workstream)
	if err != nil {
		return err
	}
	if old, ok := log.Threads[agent.ID]; ok {
		if equalJSON(old.Identity, agent) {
			return nil
		}
		return ErrConflict
	}
	if log.Threads == nil {
		log.Threads = map[string]Thread{}
	}
	log.Threads[agent.ID] = Thread{Identity: agent, Session: agent.Session, Status: "idle"}
	return r.saveThread(ctx, agent.Workstream, log, agent)
}

// Manager is the stored name of the manager role: the agent ID, role and
// thread ID of a workstream's manager thread, the name of that thread's
// directory, and the decider of the manager's own decisions. Saved traces hold
// this value, so it must not change.
const Manager = "chief_of_staff"

// EnsureManager creates the manager thread of stream's workgroup
// unless it already exists, and returns the thread. The thread lives on the
// workgroup's host (its first member), so no other member ever gets a thread
// of its own. The first creation fixes the identity's timestamp and actor;
// later calls leave it unchanged.
func (r *Repository) EnsureManager(ctx context.Context, stream config.WorkstreamID, at time.Time, actor Actor) (Thread, error) {
	host, err := r.ManagerHost(stream)
	if err != nil {
		return Thread{}, err
	}
	hr, err := r.scoped(host)
	if err != nil {
		return Thread{}, err
	}
	hr.mu.Lock()
	defer hr.mu.Unlock()
	return hr.ensureManager(ctx, host, at, actor)
}

func (r *Repository) ensureManager(ctx context.Context, stream config.WorkstreamID, at time.Time, actor Actor) (Thread, error) {
	log, _, err := r.loadWorkflow(stream)
	if err != nil {
		return Thread{}, err
	}
	if t, ok := log.Threads[Manager]; ok {
		if t.Identity.Role != Manager || t.Identity.ThreadID != Manager {
			return Thread{}, fmt.Errorf("%w: agent %s has another role", ErrConflict, ManagerDisplay)
		}
		return r.snapshot(t), nil
	}
	agent := Agent{Header: Header{Schema: "osmia.trace.agent", Version: Version, ID: Manager, Revision: 1, Project: r.project, Workstream: stream, At: at, Actor: actor, Cause: "manager-create"}, Role: Manager, ThreadID: Manager}
	if err := validate(agent); err != nil {
		return Thread{}, err
	}
	if log.Threads == nil {
		log.Threads = map[string]Thread{}
	}
	t := Thread{Identity: agent, Status: "idle"}
	log.Threads[Manager] = t
	if err := r.saveThread(ctx, stream, log, agent); err != nil {
		return Thread{}, err
	}
	return t, nil
}

// Designer is the agent, thread and role ID of a design session's own thread.
// The design conversation lives there, apart from the manager thread
// that continues a started workgroup.
const Designer = "designer"

// ManagerLike reports whether role is a role whose turns answer the owner in a
// conversation: the manager and the design agent. Neither holds a
// capacity slot or waits for a factory pause the way the factory's own roles do.
func ManagerLike(role string) bool { return role == Manager || role == Designer }

// EnsureDesigner creates the design thread of the design session stream
// unless it already exists, and returns the thread. The thread lives in
// stream's own trace; the first creation fixes the identity's timestamp and
// actor.
func (r *Repository) EnsureDesigner(ctx context.Context, stream config.WorkstreamID, at time.Time, actor Actor) (Thread, error) {
	sr, err := r.scoped(stream)
	if err != nil {
		return Thread{}, err
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	log, _, err := sr.loadWorkflow(stream)
	if err != nil {
		return Thread{}, err
	}
	if t, ok := log.Threads[Designer]; ok {
		if t.Identity.Role != Designer || t.Identity.ThreadID != Designer {
			return Thread{}, fmt.Errorf("%w: agent %s has another role", ErrConflict, Designer)
		}
		return sr.snapshot(t), nil
	}
	agent := Agent{Header: Header{Schema: "osmia.trace.agent", Version: Version, ID: Designer, Revision: 1, Project: sr.project, Workstream: stream, At: at, Actor: actor, Cause: "designer-create"}, Role: Designer, ThreadID: Designer}
	if err := validate(agent); err != nil {
		return Thread{}, err
	}
	if log.Threads == nil {
		log.Threads = map[string]Thread{}
	}
	t := Thread{Identity: agent, Status: "idle"}
	log.Threads[Designer] = t
	if err := sr.saveThread(ctx, stream, log, agent); err != nil {
		return Thread{}, err
	}
	return t, nil
}

// DesignerThread returns a snapshot of the design thread of the design session
// stream, or os.ErrNotExist before it is created.
func (r *Repository) DesignerThread(stream config.WorkstreamID) (Thread, error) {
	return r.Thread(stream, Designer)
}

// BeginFreshManager starts a new conversation on stream's own
// manager thread when the thread already holds turns: later turns
// resume none of the earlier backend sessions and replay none of the earlier
// requests. A thread without turns, or one already begun afresh, is left as it
// is. r must be the project's own repository.
func (r *Repository) BeginFreshManager(ctx context.Context, stream config.WorkstreamID) error {
	sr, err := r.scoped(stream)
	if err != nil {
		return err
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	log, _, err := sr.loadWorkflow(stream)
	if err != nil {
		return err
	}
	t, ok := log.Threads[Manager]
	if !ok || t.Epoch != 0 || len(t.Turns) == 0 {
		return nil
	}
	t.Epoch = uint64(len(t.Turns) + 1)
	log.Threads[Manager] = t
	return sr.saveThread(ctx, stream, log)
}

// RetractManager removes stream's own manager thread identity,
// if one was created before stream joined a cross-repo workgroup. Once
// RecordCrossRepoWorkgroup points stream at its shared thread in the
// workgroup's own trace, the unused identity on stream's own repository
// would make the manager authoritative in two places. It changes
// nothing when stream carries no manager thread of its own. It
// refuses, changing nothing, when that thread already has turns. r must be
// the project's own repository, not an instance already scoped to one
// workstream.
func (r *Repository) RetractManager(ctx context.Context, stream config.WorkstreamID) error {
	sr, err := r.scoped(stream)
	if err != nil {
		return err
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	log, _, err := sr.loadWorkflow(stream)
	if err != nil {
		return err
	}
	t, ok := log.Threads[Manager]
	if !ok {
		return nil
	}
	if len(t.Turns) > 0 {
		return fmt.Errorf("%w: workstream %s already has manager turns of its own", ErrConflict, stream)
	}
	delete(log.Threads, Manager)
	return sr.saveThread(ctx, stream, log)
}

// ManagerThread returns a snapshot of the shared manager thread
// of stream's workgroup, or os.ErrNotExist before it is created.
func (r *Repository) ManagerThread(stream config.WorkstreamID) (Thread, error) {
	host, err := r.ManagerHost(stream)
	if err != nil {
		return Thread{}, err
	}
	return r.Thread(host, Manager)
}

// Thread returns a detached snapshot. A claim from a previous service session
// without a captured result is exposed as interrupted, never eligible for retry.
func (r *Repository) Thread(stream config.WorkstreamID, agent string) (Thread, error) {
	r, err := r.scoped(stream)
	if err != nil {
		return Thread{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	threads, err := r.readThreads(stream)
	if err != nil {
		return Thread{}, err
	}
	t, ok := threads[agent]
	if !ok {
		return Thread{}, os.ErrNotExist
	}
	return r.snapshot(t.clone()), nil
}

// Threads returns detached snapshots of every thread in the workstream, ordered
// by agent ID, with the same interruption view as Thread.
func (r *Repository) Threads(stream config.WorkstreamID) ([]Thread, error) {
	r, err := r.scoped(stream)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, err := r.readThreads(stream)
	if err != nil {
		return nil, err
	}
	threads := make([]Thread, 0, len(stored))
	for _, id := range slices.Sorted(maps.Keys(stored)) {
		threads = append(threads, r.snapshot(stored[id].clone()))
	}
	return threads, nil
}

func (r *Repository) snapshot(t Thread) Thread {
	for _, q := range t.Turns {
		if q.Request.TurnID == t.Active && q.Response == nil && q.Claim.ServiceSession != r.session && !r.turnHeld(q.Request.TurnID) {
			t.Status = "interrupted"
		}
	}
	return t
}

// EnqueueTurn fixes the request and its profile at acceptance. Sequence numbers
// reflect serialized durable acceptance, not timestamps or goroutine launch order.
// A manager turn is always enqueued on the workgroup's shared thread,
// so req.Workstream is rewritten to the workgroup's host when it names
// another member: callers that address the manager by any member's
// ID reach the one thread every member shares.
func (r *Repository) EnqueueTurn(ctx context.Context, req TurnRequest) (QueuedTurn, error) {
	if req.AgentID == Manager {
		host, err := r.ManagerHost(req.Workstream)
		if err != nil {
			return QueuedTurn{}, err
		}
		req.Workstream = host
	}
	r, err := r.scoped(req.Workstream)
	if err != nil {
		return QueuedTurn{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	log, view, err := r.loadWorkflow(req.Workstream)
	if err != nil {
		return QueuedTurn{}, err
	}
	t, ok := log.Threads[req.AgentID]
	if !ok {
		return QueuedTurn{}, os.ErrNotExist
	}
	for _, q := range t.Turns {
		if q.Request.TurnID == req.TurnID {
			if equalJSON(q.Request, req) {
				return q, nil
			}
			return QueuedTurn{}, ErrConflict
		}
	}
	if err := admitTurn(ctx, req.Workstream, view); err != nil {
		return QueuedTurn{}, err
	}
	if req.Task != (admission.Reference{}) {
		delivery, err := r.TaskDelivery(req.Task)
		if err != nil {
			return QueuedTurn{}, err
		}
		if delivery.Request.AgentID != req.AgentID || delivery.Request.ThreadID != req.ThreadID {
			return QueuedTurn{}, ErrConflict
		}
		reserved := false
		for _, accepted := range delivery.Requests() {
			if accepted.TurnID == req.TurnID {
				if !equalJSON(accepted, req) {
					return QueuedTurn{}, ErrConflict
				}
				reserved = true
			}
		}
		if !reserved {
			return QueuedTurn{}, ErrConflict
		}
	}
	q := QueuedTurn{Sequence: uint64(len(t.Turns) + 1), Request: req}
	t.Turns = append(t.Turns, q)
	log.Threads[req.AgentID] = t
	if err := r.saveThread(ctx, req.Workstream, log, req); err != nil {
		return QueuedTurn{}, err
	}
	return q, nil
}

// ClaimTurn reserves the oldest pending request without an expiring lease. A
// repeated token returns its original claim; it cannot reserve a successor.
func (r *Repository) ClaimTurn(ctx context.Context, stream config.WorkstreamID, agent, token, directory string, at time.Time) (QueuedTurn, error) {
	return r.claimTurn(ctx, stream, agent, "", token, directory, at)
}

// ClaimTurnFor claims only the named turn when it is the next eligible request.
// It cannot transfer resources prepared for that turn to a successor.
func (r *Repository) ClaimTurnFor(ctx context.Context, stream config.WorkstreamID, agent, turn, token, directory string, at time.Time) (QueuedTurn, error) {
	return r.claimTurn(ctx, stream, agent, turn, token, directory, at)
}

func (r *Repository) claimTurn(ctx context.Context, stream config.WorkstreamID, agent, expected, token, directory string, at time.Time) (QueuedTurn, error) {
	r, err := r.scoped(stream)
	if err != nil {
		return QueuedTurn{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	log, view, err := r.loadWorkflow(stream)
	if err != nil {
		return QueuedTurn{}, err
	}
	t, ok := log.Threads[agent]
	if !ok {
		return QueuedTurn{}, os.ErrNotExist
	}
	for _, q := range t.Turns {
		if q.Claim != nil && q.Claim.Token == token {
			if expected != "" && q.Request.TurnID != expected {
				return q, ErrConflict
			}
			if q.Claim.SessionDirectory != directory || !q.Claim.At.Equal(at) {
				return QueuedTurn{}, ErrConflict
			}
			if q.Claim.ServiceSession != r.session || !q.CompletedAt.IsZero() {
				return q, ErrClaim
			}
			return q, nil
		}
	}
	if t.Active != "" {
		return QueuedTurn{}, ErrClaimed
	}
	if err := admitTurn(ctx, stream, view); err != nil {
		return QueuedTurn{}, err
	}
	for i, q := range t.Turns {
		if !q.CompletedAt.IsZero() || q.Admission != nil && at.Before(q.Admission.Assessment.NextObservation) {
			continue
		}
		if q.Claim != nil && q.Admission == nil {
			continue
		}
		if expected != "" && q.Request.TurnID != expected {
			return QueuedTurn{}, ErrNoTurn
		}
		firstAt := at
		if q.Claim != nil {
			firstAt = q.Claim.At
		}
		q.Claim = &TurnClaim{Token: token, ServiceSession: r.session, SessionDirectory: directory, At: firstAt}
		q.HistoryOrder = t.nextHistoryOrder()
		q.Admission = nil
		t.Turns[i], t.Active, t.Status = q, q.Request.TurnID, "running"
		log.Threads[agent] = t
		if err := r.saveThread(ctx, stream, log); err != nil {
			return q, err
		}
		return q, nil
	}
	return QueuedTurn{}, ErrNoTurn
}

// CaptureTurn persists the adapter's final/partial result before completion. The
// exact response is retryable even after reopening; changed evidence is rejected.
func (r *Repository) CaptureTurn(ctx context.Context, token string, response TurnResponse) error {
	r, err := r.scoped(response.Workstream)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	log, _, err := r.loadWorkflow(response.Workstream)
	if err != nil {
		return err
	}
	t, ok := log.Threads[response.AgentID]
	if !ok {
		return os.ErrNotExist
	}
	for i, q := range t.Turns {
		if q.Request.TurnID != response.TurnID {
			continue
		}
		if q.Claim == nil || q.Claim.Token != token {
			return ErrClaim
		}
		if q.Response != nil {
			if equalJSON(*q.Response, response) {
				return nil
			}
			return ErrConflict
		}
		if q.Claim.ServiceSession != r.session || t.Active != response.TurnID {
			return ErrClaim
		}
		q.Response = &response
		t.Turns[i], t.Status = q, "captured"
		if response.Result.Session != (coreadapter.BackendSession{}) {
			t.Session = response.Result.Session
		}
		log.Threads[response.AgentID] = t
		return r.saveThread(ctx, response.Workstream, log, response)
	}
	return ErrClaim
}

// AbandonTurn completes a turn that a previous service session reserved and
// never captured a result for. The exclusive repository lock proves that
// session is gone, and the thread becomes eligible for its next request. A
// turn whose final attempt has no result, or that has no attempt, is recorded
// as interrupted with the claim's start time and session directory, and that
// result also completes the final attempt. A turn whose final attempt recorded
// a result is completed with that result and failure, and its status follows
// them. A turn reserved by this session, one with a captured result, and one
// that is not reserved are refused with ErrClaim.
func (r *Repository) AbandonTurn(ctx context.Context, stream config.WorkstreamID, agent, turn string, at time.Time) error {
	r, err := r.scoped(stream)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if at.IsZero() {
		return fmt.Errorf("timestamp required")
	}
	log, _, err := r.loadWorkflow(stream)
	if err != nil {
		return err
	}
	t, ok := log.Threads[agent]
	if !ok {
		return os.ErrNotExist
	}
	for i, q := range t.Turns {
		if q.Request.TurnID != turn {
			continue
		}
		if q.Claim == nil || q.Response != nil || q.Claim.ServiceSession == r.session || t.Active != turn {
			return ErrClaim
		}
		if at.Before(q.Claim.At) {
			at = q.Claim.At
		}
		req := q.Request
		h := req.Header
		h.Project = r.project
		h.Schema, h.ID, h.At, h.Actor = "osmia.trace.turn-response", EventID(req.ID, "response"), at, Actor{Kind: "service", ID: "thread-recovery"}
		response := TurnResponse{Header: h, AgentID: agent, ThreadID: req.ThreadID, TurnID: turn, RequestID: req.ID, RequestRevision: req.Revision,
			Result:  coreadapter.SessionResult{SessionDirectory: q.Claim.SessionDirectory, StartedAt: q.Claim.At, Cancelled: true, IsError: true, ErrorSubtype: "interrupted"},
			Failure: "the service stopped before the turn captured a result"}
		settleAttempt(&q, &response)
		q.Response, q.CompletedAt = &response, at
		t.Turns[i], t.Active = q, ""
		t.Status = threadStatus(t)
		if response.Result.Session != (coreadapter.BackendSession{}) {
			t.Session = response.Result.Session
		}
		log.Threads[agent] = t
		return r.saveThread(ctx, stream, log, response)
	}
	return ErrClaim
}

// RecoverUnclaimedTurn records the preparation of a session directory whose
// claim was not published before the previous service stopped. The directory
// is durable evidence that preparation reached this turn; no agent result is
// assumed. Callers must check for the directory while holding service
// ownership, before dispatch begins.
func (r *Repository) RecoverUnclaimedTurn(ctx context.Context, stream config.WorkstreamID, agent, turn, directory string, at time.Time) error {
	r, err := r.scoped(stream)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if directory == "" || at.IsZero() {
		return fmt.Errorf("session directory and timestamp required")
	}
	log, _, err := r.loadWorkflow(stream)
	if err != nil {
		return err
	}
	t, ok := log.Threads[agent]
	if !ok {
		return os.ErrNotExist
	}
	if t.Active != "" {
		return ErrClaimed
	}
	for i, q := range t.Turns {
		if q.Request.TurnID != turn {
			continue
		}
		if q.Claim != nil || q.Response != nil || !q.CompletedAt.IsZero() {
			return ErrClaim
		}
		if at.Before(q.Request.At) {
			at = q.Request.At
		}
		q.Claim = &TurnClaim{Token: EventID(q.Request.ID, "recovery-claim"), ServiceSession: r.session, SessionDirectory: directory, At: at}
		q.HistoryOrder = t.nextHistoryOrder()
		h := q.Request.Header
		h.Project = r.project
		h.Schema, h.ID, h.At, h.Actor = "osmia.trace.turn-response", EventID(q.Request.ID, "response"), at, Actor{Kind: "service", ID: "thread-recovery"}
		response := TurnResponse{Header: h, AgentID: agent, ThreadID: q.Request.ThreadID, TurnID: turn, RequestID: q.Request.ID, RequestRevision: q.Request.Revision,
			Result:  coreadapter.SessionResult{SessionDirectory: directory, StartedAt: at, Cancelled: true, IsError: true, ErrorSubtype: "interrupted"},
			Failure: "the service stopped before the turn claim was recorded"}
		q.Response, q.CompletedAt = &response, at
		t.Turns[i] = q
		t.Status = threadStatus(t)
		log.Threads[agent] = t
		return r.saveThread(ctx, stream, log, response)
	}
	return ErrClaim
}

func settleAttempt(q *QueuedTurn, response *TurnResponse) {
	n := len(q.Attempts)
	if n == 0 {
		return
	}
	q.Attempts = slices.Clone(q.Attempts)
	last := &q.Attempts[n-1]
	if last.Result != nil {
		response.Result, response.Failure, response.FailureClass = *last.Result, last.Failure, last.FailureClass
		return
	}
	result := response.Result
	last.Result, last.Failure, last.FailureClass = &result, response.Failure, response.FailureClass
}

// CancelTurns completes every unfinished turn of the workstream that no runner
// of this repository session holds: queued turns and turns a previous session
// reserved without a captured result. Each is recorded as cancelled with the
// given actor and reason, and a reserved turn's final attempt without a result
// receives that result, except a reserved turn whose final attempt recorded a
// result: that turn keeps the attempt's result and failure. A turn this
// session reserved, or one with a captured result, is left to its runner, and
// later turns of its thread wait for another call. It returns the number of
// turns it completed.
func (r *Repository) CancelTurns(ctx context.Context, stream config.WorkstreamID, at time.Time, actor Actor, reason string) (int, error) {
	return r.cancelTurns(ctx, stream, at, actor, reason, func(Thread, QueuedTurn) bool { return true }, nil)
}

// CancelUnitTurns supersedes only unfinished turns for changed units. Running
// turns held by this repository session finish before their replacements run.
func (r *Repository) CancelUnitTurns(ctx context.Context, stream config.WorkstreamID, units []string, at time.Time, actor Actor, reason string) (int, error) {
	return r.cancelTurns(ctx, stream, at, actor, reason, func(_ Thread, q QueuedTurn) bool {
		return slices.Contains(units, q.Request.Unit)
	}, nil)
}

// CancelThreadTurns completes the selected turns that no runner of this
// repository session holds, preserving captured results and live claims.
func (r *Repository) CancelThreadTurns(ctx context.Context, stream config.WorkstreamID, agent string, turns []string, at time.Time, actor Actor, reason string) (int, error) {
	return r.cancelTurns(ctx, stream, at, actor, reason, func(t Thread, q QueuedTurn) bool {
		return t.Identity.ID == agent && (t.Active == "" || slices.Contains(turns, t.Active)) && slices.Contains(turns, q.Request.TurnID)
	}, nil)
}

// CancelQueuedTurn cancels only the named request if it has never been claimed
// or attempted and has no captured response. The selection and cancellation
// share the thread lock, so a runner that acquires it first keeps its claim.
func (r *Repository) CancelQueuedTurn(ctx context.Context, stream config.WorkstreamID, agent, turn string, at time.Time, actor Actor, reason string) (int, error) {
	return r.cancelTurns(ctx, stream, at, actor, reason, func(t Thread, q QueuedTurn) bool {
		return t.Identity.ID == agent && t.Active == "" && q.Request.TurnID == turn && q.Claim == nil && len(q.Attempts) == 0 && q.Response == nil
	}, nil)
}

// CancelReturnedTurn cancels only the named active turn when this session
// still holds the matching claim token without a captured response. The caller
// must supply the token acquired by its own invocation and have waited for
// its runner to return. Other turns remain untouched; CancelTurns can cancel
// queued successors afterwards.
func (r *Repository) CancelReturnedTurn(ctx context.Context, stream config.WorkstreamID, agent, turn, token string, at time.Time, actor Actor, reason string) (int, error) {
	selected := func(t Thread, q QueuedTurn) bool {
		return t.Identity.ID == agent && t.Active == turn && q.Request.TurnID == turn && q.Claim != nil && q.Claim.Token == token
	}
	return r.cancelTurns(ctx, stream, at, actor, reason, selected, selected)
}

// CurrentTurnClaim reports whether this repository session reserved the turn.
// Claims retained from a stopped service can resume after a change boundary.
func (r *Repository) CurrentTurnClaim(stream config.WorkstreamID, claim *TurnClaim) (bool, error) {
	scoped, err := r.scoped(stream)
	if err != nil {
		return false, err
	}
	return claim != nil && claim.ServiceSession == scoped.session, nil
}

func (r *Repository) cancelTurns(ctx context.Context, stream config.WorkstreamID, at time.Time, actor Actor, reason string, selected, returned func(Thread, QueuedTurn) bool) (int, error) {
	r, err := r.scoped(stream)
	if err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if at.IsZero() || !present(reason) {
		return 0, fmt.Errorf("timestamp and reason required")
	}
	log, _, err := r.loadWorkflow(stream)
	if err != nil {
		return 0, err
	}
	var responses []Record
	suppressed := 0
	for _, agent := range slices.Sorted(maps.Keys(log.Threads)) {
		t := log.Threads[agent]
		changed := false
	turns:
		for i, q := range t.Turns {
			if !selected(t, q) || returned != nil && (q.Claim == nil || q.Claim.ServiceSession != r.session) {
				continue
			}
			if q.Admission != nil && q.CompletedAt.IsZero() {
				done := at
				if done.Before(q.Admission.At) {
					done = q.Admission.At
				}
				q.Admission = &admission.Settlement{Assessment: admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: reason}, At: done}
				q.CompletedAt = done
				q.HistoryOrder = t.nextHistoryOrder()
				t.Turns[i] = q
				suppressed++
				changed = true
				continue
			}
			switch {
			case !q.CompletedAt.IsZero():
				continue
			case q.Response != nil, q.Claim != nil && q.Claim.ServiceSession == r.session && (returned == nil || !returned(t, q)):
				break turns
			}
			req := q.Request
			done := at
			if done.Before(req.At) {
				done = req.At
			}
			if q.Claim == nil {
				q.HistoryOrder = t.nextHistoryOrder()
				q.Claim = &TurnClaim{Token: EventID(req.ID, "cancel"), ServiceSession: r.session, SessionDirectory: "none", At: done}
			} else if done.Before(q.Claim.At) {
				done = q.Claim.At
			}
			h := req.Header
			h.Project = r.project
			h.Schema, h.ID, h.At, h.Actor = "osmia.trace.turn-response", EventID(req.ID, "response"), done, actor
			response := TurnResponse{Header: h, AgentID: agent, ThreadID: req.ThreadID, TurnID: req.TurnID, RequestID: req.ID, RequestRevision: req.Revision,
				Result:  coreadapter.SessionResult{SessionDirectory: q.Claim.SessionDirectory, StartedAt: q.Claim.At, Cancelled: true, IsError: true, ErrorSubtype: "cancelled"},
				Failure: reason}
			settleAttempt(&q, &response)
			q.Response, q.CompletedAt = &response, done
			t.Turns[i], t.Active = q, ""
			t.Status = threadStatus(t)
			if response.Result.Session != (coreadapter.BackendSession{}) {
				t.Session = response.Result.Session
			}
			responses = append(responses, response)
			changed = true
		}
		if changed {
			t.Status = threadStatus(t)
			log.Threads[agent] = t
		}
	}
	if len(responses)+suppressed == 0 {
		return 0, nil
	}
	return len(responses) + suppressed, r.saveThread(ctx, stream, log, responses...)
}

// CompleteTurn releases the reservation only after result capture. It can finish
// a captured turn after restart without running the backend again.
func (r *Repository) CompleteTurn(ctx context.Context, stream config.WorkstreamID, agent, turn, token string, at time.Time) error {
	r, err := r.scoped(stream)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	log, _, err := r.loadWorkflow(stream)
	if err != nil {
		return err
	}
	t, ok := log.Threads[agent]
	if !ok {
		return os.ErrNotExist
	}
	for i, q := range t.Turns {
		if q.Request.TurnID != turn {
			continue
		}
		if q.Claim == nil || q.Claim.Token != token || q.Response == nil {
			return ErrClaim
		}
		if !q.CompletedAt.IsZero() {
			if q.CompletedAt.Equal(at) {
				return nil
			}
			return ErrConflict
		}
		q.CompletedAt = at
		t.Turns[i], t.Active = q, ""
		t.Status = threadStatus(t)
		log.Threads[agent] = t
		return r.saveThread(ctx, stream, log)
	}
	return ErrClaim
}

func (r *Repository) saveThread(ctx context.Context, stream config.WorkstreamID, log workflowLog, additions ...Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	old := r.workflows[stream]
	if old == nil {
		return fmt.Errorf("workstream %s: workflow written before it was loaded", stream)
	}
	changed := map[string]Thread{}
	for id, t := range storeThreads(log.Threads) {
		body, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if old.threads[id] != string(body) {
			changed[id] = log.Threads[id]
		}
	}
	records, err := r.records(func(v Record) bool {
		var agentID string
		switch rec := v.(type) {
		case Agent:
			agentID = rec.ID
		case TurnRequest:
			agentID = rec.AgentID
		case TurnResponse:
			agentID = rec.AgentID
		}
		_, ok := changed[agentID]
		return ok
	})
	if err != nil {
		return err
	}
	records = append(records, additions...)
	added := map[string]bool{}
	for _, rec := range additions {
		added[recordKey(rec)] = true
	}
	if err := validateThreads(changed, records, r.project, stream, added); err != nil {
		return err
	}
	if err := r.publish(ctx, change{records: additions, stream: stream, workflow: &log, message: "Record workflow transaction"}); err != nil {
		return err
	}
	_ = r.wake.Notify(context.Background())
	return nil
}

func responseProfile(q QueuedTurn) coreadapter.Profile {
	if len(q.Attempts) > 0 {
		return q.Attempts[len(q.Attempts)-1].Profile
	}
	return q.Request.Profile
}
