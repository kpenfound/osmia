// Package runtime provides local kitchen execution without factory prompts or tools.
package runtime

import (
	"context"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

// Acceptance describes evidence of CLI submission, independently of a method error.
type Acceptance string

const (
	// Unknown requires reconciliation and never permits automatic replay.
	Unknown Acceptance = "unknown"
	// NotStarted proves this invocation accepted no work, even if an OS process was created.
	NotStarted Acceptance = "not-started"
	// Accepted proves submission to the intended conversation.
	Accepted Acceptance = "accepted"
)

// Phase records observed execution independently from connectivity.
type Phase string

const (
	// Prepared has a directory and lead identity but no accepted work.
	Prepared Phase = "prepared"
	// Running records an externally observed running process or agent turn.
	Running Phase = "running"
	// Quiet records a supplied turn end, including an empty or error turn.
	Quiet Phase = "quiet"
	// Uncertain requires local recovery before further work.
	Uncertain Phase = "uncertain"
)

// Repository is neutral execution context without registry or orchestration identities.
type Repository struct {
	Directory      string
	Repository     string
	StartingCommit string
	Branch         string
}

// Launch contains only ordinary local task, repository, notes and session context.
// Backend implementations use Environment.BackendCommand for leads and its PATH for helpers.
type Launch struct {
	Task          string
	Directory     string
	Repositories  []Repository
	NotesIndex    string
	SessionName   string
	NativeSession string
	Environment   *home.Environment
}

// Submission distinguishes native resume unavailability from arbitrary failure.
// ResumeUnavailable is meaningful only with proven NotStarted evidence.
type Submission struct {
	Acceptance        Acceptance
	Evidence          string
	NativeSession     string
	Process           *Process
	ResumeUnavailable bool
}

// StopRequest asks an adapter to interrupt identified work while retaining native state.
type StopRequest struct {
	SessionName   string
	NativeSession string
	Processes     []Process
}

// StopResult distinguishes a request from external confirmation.
type StopResult struct {
	Stage    string
	Evidence string
}

// Backend owns installed-CLI semantics; method errors alone never prove no start.
// Start and Resume return on submission evidence, not after the entire turn.
// Stop must preserve resumability and must not kill by executable, port or PID alone.
type Backend interface {
	Name() string
	Start(context.Context, Launch, Observer) (Submission, error)
	Resume(context.Context, Launch, Observer) (Submission, error)
	Stop(context.Context, StopRequest) (StopResult, error)
}

// Observation is supplied by external process or CLI evidence.
// ID is stable within an invocation so transcript rereads do not duplicate events.
// NativeSession and Process remain local; Text must be narration actually supplied.
type Observation struct {
	ID            string
	At            time.Time
	Kind          state.ObservationKind
	Text          string
	Error         string
	NativeSession string
	Process       *Process
	Cost          *state.Cost
	ProviderReset *time.Time
	Model         string
}

// Observer persists an observation before an adapter acknowledges consuming it.
type Observer func(Observation) error

const (
	// ProcessStarted records an observed operating-system process.
	ProcessStarted state.ObservationKind = "process-started"
	// ProcessExited records an OS exit without inferring an agent turn end.
	ProcessExited state.ObservationKind = "process-exited"
	// ExecutionUncertain preserves an unresolved execution outcome.
	ExecutionUncertain state.ObservationKind = "execution-uncertain"
	// Narration contains prose supplied by the CLI.
	Narration state.ObservationKind = "narration"
	// Spend records cost with its source, timestamp and helper coverage.
	Spend state.ObservationKind = "cost"
)

// Attempt is persisted before invoking an external backend.
type Attempt struct {
	Input        string
	Conversation state.ConversationID
	ID           string
	Mode         string
	At           time.Time
	Submission   Submission
}

// Event retains local evidence and a stable upload identity.
type Event struct {
	Attempt     string
	Observation Observation
	Upload      state.Event
}

// Stop retains a pending control and its target invocation across client restarts.
type Stop struct {
	Attempt   string
	Attempted bool
	ID        string
	At        time.Time
	Result    StopResult
}

// Record preserves one lead, directory, native session, observations and stop requests.
type Record struct {
	RemovalStarted       bool
	Removed              bool
	Admission            string
	UnsubmittedAdmission *Attempt
	Resends              []ResendAuthorization
	Originals            []Original
	ReplacementEvidence  state.EventID
	Order                state.OrderID
	Conversation         state.ConversationID
	Backend              string
	Workspace            workspace.Record
	Task                 string
	NotesIndex           string
	NativeSession        string
	Begun                bool
	Phase                Phase
	Attempt              Attempt
	History              []Attempt
	Events               []Event
	Processes            []Process
	Stops                []Stop
	Skills               *skills.Attempt
}

// Original preserves native conversation and transcript provenance for a labelled replacement.
type Original struct {
	Conversation         state.ConversationID
	NativeSession        string
	Task                 string
	Attempt              string
	Evidence             state.EventID
	PendingInputIncluded bool
}

// ResendAuthorization links an explicit owner choice to retained unknown submission history.
type ResendAuthorization struct {
	Attempt string
	Choice  state.EventID
}
