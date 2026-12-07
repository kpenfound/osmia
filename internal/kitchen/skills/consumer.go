package skills

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
)

const repairPrerequisites = "retain orders and shared state; establish owner approval and artifact integrity, a compatible adapter, safe destinations, resolved collisions and exclusive ownership; inspect incomplete work through the supplier's documented recovery path before retrying"

// Prepare invalidates previous readiness and synchronizes the full intended approved artifact.
// Non-ready outcomes are persisted diagnostics; errors mean preparation ownership or durability failed.
func (c *Consumer) Prepare(ctx context.Context, request Request) (Attempt, error) {
	lock, path, err := c.lock(request.Home)
	if err != nil {
		return Attempt{}, err
	}
	defer lock.Close()
	return c.prepare(ctx, path, request)
}

// WithPrepared prepares before a new chef and holds synchronization ownership through admission.
// The callback must only start the chef, returning after launch acceptance rather than its lifetime.
func (c *Consumer) WithPrepared(ctx context.Context, request Request, launch func(Attempt) error) error {
	lock, path, err := c.lock(request.Home)
	if err != nil {
		return err
	}
	defer lock.Close()
	attempt, err := c.prepare(ctx, path, request)
	if err != nil {
		return err
	}
	if attempt.State != "ready" {
		return errors.New(attempt.Reason + "; " + attempt.Repair)
	}
	if err := ctx.Err(); err != nil {
		return errors.New("preparation interrupted before admission")
	}
	return launch(attempt)
}

func (c *Consumer) prepare(ctx context.Context, path string, request Request) (Attempt, error) {
	r, err := load(path)
	if err != nil {
		return Attempt{}, err
	}
	if r.Current.ID != "" {
		r.History = append(r.History, r.Current)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return Attempt{}, errors.New("cannot establish preparation attempt identity")
	}
	r.Current = Attempt{ID: hex.EncodeToString(id), Home: request.Home, State: "in-progress", Stage: "approval"}
	if validIdentity(request.Intent.Identity) {
		r.Current.Identity = request.Intent.Identity
	}
	if err := save(path, r); err != nil {
		return Attempt{}, err
	}
	hold := func(state, stage, reason string) (Attempt, error) {
		r.Current.State = state
		r.Current.Stage = stage
		r.Current.Reason = reason
		r.Current.Repair = repairPrerequisites
		if r.Incomplete != nil {
			r.Current.Partial = "managed files may be partially synchronized; supplier inspection is required"
		} else {
			r.Current.Partial = "synchronization has not been invoked for this attempt"
		}
		return r.Current, save(path, r)
	}
	if !validIdentity(request.Intent.Identity) {
		return hold("unavailable", "approval", "supply immutable source and artifact identity with a safe owner approval reference")
	}
	if c.approvals == nil {
		return hold("unavailable", "approval", "configure independent owner approval verification")
	}
	approval, err := c.approvals.Verify(ctx, request.Intent.Identity)
	if err != nil || approval.Identity != request.Intent.Identity || !safeRef(approval.EvidenceRef) ||
		(approval.Kind != "owner-merge" && approval.Kind != "owner-approval") {
		return hold("unavailable", "approval", "owner approval does not establish this source, full catalog scope and artifact identity")
	}
	r.Current.Approval = &approval
	if c.adapter == nil {
		return hold("unavailable", "acquisition", "no external supplier adapter is configured; obtain the supplier handoff evidence")
	}
	if !effectiveEnvironment(request) {
		return hold("failed", "environment", "use the designated kitchen-home environment; repair configuration redirects")
	}
	r.Current.Stage = "acquisition"
	if err := save(path, r); err != nil {
		return Attempt{}, err
	}
	acquired, err := c.adapter.Acquire(ctx, request.Intent)
	if err != nil {
		return hold("unavailable", "acquisition", "supplier acquisition failed; verify availability and approved artifact access")
	}
	if acquired.Source != request.Intent.Identity.Source {
		return hold("failed", "acquisition", "acquired source does not match the approved immutable revision")
	}
	artifact, err := readArtifact(acquired.Path, request.Intent.Identity)
	if err != nil {
		return hold("failed", "integrity", "artifact integrity, full catalog or safe mapping could not be verified")
	}
	r.Current.Verified = true
	r.Current.Planned = &artifact
	r.Current.Stage = "compatibility"
	if err := save(path, r); err != nil {
		return Attempt{}, err
	}
	compatibility, err := c.adapter.Check(ctx, CheckRequest{Identity: request.Intent.Identity, Artifact: artifact, Targets: request.Targets})
	if err != nil || !compatible(compatibility, request.Targets) || compatibility.Identity != request.Intent.Identity || !reflect.DeepEqual(compatibility.Targets, request.Targets) || compatibility.InspectionRef != artifact.InspectionRef || compatibility.RetryRef != artifact.RetryRef {
		return hold("incompatible", "compatibility", "supplier capabilities, installed agent targets or documented recovery do not satisfy consumer-v1")
	}
	compatibility.Agents = []string{"claude", "codex"}
	compatibility.Capabilities = slices.Clone(requiredCapabilities)
	r.Current.Compatibility = &compatibility
	inv := Invocation{
		Attempt: r.Current.ID, Home: request.Home, Environment: request.Environment.Environ(),
		Identity: request.Intent.Identity, Artifact: artifact, Previous: r.Installed, Incomplete: r.Incomplete,
	}
	var recovered []Entry
	if r.Incomplete != nil {
		r.Current.Stage = "reconcile"
		if err := save(path, r); err != nil {
			return Attempt{}, err
		}
		recovery, err := c.adapter.Reconcile(ctx, inv)
		if err != nil || !validRecovery(inv, compatibility, recovery) {
			return hold("interrupted", "reconcile", "supplier inspection has not established quiet ownership and a safe documented retry")
		}
		recovered = recovery.OwnedEntries
	}
	inv.Recovered = recovered
	owned := ownership(r.Installed, recovered)
	if !preflight(request.Home, artifact, owned) {
		return hold("failed", "destinations", "unsafe redirect, unmanaged collision or changed managed content requires inspection and repair")
	}
	r.Current.Stage = "synchronization"
	r.Current.Partial = "managed files may be partially synchronized; supplier inspection is required"
	incomplete := r.Current
	r.Incomplete = &incomplete
	if err := save(path, r); err != nil {
		return Attempt{}, err
	}
	result, err := c.adapter.Sync(ctx, inv)
	if err != nil || ctx.Err() != nil {
		return hold("interrupted", "synchronization", "supplier completion is unknown; reconcile the interrupted attempt before retrying")
	}
	if !validateInstallation(inv, result, owned) {
		state := "failed"
		if result.Status == "" || result.Status == "interrupted" {
			state = "interrupted"
		}
		return hold(state, "installation", "supplier did not establish a matching complete independent installation and managed removal")
	}
	r.Current.State = "ready"
	r.Current.Stage = "complete"
	r.Current.Reason = ""
	r.Current.Repair = ""
	r.Current.Partial = ""
	r.Current.Installation = result.Installation
	r.Installed = result.Installation
	r.Incomplete = nil
	return r.Current, save(path, r)
}

