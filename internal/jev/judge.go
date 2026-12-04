// Package jev asks Jev, TypeSafe's System One model, the bounded judgments of
// Osmia's turns, and owns what Osmia does with them: judgment identity, trace
// records, reuse after a restart, acceptance thresholds and ledger costs.
// agentcore's jev sends the requests, with retries, cool-down and status.
// Nothing here runs on the scheduling path.
package jev

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	corejev "github.com/kpenfound/agentcore/jev"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/trace"
)

// Role is the ledger role of Jev's costs.
const Role = "jev"

const maxAttempts = 2

const maxRecordedRequest = 64 << 10

var taskName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// Source identifies a trace record, at a revision, that a judgment's state
// was built from, so the record shows what the answers rest on. Kind is the
// record kind, such as "turn-response" or "ruling".
type Source struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision int    `json:"revision,omitempty"`
}

// Judgment is one bounded judgment asked inside a turn.
type Judgment struct {
	// Scope is the turn the judgment runs in; its project, workstream,
	// thread, turn and role are required.
	Scope coreadapter.Scope
	// Cause is the trace record that asked for the judgment, normally the
	// turn request, and Depth its causal depth. The cause scopes reuse: a
	// retried attempt of the same turn request gets the decision recorded
	// for it, while another turn asks afresh.
	Cause string
	Depth int
	// Task names what is judged, in lowercase letters, digits and hyphens.
	// Version numbers its questions, the meaning given to their answers and
	// the thresholds Accept holds in code; bump it whenever any of them
	// changes. Decisions recorded under the old version stay as they were.
	Task    string
	Version int
	// Acceptance names the configured values Accept applies, such as a
	// threshold the owner sets. It is part of the judgment's identity and
	// record, so a changed value is a new judgment and a recorded decision
	// keeps the value it was made with.
	Acceptance string
	Sources    []Source
	// Occurrence ties the judgment to one subject occurrence of a decision
	// kind. It is part of the judgment's identity and record.
	Occurrence *Occurrence
	// MaxBytes, when positive, bounds the request body; a larger request
	// is recorded as a fallback without being sent.
	MaxBytes  int
	rejection string
	// Request is the state and questions sent. Include only what the
	// question needs; it is recorded in the trace.
	Request systemone.Request
	// Accept applies the task's own thresholds to a valid response and
	// returns why it is not accepted, or "" to accept it. It must decide
	// from the response alone, since its verdict is recorded and reused;
	// Response.Model names the version that answered, against which the
	// thresholds were tuned. A nil Accept accepts every valid response.
	Accept func(systemone.Response) string
}

// Outcome is whether a judgment's answers are used.
type Outcome = corejev.Outcome

const (
	Accepted = corejev.Accepted
	Fallback = corejev.Fallback
)

// Decision is a judgment's result. Use the answers only when Outcome is
// Accepted; on a fallback, take the path the workflow takes without Jev.
type Decision struct {
	Blocked *admission.Blocked
	// ID is the judgment's trace record, empty when nothing was recorded.
	ID      string
	Outcome Outcome
	// Reason and Detail say why a fallback fell back.
	Reason Reason
	Detail string
	// Response holds the answers whenever the provider gave valid ones,
	// including a declined fallback's, which are kept for evaluation and
	// must not drive the workflow.
	Response *systemone.Response
	// Recovered says the decision was read from the trace, as recorded
	// when the workflow first used it, rather than asked now.
	Recovered bool
}

// The states of a judgment record. A started revision with no later one is
// an interrupted attempt; accepted and fallback revisions are final.
const (
	StateDeferred = "deferred"
	StateStarted  = "started"
	StateAccepted = "accepted"
	StateFallback = "fallback"
)

