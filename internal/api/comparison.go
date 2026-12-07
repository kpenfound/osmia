package api

import (
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// ComparisonAttempt reports independent start progress and recorded evidence.
type ComparisonAttempt struct {
	State    string               `json:"state"`
	Error    string               `json:"error,omitempty"`
	Evidence []ComparisonEvidence `json:"evidence"`
}

// ComparisonEvidence retains a value's source and observation time.
// Empty values mean unavailable; they never imply zero time, cost or changes.
type ComparisonEvidence struct {
	Field  string     `json:"field"`
	Value  string     `json:"value"`
	Source string     `json:"source"`
	At     *time.Time `json:"at,omitempty"`
}

// ComparisonResponse exposes a shared pin, independent attempts and owner choice.
type ComparisonResponse struct {
	ID                    string                   `json:"id"`
	Design                state.DesignPin          `json:"design"`
	Request               state.Request            `json:"request"`
	PinnedAt              time.Time                `json:"pinned_at"`
	Kitchen               state.KitchenID          `json:"kitchen"`
	Order                 state.OrderID            `json:"order"`
	Workstream            config.WorkstreamID      `json:"workstream"`
	WorkgroupAttempt      ComparisonAttempt        `json:"workgroup_attempt"`
	KitchenAttempt        ComparisonAttempt        `json:"kitchen_attempt"`
	Decision              state.ComparisonDecision `json:"decision"`
	WorkgroupConversation []ConversationEntry      `json:"workgroup_conversation"`
	KitchenConversation   []state.Entry            `json:"kitchen_conversation"`
	Limitations           string                   `json:"limitations"`
}

// ComparisonDecisionRequest pins the decision revision the owner read.
// Synthesis names explicit instructions for the selected target attempt.
type ComparisonDecisionRequest struct {
	Operation  state.OperationID `json:"operation"`
	Revision   int               `json:"revision"`
	Preference string            `json:"preference"`
	Reason     string            `json:"reason"`
	Synthesis  string            `json:"synthesis"`
	Target     string            `json:"target"`
}

// ComparisonSummary makes interrupted attempts discoverable independently of design sessions.
type ComparisonSummary struct {
	ID         string              `json:"id"`
	Design     state.DesignPin     `json:"design"`
	Text       string              `json:"text"`
	PinnedAt   time.Time           `json:"pinned_at"`
	Workstream config.WorkstreamID `json:"workstream"`
	Order      state.OrderID       `json:"order"`
}

// ComparisonsResponse lists retained comparisons without workgroup transcripts.
type ComparisonsResponse struct {
	Comparisons []ComparisonSummary `json:"comparisons"`
}

// ComparisonSynthesisRequest explicitly sends the recorded instructions of one decision revision.
type ComparisonSynthesisRequest struct {
	Revision int `json:"revision"`
}