func effectiveEnvironment(r Request) bool {
	if r.Environment == nil {
		return false
	}
	values := map[string]string{}
	for _, pair := range r.Environment.Environ() {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			return false
		}
		if _, exists := values[key]; exists {
			return false
		}
		values[key] = value
	}
	return values["HOME"] == r.Home && values["CODEX_HOME"] == r.Home+"/.codex" &&
		values["CLAUDE_CONFIG_DIR"] == r.Home+"/.claude" &&
		values["XDG_CONFIG_HOME"] == r.Home+"/.config" &&
		values["XDG_CACHE_HOME"] == r.Home+"/.cache" &&
		values["XDG_DATA_HOME"] == r.Home+"/.local/share" &&
		values["XDG_STATE_HOME"] == r.Home+"/.local/state"
}

func validRecovery(inv Invocation, c Compatibility, result RecoveryResult) bool {
	old := inv.Incomplete
	if old == nil || result.Attempt != old.ID || result.Home != inv.Home ||
		result.Identity != old.Identity || !result.Quiescent || !result.SafeToRetry ||
		result.InspectionRef != c.InspectionRef || result.RetryRef != c.RetryRef || old.Planned == nil {
		return false
	}
	seen := map[string]bool{}
	for _, e := range result.OwnedEntries {
		if seen[e.Path] || !slices.ContainsFunc(old.Planned.Entries, func(planned Entry) bool {
			return reflect.DeepEqual(planned, e)
		}) || !fileMatches(inv.Home, e) {
			return false
		}
		seen[e.Path] = true
	}
	return true
}
