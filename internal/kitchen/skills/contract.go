// Package skills consumes approved external kitchen skills artifacts.
package skills

import (
	"context"
	"encoding/json"
)

// Protocol identifies Osmia's consumer engineering contract, not supplier agreement.
const Protocol = "consumer-v1"

// Source identifies an immutable external source revision.
type Source struct {
	Repository string
	Revision   string
}

// Identity binds approval to the entire catalog, content and both user indices.
type Identity struct {
	Source      Source
	Digest      string
	ArtifactRef string
	ApprovalRef string
	Scope       string
	Protocol    string
}

// Intent selects an artifact without recording its potentially authenticated locator.
type Intent struct {
	Identity Identity
	Locator  string
}

// Approval is an independently established owner decision, never a supplier claim.
type Approval struct {
	Identity    Identity
	Kind        string
	EvidenceRef string
}

// ApprovalVerifier observes owner approval or owner merge outside the supplier boundary.
type ApprovalVerifier interface {
	Verify(context.Context, Identity) (Approval, error)
}

// Entry is a supplier-owned file mapping bound by the approved artifact digest.
type Entry struct {
	Path    string
	Digest  string
	Catalog string
	Kind    string
	Agent   string
}

// Artifact is the integrity-bound declaration of the full supplier catalog.
type Artifact struct {
	Protocol      string
	Source        Source
	Catalog       []string
	InspectionRef string
	RetryRef      string
	Entries       []Entry
}

// Acquired identifies the local artifact returned by external acquisition.
type Acquired struct {
	Path   string
	Source Source
}

// Compatibility declares supported semantics and documented recovery references.
type Compatibility struct {
	Identity      Identity
	Targets       map[string]string
	Protocol      string
	Runtime       string
	Agents        []string
	Capabilities  []string
	InspectionRef string
	RetryRef      string
}

// CheckRequest supplies the verified artifact and installed agent versions.
type CheckRequest struct {
	Identity Identity
	Artifact Artifact
	Targets  map[string]string
}

// Installation binds complete managed ownership evidence to one synchronization attempt.
type Installation struct {
	Attempt  string
	Home     string
	Identity Identity
	Entries  []Entry
}

// Invocation supplies the explicit designated home and effective kitchen environment.
// Environment and orchestration identities must never be written to installed content.
type Invocation struct {
	Attempt     string
	Home        string
	Environment []string
	Identity    Identity
	Artifact    Artifact
	Previous    *Installation
	Incomplete  *Attempt
	Recovered   []Entry
}

// SyncResult distinguishes complete evidence from partial or unknown completion.
type SyncResult struct {
	Status       string
	Installation *Installation
}

// RecoveryResult is supplier inspection evidence after incomplete work.
// SafeToRetry requires exclusive ownership and the documented compatible recovery path.
type RecoveryResult struct {
	Attempt       string
	Home          string
	Identity      Identity
	Quiescent     bool
	SafeToRetry   bool
	InspectionRef string
	RetryRef      string
	OwnedEntries  []Entry
}

// Adapter translates an eventual supplier protocol at the consumer boundary.
// Implementations must not infer approval from supplier output.
type Adapter interface {
	Acquire(context.Context, Intent) (Acquired, error)
	Check(context.Context, CheckRequest) (Compatibility, error)
	Sync(context.Context, Invocation) (SyncResult, error)
	Reconcile(context.Context, Invocation) (RecoveryResult, error)
}

// Attempt persists safe provenance and diagnostics outside the chef's home.
type Attempt struct {
	ID            string
	Home          string
	Identity      Identity
	State         string
	Stage         string
	Reason        string
	Repair        string
	Partial       string
	Planned       *Artifact
	Verified      bool
	Approval      *Approval
	Compatibility *Compatibility
	Installation  *Installation
}

// Record retains current intent, installed ownership and an unresolved writer.
type Record struct {
	Current    Attempt
	Installed  *Installation
	Incomplete *Attempt
	History    []Attempt
}

// Request is consumed before each new chef, using kitchen-home's environment.
type Request struct {
	Intent      Intent
	Home        string
	Environment Environment
	Targets     map[string]string
}

// Environment is supplied by kitchen-home for both synchronization and chef launch.
type Environment interface {
	Environ() []string
}

// WireRequest is an optional structured process bridge for a configured adapter.
// Its operations and JSON format are Osmia-owned, not a required external CLI protocol.
type WireRequest struct {
	Protocol  string
	Operation string
	Input     json.RawMessage
}
