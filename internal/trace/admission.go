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
	Reference  admission.Reference  `json:"reference"`
	Task       admission.Task       `json:"task"`
	Request    TurnRequest          `json:"request"`
	Assessment admission.Assessment `json:"assessment"`
	ObservedAt time.Time            `json:"observed_at"`
}

// ReserveTaskDelivery atomically reserves one logical delivery in its owning trace.
// Concurrent observers return the first reservation, including its fixed request.
// The caller must obtain a fresh service assessment before enqueueing that request.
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
	old, err := scoped.TaskDelivery(ref)
	if err == nil {
		return old, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return TaskDelivery{}, err
	}
	req.Task = ref
	req.TurnID = ref.Delivery
	req.ID = EventID(ref.Delivery, "request")
	if err := validate(req); err != nil {
		return TaskDelivery{}, err
	}
	delivery := TaskDelivery{Reference: ref, Task: task, Request: req, Assessment: observed.ForTask(task, req.At), ObservedAt: req.At}
	data, err := json.Marshal(delivery)
	if err != nil {
		return TaskDelivery{}, err
	}
	h := req.Header
	h.Project = scoped.project
	h.Schema, h.ID, h.Actor = "osmia.trace.document", ref.Delivery, Actor{Kind: "service", ID: "admission"}
	doc := Document{Header: h, Path: "admissions/" + ref.Delivery + ".json", Content: string(data)}
	change, err := scoped.documentFiles(ctx, []Document{doc})
	if err != nil {
		return TaskDelivery{}, err
	}
	if err := scoped.publish(ctx, change); err != nil {
		return TaskDelivery{}, err
	}
	return delivery, nil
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