// Record is the content of a judgment's trace document, one revision per
// state: a started revision before each attempt's request, and one final
// revision. A fallback that sends no request has only its final revision.
type Record struct {
	Admission *admission.Assessment `json:"admission,omitempty"`
	Scope     coreadapter.Scope     `json:"scope"`
	Task      string                `json:"task"`
	Version   int                   `json:"version"`
	// Acceptance is the judgment's configured acceptance values.
	Acceptance string `json:"acceptance,omitempty"`
	// Occurrence is the subject occurrence a decision judgment belongs to.
	Occurrence *Occurrence `json:"occurrence,omitempty"`
	// Model is the configured model; ResolvedModel the versioned model
	// that answered.
	Model   string   `json:"model"`
	Sources []Source `json:"sources,omitempty"`
	// Digest is the SHA-256 of the request body and RequestBytes its size.
	// Request is the body itself when it is at most 64 KiB.
	Digest       string          `json:"digest"`
	RequestBytes int             `json:"request_bytes"`
	Request      json.RawMessage `json:"request,omitempty"`
	State        string          `json:"state"`
	// Attempt numbers the attempt this revision belongs to, from 1.
	Attempt       int                         `json:"attempt"`
	ResolvedModel string                      `json:"resolved_model,omitempty"`
	Answers       map[string]systemone.Answer `json:"answers,omitempty"`
	Reason        Reason                      `json:"reason,omitempty"`
	Detail        string                      `json:"detail,omitempty"`
	Usage         *systemone.Usage            `json:"usage,omitempty"`
	// Requests counts the attempt's requests, a retry included, and
	// DurationMS how long they took.
	Requests   int   `json:"requests,omitempty"`
	DurationMS int64 `json:"duration_ms,omitempty"`
	// Refused is set by a later revision of an accepted decision judgment
	// when the service refused the transition its binding pick called for. The
	// pick is then never applied again and the decision is the owner's.
	Refused string `json:"refused,omitempty"`
}

// Path is where a judgment's record lives in its workstream's trace.
func Path(id string) string { return "judgments/" + id + ".json" }

// Judge asks Jev the judgments of every project's turns. One Judge serves the
// whole service, so an outage cools every caller down together. It must be
// called from turn execution, never from scheduling: a judgment waits on a
// network call. A Judge is always non-nil; without an API key it is
// unconfigured and every judgment falls back.
type Judge struct {
	// Config returns the current settings.
	Config func() config.Jev
	// Provider returns the provider for settings and a key. Nil uses a
	// systemone.Client for the settings' URL and model.
	Provider func(settings corejev.Settings, key string) Provider
	// Getenv reads the API key. Nil uses os.Getenv.
	Getenv func(string) string
	Now    func() time.Time

	once  sync.Once
	asker *corejev.Judge

	failMu  sync.Mutex
	failure *transitionFailure
}

func (j *Judge) core() *corejev.Judge {
	j.once.Do(func() {
		j.asker = &corejev.Judge{Config: func() corejev.Settings { return j.Config().Settings() }, Provider: func(settings corejev.Settings, key string) Provider {
			var provider Provider = systemone.Client{BaseURL: settings.URL, Model: settings.Model, APIKey: key}
			if j.Provider != nil {
				provider = j.Provider(settings, key)
			}
			return admittedProvider{provider}
		}, Getenv: j.Getenv, Now: j.Now}
	})
	return j.asker
}

func (j *Judge) now() time.Time {
	if j.Now != nil {
		return j.Now()
	}
	return time.Now()
}

func (j Judgment) validate() error {
	s := j.Scope
	for _, k := range []string{s.Thread, s.Turn, s.Role} {
		if !traceKey.MatchString(k) {
			return errors.New("judgment scope needs a thread, turn and role")
		}
	}
	if s.Project == "" || s.Workstream == "" || s.Unit != "" && !traceKey.MatchString(s.Unit) {
		return errors.New("judgment scope needs a project and workstream")
	}
	if !taskName.MatchString(j.Task) || j.Version < 1 {
		return errors.New("judgment needs a task name and a positive version")
	}
	if j.Cause == "" || j.Depth < 0 {
		return errors.New("judgment needs a cause")
	}
	return j.Request.Validate()
}

var traceKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Evaluate returns the judgment's decision; repo is the trace of the
// judgment's project. The judgment is identified by its cause, task, version,
// acceptance and exact request, so the same judgment asked again, after a
// restart included, returns the decision recorded the first time instead of
// asking again, and changed inputs are a new judgment. Every failure is a fallback; Evaluate never
// returns accepted answers it could not record. It waits for at most two
// requests of the configured timeout, and returns when ctx ends, leaving the
// attempt interrupted.
func (j *Judge) Evaluate(ctx context.Context, repo *trace.Repository, judgment Judgment) Decision {
	settings := j.Config()
	if err := judgment.validate(); err != nil {
		return Decision{Outcome: Fallback, Reason: ReasonRejected, Detail: err.Error()}
	}
	body, err := judgment.Request.Body(settings.Model)
	if err != nil {
		return Decision{Outcome: Fallback, Reason: ReasonRejected, Detail: err.Error()}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	parts := []any{judgment.Cause, judgment.Task, judgment.Version, digest}
	if judgment.Acceptance != "" {
		parts = append(parts, judgment.Acceptance)
	}
	if o := judgment.Occurrence; o != nil {
		parts = append(parts, o.Kind, o.Key, o.Ask)
	}
	identity, _ := json.Marshal(parts)
	id := fmt.Sprintf("judgment_%x", sha256.Sum256(identity))
	stream := config.WorkstreamID(judgment.Scope.Workstream)

	latest, revision, err := load(repo, stream, id)
	if err != nil {
		return Decision{ID: id, Outcome: Fallback, Reason: ReasonUnrecorded, Detail: "judgment record cannot be read"}
	}
	if revision > 0 && latest.State != StateStarted && latest.State != StateDeferred {
		return latest.decision(id, true)
	}
	base := Record{Scope: judgment.Scope, Task: judgment.Task, Version: judgment.Version, Acceptance: judgment.Acceptance, Occurrence: judgment.Occurrence, Model: settings.Model, Sources: judgment.Sources, Digest: digest, RequestBytes: len(body)}
	if len(body) <= maxRecordedRequest {
		base.Request = body
	}
	w := writer{repo: repo, judgment: judgment, id: id, revision: revision, now: j.now}
	previousAttempts := latest.Attempt
	if occurrence := judgment.Occurrence; occurrence != nil {
		records, err := occurrenceRecords(repo, stream, DecisionKind(occurrence.Kind), occurrence.Key)
		if err != nil {
			return Decision{ID: id, Outcome: Fallback, Reason: ReasonUnrecorded, Detail: "judgment attempt history cannot be read"}
		}
		for _, r := range records {
			if r.record.Occurrence.Ask == occurrence.Ask {
				previousAttempts = max(previousAttempts, r.record.Attempt)
			}
		}
	}
	attempt := previousAttempts + 1
	record := context.WithoutCancel(ctx)
	finish := func(r Record) Decision {
		r.Attempt = attempt
		if err := w.write(record, r); err != nil {
			return Decision{ID: id, Outcome: Fallback, Reason: ReasonUnrecorded, Detail: "judgment result cannot be recorded"}
		}
		return r.decision(id, false)
	}
	if err := CheckAdmission(ctx); err != nil {
		var blocked *admission.Blocked
		if errors.As(err, &blocked) {
			return Decision{ID: id, Outcome: Fallback, Blocked: blocked}
		}
		return Decision{ID: id, Outcome: Fallback, Reason: ReasonCancelled, Detail: err.Error()}
	}
	if previousAttempts >= maxAttempts {
		attempt = previousAttempts
		r := base
		r.State, r.Reason, r.Detail = StateFallback, ReasonInterrupted, fmt.Sprintf("%d attempts were interrupted", previousAttempts)
		return finish(r)
	}
	if judgment.rejection != "" {
		r := base
		r.State, r.Reason, r.Detail = StateFallback, ReasonRejected, judgment.rejection
		return finish(r)
	}
	if judgment.MaxBytes > 0 && len(body) > judgment.MaxBytes {
		r := base
		r.State, r.Reason, r.Detail = StateFallback, ReasonRejected, fmt.Sprintf("request is %d bytes, above the limit of %d", len(body), judgment.MaxBytes)
		return finish(r)
	}
	switch status := j.core().Status(); {
	case status.Mode == ModeUnconfigured:
		r := base
		r.State, r.Reason, r.Detail = StateFallback, ReasonUnconfigured, status.Detail
		return finish(r)
	case status.CoolingUntil != nil:
		r := base
		r.State, r.Reason, r.Detail = StateFallback, ReasonCoolingDown, "provider is cooling down until "+status.CoolingUntil.UTC().Format(time.RFC3339)
		return finish(r)
	}
	started := base
	started.State, started.Attempt = StateStarted, attempt
	if err := w.write(ctx, started); err != nil {
		return Decision{ID: id, Outcome: Fallback, Reason: ReasonUnrecorded, Detail: "judgment start cannot be recorded"}
	}

	call, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	guard := &judgmentCall{cancel: cancel}
	call = context.WithValue(call, callKey{}, guard)
	asked := j.core().Evaluate(call, judgment.Request)
	var blocked *admission.Blocked
	if errors.As(context.Cause(call), &blocked) {
		r := base
		r.State, r.Attempt, r.Admission = StateDeferred, previousAttempts, &blocked.Assessment
		if guard.invoked {
			r.Attempt = attempt
		}
		if err := w.write(record, r); err != nil {
			return Decision{ID: id, Outcome: Fallback, Reason: ReasonUnrecorded, Detail: err.Error(), Blocked: blocked}
		}
		return Decision{ID: id, Outcome: Fallback, Blocked: blocked}
	}
	if asked.Reason == ReasonCancelled {
		return Decision{ID: id, Outcome: Fallback, Reason: ReasonCancelled, Detail: "turn ended during the judgment"}
	}
	r := base
	r.Requests, r.DurationMS = asked.Requests, asked.Duration.Milliseconds()
	if asked.Outcome != Accepted {
		r.State, r.Reason, r.Detail = StateFallback, asked.Reason, asked.Detail
		return finish(r)
	}
	resp := *asked.Response
	r.ResolvedModel, r.Answers, r.Usage = resp.Model, resp.Answers, &resp.Usage
	r.State = StateAccepted
	if judgment.Accept != nil {
		if reason := judgment.Accept(resp); reason != "" {
			r.State, r.Reason, r.Detail = StateFallback, ReasonDeclined, reason
		}
	}
	if err := w.cost(record, attempt, resp.Usage); err != nil {
		return Decision{ID: id, Outcome: Fallback, Reason: ReasonUnrecorded, Detail: "judgment cost cannot be recorded"}
	}
	return finish(r)
}

func (r Record) decision(id string, recovered bool) Decision {
	d := Decision{ID: id, Outcome: Fallback, Reason: r.Reason, Detail: r.Detail, Recovered: recovered}
	if r.State == StateAccepted {
		d.Outcome = Accepted
	}
	if r.ResolvedModel != "" {
		d.Response = &systemone.Response{Model: r.ResolvedModel, Answers: r.Answers}
		if r.Usage != nil {
			d.Response.Usage = *r.Usage
		}
	}
	return d
}

func load(repo *trace.Repository, stream config.WorkstreamID, id string) (Record, int, error) {
	docs, err := trace.DocumentsByID(repo, stream, id)
	if err != nil {
		return Record{}, 0, err
	}
	var latest trace.Document
	for _, d := range docs {
		if d.ID == id && d.Revision > latest.Revision {
			latest = d
		}
	}
	if latest.Revision == 0 {
		return Record{}, 0, nil
	}
	var r Record
	if latest.Path != Path(id) || json.Unmarshal([]byte(latest.Content), &r) != nil || (r.Attempt < 1 && r.State != StateDeferred) {
		return Record{}, 0, fmt.Errorf("judgment record %s is damaged", id)
	}
	return r, latest.Revision, nil
}

type writer struct {
	repo     *trace.Repository
	judgment Judgment
	id       string
	revision int
	now      func() time.Time
}

func (w *writer) header(schema, id string, revision int) trace.Header {
	s := w.judgment.Scope
	return trace.Header{Schema: schema, Version: trace.Version, ID: id, Revision: revision, Project: config.ProjectID(s.Project), Workstream: config.WorkstreamID(s.Workstream), Unit: s.Unit, At: w.now(), Actor: trace.Actor{Kind: "service", ID: Role}, Cause: w.judgment.Cause, Depth: w.judgment.Depth + 1}
}

func (w *writer) write(ctx context.Context, r Record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	doc := trace.Document{Header: w.header("osmia.trace.document", w.id, w.revision+1), Path: Path(w.id), Content: string(data)}
	if err := w.repo.RecordDocuments(ctx, []trace.Document{doc}); err != nil {
		return err
	}
	w.revision++
	return nil
}

func (w *writer) cost(ctx context.Context, attempt int, u systemone.Usage) error {
	scope := w.judgment.Scope
	scope.Role = Role
	usage := coreadapter.Usage{CostUSD: u.CostUSD, CostKnown: u.CostKnown}
	if !usage.CostKnown {
		usage.CostUSD = 0
	}
	id := trace.EventID(w.id, fmt.Sprintf("cost-%d", attempt))
	c := trace.Cost{Header: w.header("osmia.trace.cost", id, 1), Entry: coreadapter.LedgerEntry{Scope: scope, AttemptID: trace.EventID(w.id, fmt.Sprintf("attempt-%d", attempt)), At: w.now(), Usage: usage}}
	if err := w.repo.Append(ctx, c); err != nil && !errors.Is(err, trace.ErrConflict) {
		return err
	}
	return nil
}

// Mode is Jev's state as status reports it: unconfigured while its API key is
// not set, ready, or degraded while its latest request failed or it cools
// down.
type Mode = corejev.Mode

const (
	ModeUnconfigured = corejev.ModeUnconfigured
	ModeReady        = corejev.ModeReady
	ModeDegraded     = corejev.ModeDegraded
)

// Status reports Jev's mode, the configured model and the latest
// failure since the last success.
type Status = corejev.Status

// Status reports Jev under the current settings. Jev is also degraded while
// its latest transition request failed, however it failed (a request too
// large to send included), until a request is answered.
func (j *Judge) Status() Status {
	s := j.core().Status()
	if f := j.transitionDegraded(); f != nil && s.Mode == ModeReady {
		s.Mode, s.Reason, s.Detail = ModeDegraded, f.reason, f.detail
	}
	return s
}
