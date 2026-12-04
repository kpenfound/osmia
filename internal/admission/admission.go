// Package admission defines service-owned task observations and execution dispositions.
package admission

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Disposition distinguishes observation from authorization.
type Disposition string

const (
	// SuppressedOutcome settles an operation without an agent response.
	SuppressedOutcome = "suppressed"
	// DeferredOutcome retains recoverable work without an infrastructure failure.
	DeferredOutcome = "deferred"
)

const (
	// Pending means the task is relevant but its condition or gate is unsatisfied.
	Pending Disposition = "pending"
	// Actionable means complete current evidence requires the task or decision.
	Actionable Disposition = "actionable"
	// Obsolete means the task or decision is no longer outstanding.
	Obsolete Disposition = "obsolete"
	// Unknown means observation could not establish the task's current state.
	Unknown Disposition = "unknown"
)

// Reference is an opaque reference to a logical delivery in its owning trace.
// Transport consumers carry it unchanged and never interpret workflow authority.
type Reference struct {
	Project    string `json:"project"`
	Workstream string `json:"workstream"`
	Delivery   string `json:"delivery"`
}

// Target identifies the authority being observed, separately from the receiving thread.
type Target struct {
	Project    string `json:"project"`
	Workstream string `json:"workstream"`
	Member     string `json:"member,omitempty"`
	Unit       string `json:"unit,omitempty"`
	Kind       string `json:"kind"`
	ID         string `json:"id"`
}

// Evidence pins a relevant authoritative record or structured observation.
type Evidence struct {
	Ref     string `json:"ref"`
	Version string `json:"version"`
}

// Task identifies an authorized workflow task or an outstanding decision.
// Key and Decision survive execution attempts; evidence excludes scan timestamps.
type Task struct {
	Family   string     `json:"family"`
	Key      string     `json:"key"`
	Target   Target     `json:"target"`
	Cause    string     `json:"cause"`
	Decision string     `json:"decision"`
	Evidence []Evidence `json:"evidence"`
}

// Validate checks the persisted task boundary.
func (t Task) Validate() error {
	for _, value := range []string{t.Family, t.Key, t.Target.Project, t.Target.Workstream, t.Target.Kind, t.Target.ID, t.Cause, t.Decision} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("task requires family, key, target, cause and decision")
		}
	}
	if len(t.Evidence) == 0 {
		return fmt.Errorf("task requires authoritative evidence")
	}
	for _, e := range t.Evidence {
		if strings.TrimSpace(e.Ref) == "" || strings.TrimSpace(e.Version) == "" {
			return fmt.Errorf("evidence requires reference and version")
		}
	}
	return nil
}

// Identity returns a stable identity for one decision on unchanged evidence.
func (t Task) Identity() string {
	t.Evidence = canonical(t.Evidence)
	t.Cause = ""
	data, _ := json.Marshal(t)
	return fmt.Sprintf("admission-%x", sha256.Sum256(data))
}

func canonical(evidence []Evidence) []Evidence {
	evidence = slices.Clone(evidence)
	slices.SortFunc(evidence, func(a, b Evidence) int {
		if n := strings.Compare(a.Ref, b.Ref); n != 0 {
			return n
		}
		return strings.Compare(a.Version, b.Version)
	})
	return slices.Compact(evidence)
}

// Assessment is a deterministic observation, never a grant of workflow permission.
// Incomplete observations cannot establish actionability or obsolescence.
type Assessment struct {
	Disposition     Disposition `json:"disposition"`
	Complete        bool        `json:"complete"`
	Evidence        []Evidence  `json:"evidence,omitempty"`
	Explanation     string      `json:"explanation"`
	NextObservation time.Time   `json:"next_observation,omitempty"`
}

// Normalize fails closed on incomplete, malformed or unsupported observations.
func (a Assessment) Normalize(now time.Time) Assessment {
	switch a.Disposition {
	case Pending, Actionable, Obsolete, Unknown:
	default:
		a.Disposition, a.Complete = Unknown, false
	}
	if !a.Complete {
		a.Disposition = Unknown
	}
	if a.Disposition == Unknown {
		a.Complete = false
	}
	if a.Disposition == Actionable && !validEvidence(a.Evidence) {
		a.Disposition, a.Complete = Unknown, false
		a.Explanation = "actionable observation has no authoritative evidence"
	}
	if a.Explanation == "" {
		a.Explanation = string(a.Disposition)
	}
	if a.Disposition == Pending || a.Disposition == Unknown {
		if !a.NextObservation.After(now) {
			a.NextObservation = now.Add(time.Minute)
		}
	}
	return a
}

func validEvidence(evidence []Evidence) bool {
	if len(evidence) == 0 {
		return false
	}
	for _, e := range evidence {
		if strings.TrimSpace(e.Ref) == "" || strings.TrimSpace(e.Version) == "" {
			return false
		}
	}
	return true
}

// ForTask validates an observation against the delivery's pinned evidence.
func (a Assessment) ForTask(t Task, now time.Time) Assessment {
	a = a.Normalize(now)
	if err := t.Validate(); err != nil {
		return Assessment{Disposition: Unknown, Explanation: err.Error()}.Normalize(now)
	}
	if a.Disposition == Actionable && !slices.Equal(canonical(a.Evidence), canonical(t.Evidence)) {
		a.Disposition, a.Explanation = Obsolete, "authoritative evidence differs from the logical delivery"
	}
	return a
}

// Resolver reads current workflow authority, including recorded effects.
// It never advances workflow or grants additional permission.
type Resolver func(context.Context, Task) Assessment

// Refresh is a service-owned final-start callback. It is called after preparation
// and before each new model invocation; reattachment and captured effects reconcile first.
type Refresh func(context.Context, Reference) error

// Blocked carries suppression or recoverable deferral across execution boundaries.
// Pending and unknown observations consume no infrastructure retry allowance.
type Blocked struct{ Assessment Assessment }

func (b *Blocked) Error() string { return "execution admission: " + b.Assessment.Explanation }

// Check returns a typed disposition when the observation does not authorize execution.
func (a Assessment) Check(now time.Time) error {
	a = a.Normalize(now)
	if a.Disposition == Actionable {
		return nil
	}
	return &Blocked{Assessment: a}
}

// Settlement records an admission disposition without an agent response.
type Settlement struct {
	Assessment Assessment `json:"assessment"`
	At         time.Time  `json:"at"`
}
