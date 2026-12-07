package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

func (s *Service) comparisonHTTP(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == Prefix+"/comparisons" && r.Method == http.MethodGet {
		pins, err := s.kitchenStore.Comparisons(r.Context())
		if err != nil {
			answerWith(w, 200)(nil, kitchenControlError(err))
			return true
		}
		out := api.ComparisonsResponse{Comparisons: []api.ComparisonSummary{}}
		for _, pin := range pins {
			text := []rune(pin.Request.Text)
			if len(text) > 256 {
				text = append(text[:256], '…')
			}
			out.Comparisons = append(out.Comparisons, api.ComparisonSummary{ID: pin.ID, Design: pin.Design, Text: string(text), PinnedAt: pin.PinnedAt, Workstream: pin.Workstream, Order: pin.Order})
		}
		respond(w, 200, out)
		return true
	}
	design, start := strings.CutSuffix(r.URL.Path, "/both")
	design, startPrefix := strings.CutPrefix(design, Prefix+"/design/")
	start = start && startPrefix && r.Method == http.MethodPost && design != "" && !strings.Contains(design, "/")
	path, comparison := strings.CutPrefix(r.URL.Path, Prefix+"/comparisons/")
	id, action, _ := strings.Cut(path, "/")
	if !start && (!comparison || id == "" || strings.Contains(action, "/")) {
		return false
	}
	if !start && !(r.Method == http.MethodGet && action == "" || r.Method == http.MethodPost && (action == "retry" || action == "decision" || action == "synthesis")) {
		return false
	}
	store := s.kitchenStore
	var pin state.Comparison
	var err error
	var refusal *APIError
	if start {
		var req api.DesignKitchenRequest
		if !decode(w, r, &req) {
			return true
		}
		pin, refusal = s.intake().StartBoth(r.Context(), store, design, req)
		if refusal != nil {
			failWith(w, refusal)
			return true
		}
	} else {
		pin, err = store.Comparison(r.Context(), id)
		if err != nil {
			answerWith(w, 200)(nil, kitchenControlError(err))
			return true
		}
	}
	var workgroupError, kitchenFailure string
	if start || action == "retry" {
		workgroupError, kitchenFailure = s.intake().ResumeBoth(r.Context(), store, pin)
	}
	if action == "synthesis" {
		var req api.ComparisonSynthesisRequest
		if !decode(w, r, &req) {
			return true
		}
		if refusal := s.sendComparisonSynthesis(r.Context(), pin, req); refusal != nil {
			failWith(w, refusal)
			return true
		}
	}
	if action == "decision" {
		var req api.ComparisonDecisionRequest
		if !decode(w, r, &req) {
			return true
		}
		if err := intake.ValidateComparisonDecision(req); err != nil {
			failWith(w, &APIError{Code: Validation, Message: err.Error()})
			return true
		}
		_, err = store.DecideComparison(r.Context(), pin.ID, state.ComparisonDecision{Operation: req.Operation, Revision: req.Revision,
			Preference: req.Preference, Reason: req.Reason, Synthesis: req.Synthesis, Target: req.Target, At: s.now()})
		if err != nil {
			if errors.Is(err, state.ErrConflict) {
				failWith(w, &APIError{Code: Conflict, Message: "The owner decision changed or this retry identity has another choice. Refresh and review the recorded decision before saving again."})
				return true
			}
			answerWith(w, 200)(nil, kitchenControlError(err))
			return true
		}
	}
	out, err := s.comparisonView(r.Context(), pin)
	if err != nil {
		answerWith(w, 200)(nil, kitchenControlError(err))
		return true
	}
	if workgroupError != "" {
		out.WorkgroupAttempt.Error = workgroupError
	}
	if kitchenFailure != "" {
		out.KitchenAttempt.Error = kitchenFailure
	}
	respond(w, 200, out)
	return true
}

