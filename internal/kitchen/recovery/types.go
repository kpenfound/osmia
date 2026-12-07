// Package recovery connects durable delivery to CLI certainty and explicit owner recovery choices.
package recovery

import (
	"errors"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// ErrHeld preserves retained work until recovery evidence or an owner decision is available.
var ErrHeld = errors.New("kitchen recovery holds new work")

// ErrLocalUnavailable reports a missing retained directory without claiming it can be reconstructed.
var ErrLocalUnavailable = errors.New("retained local state unavailable")

// ErrValidation identifies an invalid owner recovery request.
var ErrValidation = errors.New("invalid kitchen recovery request")

// Input accepts one ordinary owner reply or wake under a durable retry identity.
type Input struct {
	Operation    string               `json:"operation"`
	Conversation state.ConversationID `json:"conversation"`
	Text         string               `json:"text"`
	Kind         string               `json:"kind" enum:"message,wake"`
}

// Choice is an explicit decision about an uncertain delivery or a safe replacement offer.
type Choice struct {
	Operation string        `json:"operation"`
	Action    string        `json:"action" enum:"resend,replace"`
	Target    state.EventID `json:"target"`
}

// Result retains the accepted input or owner choice and any labelled replacement.
type Result struct {
	Entry        state.Entry         `json:"entry"`
	Conversation *state.Conversation `json:"conversation,omitempty"`
}

// Delivery preserves the accepted conversation and the observed destination with separate timestamps.
type Delivery struct {
	Event                   state.EventID        `json:"event"`
	Conversation            state.ConversationID `json:"conversation"`
	DestinationConversation state.ConversationID `json:"destination_conversation,omitempty"`
	AcceptedAt              time.Time            `json:"accepted_at"`
	ReceivedAt              *time.Time           `json:"received_at,omitempty"`
	SubmittedAt             *time.Time           `json:"submitted_at,omitempty"`
	UncertainAt             *time.Time           `json:"uncertain_at,omitempty"`
	Stage                   string               `json:"stage"`
	Evidence                string               `json:"evidence,omitempty"`
}

// Status preserves uncertainty and replacement provenance without exposing native session files.
type Status struct {
	Deliveries        []Delivery    `json:"deliveries"`
	ReplacementOffers []state.Entry `json:"replacement_offers"`
	LocalState        string        `json:"local_state"`
	Notice            string        `json:"notice"`
}

const unavailable = "native-resume-unavailable"
const resend = "delivery-resend"
const replacement = "conversation-replacement"
