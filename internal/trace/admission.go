package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
)

// TaskDelivery retains the reason and exact accepted request for crash recovery.
// Attempts belong to the turn and never alter the delivery identity.
type TaskDelivery struct {
	Reference     admission.Reference  `json:"reference"`
	Task          admission.Task       `json:"task"`
	Request       TurnRequest          `json:"request"`
	Assessment    admission.Assessment `json:"assessment"`
	ObservedAt    time.Time            `json:"observed_at"`
	PinnedIDs     bool                 `json:"pinned_ids,omitempty"`
	Continuations []TurnRequest        `json:"continuations,omitempty"`
}

// ReserveTaskDelivery atomically reserves one logical delivery in its owning trace.
// Producer IDs are retained; absent IDs are generated from the task identity.
// A request carrying Task reserves a continuation of that delivery. Request is
// always the original request; Continuations retain distinct causal requests.
// The caller must refresh family authority before enqueue and every new start.
func (r *Repository) ReserveTaskDelivery(ctx context.Context, task admission.Task, observed admission.Assessment, req TurnRequest) (TaskDelivery, error) {
	if err := task.Validate(); err != nil {
		return TaskDelivery{}, err
	}
	if err := observed.ForTask(task, req.At).Check(req.At); err != nil {
		return TaskDelivery{}, err
	}
	if req.AgentID == Manager {
		host, err := r.ManagerHost(req.Workstream)
		if err != nil {
			return TaskDelivery{}, err
		}
		req.Workstream = host
	}
	scoped, err := r.scoped(req.Workstream)
	if err != nil {
		return TaskDelivery{}, err
	}
	scoped.mu.Lock()
	defer scoped.mu.Unlock()
	ref := admission.Reference{Project: string(scoped.project), Workstream: string(req.Workstream), Delivery: task.Identity()}
	if req.Task != (admission.Reference{}) && req.Task != ref {
		return TaskDelivery{}, ErrConflict
	}
	old, err := scoped.TaskDelivery(ref)
	if err == nil {
		return scoped.reserveTaskRequest(ctx, old, req)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return TaskDelivery{}, err
	}
	if req.Task != (admission.Reference{}) {
		return TaskDelivery{}, ErrConflict
	}
	pinned := req.ID != "" || req.TurnID != ""
	req.Task = ref
	if req.TurnID == "" {
		req.TurnID = ref.Delivery
	}
	if req.ID == "" {
		req.ID = EventID(req.TurnID, "request")
	}
	if err := validate(req); err != nil {
		return TaskDelivery{}, err
	}
	if err := scoped.checkTaskBinding(req); err != nil {
		return TaskDelivery{}, err
	}
	delivery := TaskDelivery{Reference: ref, Task: task, Request: req, PinnedIDs: pinned, Assessment: observed.ForTask(task, req.At), ObservedAt: req.At}
	return delivery, scoped.writeTaskDelivery(ctx, delivery, req.At)
}

func (r *Repository) reserveTaskRequest(ctx context.Context, delivery TaskDelivery, req TurnRequest) (TaskDelivery, error) {
	if delivery.Request.AgentID != req.AgentID || delivery.Request.ThreadID != req.ThreadID || delivery.Request.Unit != req.Unit {
		return TaskDelivery{}, ErrConflict
	}
	if req.Task == (admission.Reference{}) {
		if delivery.PinnedIDs && (req.ID != "" && req.ID != delivery.Request.ID || req.TurnID != "" && req.TurnID != delivery.Request.TurnID || req.Cause != delivery.Request.Cause || req.Depth != delivery.Request.Depth || req.ParentTurn != "" && delivery.Request.ParentTurn != "" && req.ParentTurn != delivery.Request.ParentTurn) {
			return TaskDelivery{}, ErrConflict
		}
		return delivery, nil
	}
	for _, accepted := range delivery.Requests() {
		if accepted.TurnID == req.TurnID || accepted.ID == req.ID {
			if accepted.ID != req.ID || accepted.TurnID != req.TurnID || accepted.Cause != req.Cause || accepted.Depth != req.Depth || accepted.ParentTurn != "" && req.ParentTurn != "" && accepted.ParentTurn != req.ParentTurn {
				return TaskDelivery{}, ErrConflict
			}
			return delivery, nil
		}
	}
	if err := validate(req); err != nil {
		return TaskDelivery{}, err
	}
	log, view, err := r.loadWorkflow(req.Workstream)
	if err != nil {
		return TaskDelivery{}, err
	}
	th := log.Threads[req.AgentID]
	records, _, err := r.scan()
	if err != nil {
		return TaskDelivery{}, err
	}
	origin, continued, err := taskOrigin(th, questions(records, view, req.Workstream), req)
	if err != nil || !continued || origin.Task != delivery.Reference {
		return TaskDelivery{}, ErrConflict
	}
	for _, accepted := range delivery.Continuations {
		if accepted.Cause == req.Cause {
			return TaskDelivery{}, ErrConflict
		}
	}
	if err := r.checkTaskBinding(req); err != nil {
		return TaskDelivery{}, err
	}
	delivery.Continuations = append(delivery.Continuations, req)
	if err := r.writeTaskDelivery(ctx, delivery, req.At); err != nil {
		return TaskDelivery{}, err
	}
	return delivery, nil
}