func (s *Service) comparisonView(ctx context.Context, pin state.Comparison) (api.ComparisonResponse, error) {
	out := api.ComparisonResponse{ID: pin.ID, Design: pin.Design, Request: pin.Request, PinnedAt: pin.PinnedAt, Kitchen: pin.Kitchen, Order: pin.Order, Workstream: pin.Workstream,
		Limitations: "Starting commits may differ. Published attempts can see each other; isolation is not promised. Only observed cross-references are listed. Missing evidence is unavailable. Replies remain separate. Preference and synthesis record owner intent; PR merge and closure remain explicit owner actions."}
	var err error
	out.Decision, err = s.kitchenStore.ComparisonDecision(ctx, pin.ID)
	if err != nil {
		return out, err
	}
	out.WorkgroupAttempt = s.comparedWorkgroupEvidence(pin)
	if conversation, refusal := s.conversationList(string(pin.Workstream)); refusal == nil {
		out.WorkgroupConversation = conversation.Entries
	}
	view, err := s.kitchenStore.View(ctx, pin.Order)
	if errors.Is(err, state.ErrNotFound) {
		out.KitchenAttempt = emptyComparisonAttempt("pending")
	} else if err != nil {
		return out, err
	} else {
		out.KitchenAttempt = kitchenComparisonEvidence(view)
		out.KitchenConversation = view.Conversation
		connections, err := s.kitchenTransport.Connections(ctx)
		if err != nil {
			return out, err
		}
		connection := "Offline; activity unknown; accepted work waits for contact and admission"
		var contact *time.Time
		for _, c := range connections {
			if c.Kitchen == pin.Kitchen {
				connection = "Connected; execution still requires current admission"
				if c.Stale {
					connection = "Offline; current activity unknown"
				}
				at := c.LastContact
				contact = &at
			}
		}
		at := s.now()
		if contact != nil {
			at = *contact
		}
		comparisonFact(&out.KitchenAttempt, "Connection", connection, "kitchen connection registry", at)
		comparisonCrossReferences(&out, view)
	}
	return out, nil
}

// StartBoth submits one pinned design to two independently recoverable attempts.
func (c *Client) StartBoth(ctx context.Context, design string, req api.DesignKitchenRequest) (api.ComparisonResponse, error) {
	var out api.ComparisonResponse
	err := c.Do(ctx, http.MethodPost, Prefix+"/design/"+design+"/both", req, &out)
	return out, err
}

// Comparison reads evidence and explicit owner intent without performing side effects.
func (c *Client) Comparison(ctx context.Context, id string) (api.ComparisonResponse, error) {
	var out api.ComparisonResponse
	err := c.Do(ctx, http.MethodGet, Prefix+"/comparisons/"+id, nil, &out)
	return out, err
}

// Comparisons lists durable attempts, including interrupted starts after design deletion.
func (c *Client) Comparisons(ctx context.Context) (api.ComparisonsResponse, error) {
	var out api.ComparisonsResponse
	err := c.Do(ctx, http.MethodGet, Prefix+"/comparisons", nil, &out)
	return out, err
}

// SendComparisonSynthesis explicitly accepts the saved instructions in the chosen conversation once.
func (c *Client) SendComparisonSynthesis(ctx context.Context, id string, req api.ComparisonSynthesisRequest) (api.ComparisonResponse, error) {
	var out api.ComparisonResponse
	err := c.Do(ctx, http.MethodPost, Prefix+"/comparisons/"+id+"/synthesis", req, &out)
	return out, err
}

// RetryComparison recovers independent starts using the retained shared pin.
func (c *Client) RetryComparison(ctx context.Context, id string) (api.ComparisonResponse, error) {
	var out api.ComparisonResponse
	err := c.Do(ctx, http.MethodPost, Prefix+"/comparisons/"+id+"/retry", nil, &out)
	return out, err
}

// DecideComparison records an explicit preference and reason or synthesis request.
func (c *Client) DecideComparison(ctx context.Context, id string, req api.ComparisonDecisionRequest) (api.ComparisonResponse, error) {
	var out api.ComparisonResponse
	err := c.Do(ctx, http.MethodPost, Prefix+"/comparisons/"+id+"/decision", req, &out)
	return out, err
}
