// Package state stores kitchen orders independently of factory traces.
// Native sessions, credentials and local process handles belong on the kitchen.
package state

import (
	"context"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/pulls"
)

// KitchenID identifies a kitchen, never a workstream worker.
type KitchenID string

// OrderID identifies an order, never a factory workstream.
type OrderID string

// ConversationID identifies a server conversation, not a native CLI session.
type ConversationID string

// OperationID is the durable identity of an owner operation.
type OperationID string

// EventID identifies one immutable event across reconnects.
type EventID string

// Kitchen is a machine's kitchen registration, separate from worker leases.
type Kitchen struct {
	ID        KitchenID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// ProjectSelection pins one registry selection. Slice order is significant.
type ProjectSelection struct {
	Project          config.ProjectID `json:"project"`
	Repository       string           `json:"repository"`
	SettingsRevision int              `json:"settings_revision"`
}

// RepositoryCreation pins kitchen-only repository creation intent.
type RepositoryCreation struct {
	Owner       string `json:"owner"`
	Name        string `json:"name"`
	Private     bool   `json:"private"`
	Description string `json:"description,omitempty"`
}

// DesignPin records origin without depending on a design session's lifetime.
type DesignPin struct {
	Project       config.ProjectID `json:"project"`
	Session       string           `json:"session"`
	BriefRevision int              `json:"brief_revision"`
}

// LinkReason explains an explicit new order's relationship to retained history.
type LinkReason string

const (
	// FollowUp links work after workspace removal.
	FollowUp LinkReason = "follow-up"
	// LostMachine links an explicit replacement after irrecoverable local loss.
	LostMachine LinkReason = "lost-machine"
)

// OrderLink preserves origin without claiming native or unpublished recovery.
type OrderLink struct {
	Order  OrderID    `json:"order"`
	Reason LinkReason `json:"reason"`
}

// Request is the immutable neutral brief and ordered project selection.
// It contains no design transcript, credentials or native session material.
type Request struct {
	Text          string              `json:"text"`
	Projects      []ProjectSelection  `json:"projects"`
	NewRepository *RepositoryCreation `json:"new_repository,omitempty"`
	Design        *DesignPin          `json:"design,omitempty"`
	Parent        *OrderLink          `json:"parent,omitempty"`
}

// Order owns its snapshot and initial conversation independently of intake.
type Order struct {
	ID           OrderID        `json:"id"`
	Operation    OperationID    `json:"operation"`
	Kitchen      KitchenID      `json:"kitchen"`
	Request      Request        `json:"request"`
	Conversation ConversationID `json:"conversation"`
	AcceptedAt   time.Time      `json:"accepted_at"`
}

// Conversation preserves originals when recovery offers a replacement.
// Its ID is safe server metadata; native CLI resume identifiers stay local.
type Conversation struct {
	ID        ConversationID `json:"id"`
	Order     OrderID        `json:"order"`
	Replaces  ConversationID `json:"replaces,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	Evidence  EventID        `json:"evidence,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// Author identifies the source of supplied conversation prose.
type Author string

const (
	// Owner authors explicit owner replies.
	Owner Author = "owner"
	// Chef authors narration actually supplied by the CLI.
	Chef Author = "chef"
)

// Message is conversation prose; an empty turn end is an Observation.
type Message struct {
	Conversation ConversationID `json:"conversation"`
	Author       Author         `json:"author"`
	Text         string         `json:"text"`
}

// Wake retains ordinary news or a request to continue, including during a turn.
type Wake struct {
	RetrySchedule string         `json:"retry_schedule,omitempty"`
	Conversation  ConversationID `json:"conversation"`
	Reason        string         `json:"reason"`
	Message       EventID        `json:"message,omitempty"`
}

// DeliveryStage distinguishes local persistence from CLI submission.
type DeliveryStage string

const (
	// ReceivedLocally proves the client durably recorded the envelope.
	ReceivedLocally DeliveryStage = "received-locally"
	// Submitted proves submission to the intended conversation.
	Submitted DeliveryStage = "submitted"
	// SubmissionUncertain records that acceptance could not be proven.
	SubmissionUncertain DeliveryStage = "submission-uncertain"
	// ResendAuthorized records an explicit owner choice without resolving the original submission.
	ResendAuthorized DeliveryStage = "resend-authorized"
	// ProvenNotSubmitted records evidence that no work was submitted.
	ProvenNotSubmitted DeliveryStage = "proven-not-submitted"
)

// ClientReceipt is evidence about one accepted message or wake.
// Conversation identifies the observed destination, including an owner-chosen replacement.
type ClientReceipt struct {
	Invocation   string         `json:"invocation,omitempty"`
	Event        EventID        `json:"event"`
	Conversation ConversationID `json:"conversation"`
	Stage        DeliveryStage  `json:"stage"`
	Evidence     string         `json:"evidence"`
}

// Provenance records an external source and the revision actually observed.
type Provenance struct {
	Source     string    `json:"source"`
	Revision   string    `json:"revision,omitempty"`
	Artifact   string    `json:"artifact,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
}

// Coverage describes how much of a cost observation is known.
type Coverage string

const (
	// Known is measured cost with the stated coverage.
	Known Coverage = "known"
	// Approximate is estimated cost.
	Approximate Coverage = "approximate"
	// Unavailable is missing cost evidence, never a zero-cost claim.
	Unavailable Coverage = "unavailable"
)

// Cost discloses the source, time and helper coverage of observed spend.
type Cost struct {
	USD      *float64   `json:"usd,omitempty"`
	Coverage Coverage   `json:"coverage"`
	Helpers  string     `json:"helpers"`
	Source   Provenance `json:"source"`
}

// StartingCommit records the actual starting commit of one independent clone.
type StartingCommit struct {
	Project    config.ProjectID `json:"project"`
	Repository string           `json:"repository"`
	Commit     string           `json:"commit"`
}

// PullRequestFact preserves observed identity and association provenance.
type PullRequestFact struct {
	Project       config.ProjectID       `json:"project"`
	Repository    string                 `json:"repository"`
	Number        int                    `json:"number"`
	Branch        string                 `json:"branch"`
	Head          string                 `json:"head"`
	State         string                 `json:"state"`
	Association   Provenance             `json:"association"`
	Confirmed     bool                   `json:"confirmed"`
	Detached      bool                   `json:"detached,omitempty"`
	Uncertainty   string                 `json:"uncertainty,omitempty"`
	ObservedAt    time.Time              `json:"observed_at"`
	Details       *pulls.PullObservation `json:"details,omitempty"`
	Authorization map[string]string      `json:"authorization,omitempty"`
}

// ObservationKind identifies an externally observed fact without a readiness verdict.
type ObservationKind string

const (
	// TurnStarted records an observed agent turn beginning.
	TurnStarted ObservationKind = "turn-started"
	// TurnEnded records every observed end, including empty and error turns.
	TurnEnded ObservationKind = "turn-ended"
	// ProviderLimited records usage-limit evidence for the retry controller.
	ProviderLimited ObservationKind = "provider-limited"
)

// ExecutionObservation contains externally supplied facts, not chef reports.
// Kind names the observation; fields carry available evidence only.
type ExecutionObservation struct {
	Invocation      string           `json:"invocation,omitempty"`
	Conversation    ConversationID   `json:"conversation,omitempty"`
	Kind            ObservationKind  `json:"kind"`
	Text            string           `json:"text,omitempty"`
	Error           string           `json:"error,omitempty"`
	Model           string           `json:"model,omitempty"`
	ProviderReset   *time.Time       `json:"provider_reset,omitempty"`
	Cost            *Cost            `json:"cost,omitempty"`
	StartingCommits []StartingCommit `json:"starting_commits,omitempty"`
	PullRequest     *PullRequestFact `json:"pull_request,omitempty"`
	Skills          *Provenance      `json:"skills,omitempty"`
	Source          Provenance       `json:"source"`
}

// Control records an owner's command or its observed receipt/confirmation.
// Admission and control controllers own the meaning and transitions of Kind.
type Control struct {
	Target         EventID        `json:"target,omitempty"`
	Conversation   ConversationID `json:"conversation,omitempty"`
	Invocation     string         `json:"invocation,omitempty"`
	Kind           string         `json:"kind"`
	Command        EventID        `json:"command,omitempty"`
	Stage          string         `json:"stage"`
	Reason         string         `json:"reason,omitempty"`
	ActiveSlots    *int           `json:"active_slots,omitempty"`
	OrderCapUSD    *float64       `json:"order_cap_usd,omitempty"`
	NextEligibleAt *time.Time     `json:"next_eligible_at,omitempty"`
	RetryEpisode   string         `json:"retry_episode,omitempty"`
	RetryCount     int            `json:"retry_count,omitempty"`
}

// Retention records eligibility, deferral or removal evidence without deleting
// server conversation. The retention controller owns policy and cleanup.
type Retention struct {
	Inspection            string     `json:"inspection,omitempty"`
	Target                EventID    `json:"target,omitempty"`
	Kind                  string     `json:"kind"`
	Reason                string     `json:"reason,omitempty"`
	EligibleAt            *time.Time `json:"eligible_at,omitempty"`
	FinalTurn             EventID    `json:"final_turn,omitempty"`
	UnpublishedPermission EventID    `json:"unpublished_permission,omitempty"`
	LocalState            string     `json:"local_state,omitempty"`
}

// Event has exactly one payload. IDs and producer timestamps survive retries.
type Event struct {
	ID          EventID               `json:"id"`
	At          time.Time             `json:"at"`
	Message     *Message              `json:"message,omitempty"`
	Wake        *Wake                 `json:"wake,omitempty"`
	Receipt     *ClientReceipt        `json:"receipt,omitempty"`
	Observation *ExecutionObservation `json:"observation,omitempty"`
	Control     *Control              `json:"control,omitempty"`
	Retention   *Retention            `json:"retention,omitempty"`
}

// Entry is one event in server acceptance order, independent of producer time.
// Sequence is monotonic within an order and can be used as an upload cursor.
type Entry struct {
	Order      OrderID   `json:"order"`
	Sequence   int64     `json:"sequence"`
	AcceptedAt time.Time `json:"accepted_at"`
	Event      Event     `json:"event"`
}

// OrderView keeps Conversation separate from Activity and delivery evidence.
// Acceptance is Entry.AcceptedAt; receipts never imply the model read a reply.
type OrderView struct {
	Comparison    string         `json:"comparison,omitempty"`
	Order         Order          `json:"order"`
	Conversations []Conversation `json:"conversations"`
	Conversation  []Entry        `json:"conversation"`
	Activity      []Entry        `json:"activity"`
	Delivery      []Entry        `json:"delivery"`
	Controls      []Entry        `json:"controls"`
	Retention     []Entry        `json:"retention"`
	Through       int64          `json:"through"`
}

// EventRecorder accepts durable client receipts and externally observed events.
type EventRecorder interface {
	Append(context.Context, OrderID, Event) (Entry, error)
}

// OwnerReader supplies retained owner history without exposing storage or native sessions.
type OwnerReader interface {
	View(context.Context, OrderID) (OrderView, error)
	Orders(context.Context, KitchenID) ([]Order, error)
}