// Requests returns the original request followed by its reserved continuations.
func (d TaskDelivery) Requests() []TurnRequest {
	return append([]TurnRequest{d.Request}, d.Continuations...)
}

func (r *Repository) checkTaskBinding(req TurnRequest) error {
	deliveries, err := r.TaskDeliveries(req.Workstream)
	if err != nil {
		return err
	}
	for _, delivery := range deliveries {
		for _, accepted := range delivery.Requests() {
			if accepted.ID == req.ID || accepted.AgentID == req.AgentID && accepted.TurnID == req.TurnID {
				return ErrConflict
			}
		}
	}
	log, _, err := r.loadWorkflow(req.Workstream)
	if err != nil {
		return err
	}
	for _, q := range log.Threads[req.AgentID].Turns {
		if q.Request.ID == req.ID || q.Request.TurnID == req.TurnID {
			return ErrConflict
		}
	}
	return nil
}

func (r *Repository) writeTaskDelivery(ctx context.Context, delivery TaskDelivery, at time.Time) error {
	data, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	h := delivery.Request.Header
	h.Project = r.project
	h.Schema, h.ID, h.Actor = "osmia.trace.document", delivery.Reference.Delivery, Actor{Kind: "service", ID: "admission"}
	h.At, h.Revision = at, 1
	path := "admissions/" + h.ID + ".json"
	old, err := r.latestDocumentByID(h.Workstream, h.ID, path)
	if err == nil {
		if at.Before(old.At) {
			return ErrConflict
		}
		h.Revision = old.Revision + 1
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	change, err := r.documentFiles(ctx, []Document{{Header: h, Path: path, Content: string(data)}})
	if err != nil {
		return err
	}
	return r.publish(ctx, change)
}

// TaskDelivery reads a logical delivery without deriving authority from its prompt.
func (r *Repository) TaskDelivery(ref admission.Reference) (TaskDelivery, error) {
	if ref.Project != string(r.Project()) || !key(ref.Delivery) {
		return TaskDelivery{}, fmt.Errorf("task reference does not belong to this trace")
	}
	doc, err := r.latestDocumentByID(config.WorkstreamID(ref.Workstream), ref.Delivery, "admissions/"+ref.Delivery+".json")
	if err != nil {
		return TaskDelivery{}, err
	}
	var delivery TaskDelivery
	if err := json.Unmarshal([]byte(doc.Content), &delivery); err != nil {
		return delivery, err
	}
	if delivery.Reference != ref || delivery.Task.Identity() != ref.Delivery || delivery.Request.Task != ref || string(delivery.Request.Workstream) != ref.Workstream {
		return TaskDelivery{}, fmt.Errorf("invalid task delivery identity")
	}
	for _, req := range delivery.Requests() {
		if req.Task != ref || req.AgentID != delivery.Request.AgentID || req.ThreadID != delivery.Request.ThreadID || req.Unit != delivery.Request.Unit || req.Workstream != delivery.Request.Workstream {
			return TaskDelivery{}, fmt.Errorf("invalid delivery request binding")
		}
		if err := validate(req); err != nil {
			return TaskDelivery{}, err
		}
	}
	return delivery, delivery.Task.Validate()
}

// TaskDeliveries lists reserved deliveries for deterministic enqueue recovery.
func (r *Repository) TaskDeliveries(stream config.WorkstreamID) ([]TaskDelivery, error) {
	docs, err := Read[Document](r, stream)
	if err != nil {
		return nil, err
	}
	var deliveries []TaskDelivery
	seen := map[string]bool{}
	for _, doc := range docs {
		if doc.Path != "admissions/"+doc.ID+".json" {
			continue
		}
		if seen[doc.ID] {
			continue
		}
		seen[doc.ID] = true
		ref := admission.Reference{Project: string(r.Project()), Workstream: string(stream), Delivery: doc.ID}
		delivery, err := r.TaskDelivery(ref)
		if err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, nil
}

// RecordTaskObservation retains lifecycle, diagnostics and observation scheduling
// in the delivery's owning trace. Obsolete delivery identities remain suppressed.
func (r *Repository) RecordTaskObservation(ctx context.Context, ref admission.Reference, observed admission.Assessment, at time.Time) error {
	r, err := r.scoped(config.WorkstreamID(ref.Workstream))
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delivery, err := r.TaskDelivery(ref)
	if err != nil {
		return err
	}
	if delivery.Assessment.Disposition == admission.Obsolete {
		if observed.Disposition != admission.Obsolete {
			return &admission.Blocked{Assessment: delivery.Assessment}
		}
		return nil
	}
	observed = observed.ForTask(delivery.Task, at)
	if equalJSON(delivery.Assessment, observed) {
		return nil
	}
	doc, err := r.latestDocumentByID(config.WorkstreamID(ref.Workstream), ref.Delivery, "admissions/"+ref.Delivery+".json")
	if err != nil {
		return err
	}
	if at.Before(doc.At) {
		return ErrConflict
	}
	delivery.Assessment, delivery.ObservedAt = observed, at
	data, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	doc.Content, doc.Revision, doc.At = string(data), doc.Revision+1, at
	change, err := r.documentFiles(ctx, []Document{doc})
	if err != nil {
		return err
	}
	return r.publish(ctx, change)
}

// SettleTurnAdmission suppresses obsolete work or defers an observation.
// An empty token selects only unclaimed work; a token selects only the caller's
// current claim. Captured results and ambiguous model attempts must reconcile first.
func (r *Repository) SettleTurnAdmission(ctx context.Context, stream config.WorkstreamID, agent, turn, token string, observed admission.Assessment, at time.Time) (QueuedTurn, error) {
	return r.settleTurnAdmission(ctx, stream, agent, turn, token, observed, at, false)
}

// SettleUnstartedTurnAdmission atomically records the final-start refusal and
// releases its current claim. The caller must have returned from transport with
// proof that no session started and no effects were captured.
func (r *Repository) SettleUnstartedTurnAdmission(ctx context.Context, stream config.WorkstreamID, agent, turn, token string, observed admission.Assessment, at time.Time) (QueuedTurn, error) {
	if token == "" {
		return QueuedTurn{}, ErrClaim
	}
	return r.settleTurnAdmission(ctx, stream, agent, turn, token, observed, at, true)
}

func (r *Repository) settleTurnAdmission(ctx context.Context, stream config.WorkstreamID, agent, turn, token string, observed admission.Assessment, at time.Time, unstarted bool) (QueuedTurn, error) {
	r, err := r.scoped(stream)
	if err != nil {
		return QueuedTurn{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	observed = observed.Normalize(at)
	if observed.Disposition == admission.Actionable || at.IsZero() {
		return QueuedTurn{}, fmt.Errorf("non-actionable observation and timestamp required")
	}
	log, _, err := r.loadWorkflow(stream)
	if err != nil {
		return QueuedTurn{}, err
	}
	t := log.Threads[agent]
	for i, q := range t.Turns {
		if q.Request.TurnID != turn {
			continue
		}
		if !q.CompletedAt.IsZero() {
			return q, nil
		}
		if q.Response != nil {
			return q, ErrClaim
		}
		if token == "" {
			if q.Claim != nil && q.Admission == nil {
				return q, ErrClaim
			}
		} else if q.Claim == nil || q.Claim.Token != token || q.Claim.ServiceSession != r.session || t.Active != turn {
			return q, ErrClaim
		}
		if n := len(q.Attempts); n > 0 && q.Attempts[n-1].Result == nil && q.Attempts[n-1].Admission == nil {
			if !unstarted {
				return q, ErrClaim
			}
			q.Attempts[n-1].Admission = &admission.Settlement{Assessment: observed, At: at}
		}
		if at.Before(q.Request.At) {
			return q, fmt.Errorf("admission settlement precedes request")
		}
		q.Admission = &admission.Settlement{Assessment: observed, At: at}
		q.HistoryOrder = t.nextHistoryOrder()
		if observed.Disposition == admission.Obsolete {
			q.CompletedAt = at
		}
		t.Turns[i] = q
		if t.Active == turn {
			t.Active = ""
		}
		t.Status = threadStatus(t)
		log.Threads[agent] = t
		return q, r.saveThread(ctx, stream, log)
	}
	return QueuedTurn{}, os.ErrNotExist
}

func threadStatus(t Thread) string {
	status := "idle"
	for _, q := range t.orderedTurns() {
		if q.Request.TurnID == t.Active && t.Active != "" {
			return q.Status()
		}
		if q.Claim != nil || q.Admission != nil {
			status = q.Status()
		}
	}
	return status
}
