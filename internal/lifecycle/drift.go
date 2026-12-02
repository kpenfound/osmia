package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/seal"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/kpenfound/osmia/internal/workspace"
)

// DriftAction is the repository-boundary operation action that rebases a
// workstream's feature branch onto the configured upstream base branch and
// moves the seal's recorded upstream base with it.
const DriftAction = "drift"
const (
	// driftSubject is the workflow subject that tracks a workstream's drift
	// rebases: requested-<k> once drift rebase k is asked for, then
	// rebased-<k>, skipped-<k> or held-<k>, through conflicted-<k> while a
	// conflict the replay left is resolved.
	DriftSubject = "drift"
	// driftPath is the workstream document of drift rebases, and
	// driftDocument its trace record ID.
	DriftPath     = "drift/rebase.json"
	DriftDocument = "drift-rebase"
	// The outcomes a drift rebase document records: replayed once the
	// rebased commit exists and before the branch moves, then carrying
	// while unfinished units follow the branch, and rebased. A replay that
	// conflicts is recorded conflicted and resolved before it is replayed.
	DriftReplayed   = "replayed"
	DriftCarrying   = "carrying"
	DriftRebased    = "rebased"
	DriftConflicted = "conflicted"
	DriftSkipped    = "skipped"
	// driftHeld is the drift subject's value, held-<k>, once drift rebase
	// k's conflict resolution stopped: the drift rebase is over, and the
	// workstream takes no other until the owner asks for one or the manager
	// hands it back.
	DriftHeld = "held"
)

// DriftInput names one drift rebase of a workstream by its number.
type DriftInput struct {
	Drift int `json:"drift"`
}

// DriftRebase is the document drift/rebase.json: one drift rebase of a
// workstream's feature branch. Before is the branch commit it rebased,
// From the upstream commit the seal's base named when it fetched, Upstream
// the upstream commit it rebased onto and Commit the rebased commit.
// Conflicts lists the paths a conflicted replay left, and Seal the seal and
// SealRevision the seal.json revision in force once the branch moved. A conflicted replay is resolved in rounds: Round numbers the
// replay's stops in the resolution workspace, Stop is the commit the
// Latest stopped at, Candidate the resolved branch under review, Review
// the number of that review and Verdict the latest review's verdict.
type DriftRebase struct {
	Drift     int       `json:"drift"`
	Operation string    `json:"operation"`
	Outcome   string    `json:"outcome"`
	Branch    string    `json:"branch"`
	Upstream  seal.Base `json:"upstream"`
	From      string    `json:"from,omitempty"`
	Before    string    `json:"before"`
	Commit    string    `json:"commit,omitempty"`
	Conflicts []string  `json:"conflicts,omitempty"`

	Round        int          `json:"round,omitempty"`
	Stop         string       `json:"stop,omitempty"`
	Candidate    string       `json:"candidate,omitempty"`
	Review       int          `json:"review,omitempty"`
	Verdict      *UnitVerdict `json:"verdict,omitempty"`
	Seal         int          `json:"seal,omitempty"`
	SealRevision int          `json:"seal_revision,omitempty"`
}

// Move names the drift rebase and the upstream base it moves from and to.
func (r DriftRebase) Move() trace.UpstreamMove {
	return trace.UpstreamMove{Drift: r.Drift, From: r.From, To: r.Upstream.Commit}
}
func DriftIDs(k int) (transition, event string) {
	transition = fmt.Sprintf("%s-%d", DriftSubject, k)
	return transition, trace.EventID(transition, "run")
}

// RequestDrifts asks for a drift rebase of every eligible sealed workstream
// that is not paused and has no final review or publication in flight,
// for which due returns why it takes one now,
// and returns the workstreams it asked for. A landing, drift, final review or
// publication without a result holds only its own workstream.
func (f *Foreman) RequestDrifts(ctx context.Context, due func(config.WorkstreamID) (string, error)) ([]config.WorkstreamID, error) {
	streams, err := nonSessionWorkstreams(f.repository)
	if err != nil {
		return nil, err
	}
	reviewing := map[config.WorkstreamID]bool{}
	for _, stream := range streams {
		ops, err := f.repository.Operations(stream)
		if err != nil {
			return nil, err
		}
		for _, o := range ops {
			if o.Result != nil {
				continue
			}
			switch o.Operation.Action {
			case LandAction, DriftAction, FinalReviewAction, DeliveryReviewAction, PublishAction, PublishUpstreamAction, LandDeliveryAction:
				reviewing[stream] = true
			}
		}
	}
	state, _ := f.s.Effective()
	var requested []config.WorkstreamID
	for _, stream := range streams {
		if reviewing[stream] || scheduler.Paused(state.Pauses, f.cfg.Project.ID, stream) {
			continue
		}
		if session, err := isSession(f.repository, stream); err != nil {
			return nil, fmt.Errorf("workstream %s drift: %w", stream, err)
		} else if session {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if reason, err := (Drifter{f}).Building(stream); err != nil {
			return nil, fmt.Errorf("workstream %s drift: %w", stream, err)
		} else if reason != "" {
			continue
		}
		why, err := due(stream)
		if err != nil {
			return nil, fmt.Errorf("workstream %s drift: %w", stream, err)
		}
		if why == "" {
			continue
		}
		if _, _, found, err := seal.Latest(f.repository, stream); err != nil {
			return nil, fmt.Errorf("workstream %s drift: %w", stream, err)
		} else if !found {
			continue
		}
		if err := f.RequestDrift(ctx, stream, why); err != nil {
			return nil, fmt.Errorf("workstream %s drift: %w", stream, err)
		}
		requested = append(requested, stream)
	}
	return requested, nil
}

// DriftNumber returns the number of the drift rebase a value of the drift
// or drift request subject names, or 0 for the empty value.
func DriftNumber(value string) (int, error) {
	if value == "" {
		return 0, nil
	}
	_, n, _ := strings.Cut(value, "-")
	var k int
	if _, err := fmt.Sscanf(n, "%d", &k); err != nil {
		return 0, fmt.Errorf("drift state %q names no drift rebase", value)
	}
	return k, nil
}

// RequestDrift publishes the workstream's next drift rebase as a durable
// operation, with why it is asked for.
func (f *Foreman) RequestDrift(ctx context.Context, stream config.WorkstreamID, why string) error {
	state, err := f.repository.Workflow(stream, DriftSubject)
	if err != nil {
		return err
	}
	k, err := DriftNumber(state.Value)
	if err != nil {
		return err
	}
	k++
	_, doc, found, err := seal.Latest(f.repository, stream)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("workstream %s has no seal", stream)
	}
	transition, event := DriftIDs(k)
	input, err := json.Marshal(DriftInput{Drift: k})
	if err != nil {
		return err
	}
	op := coreadapter.Operation{ID: trace.OperationID(f.repository.Project(), stream, event), Boundary: coreadapter.RepositoryBoundary, Action: DriftAction, Input: input}
	reason := fmt.Sprintf("%s: drift rebase %d fetches %s of %s and rebases %s onto it; the seal's upstream base moves once the branch has", why, k, f.cfg.Project.BaseBranch, f.cfg.Project.Upstream, featureBranch(stream))
	tx := trace.Transaction{ExpectedVersion: state.Version, Transition: codeDefault(trace.Transition{Header: f.header(transition, stream, "", fmt.Sprintf("%s-%d", seal.DocumentID, doc.Revision), f.s.Now()), Subject: DriftSubject, From: state.Value, To: fmt.Sprintf("requested-%d", k), Reason: reason}), Events: []trace.Event{{ID: event, Kind: DriftAction, Body: fmt.Sprintf("Rebase %s onto upstream", featureBranch(stream)), Operation: &op}}}
	if _, err := f.repository.Transact(ctx, tx); err != nil && !errors.Is(err, trace.ErrConflict) {
		return err
	}
	return nil
}

// Drifter runs the drift rebase operations of the foreman.
type Drifter struct{ *Foreman }

var _ coreadapter.Reconciler = Drifter{}

func DecodeDrift(op coreadapter.Operation) (DriftInput, error) {
	var in DriftInput
	if op.Boundary != coreadapter.RepositoryBoundary || op.Action != DriftAction {
		return in, fmt.Errorf("unsupported repository operation %q", op.Action)
	}
	dec := json.NewDecoder(bytes.NewReader(op.Input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return in, fmt.Errorf("invalid drift operation input: %w", err)
	}
	if in.Drift < 1 {
		return in, errors.New("drift operation requires a positive drift number")
	}
	return in, nil
}

// Stream returns the workstream a drift operation belongs to: the one whose
// run event derives the operation ID.
func (d Drifter) Stream(op coreadapter.Operation, in DriftInput) (config.WorkstreamID, error) {
	streams, err := d.repository.Workstreams()
	if err != nil {
		return "", err
	}
	_, event := DriftIDs(in.Drift)
	for _, stream := range streams {
		if trace.OperationID(d.repository.Project(), stream, event) == op.ID {
			return stream, nil
		}
	}
	return "", fmt.Errorf("drift operation %s belongs to no workstream", op.ID)
}

// Outcome returns the recorded result of drift rebase k: succeeded once it
// is recorded rebased, skipped, held or asked for again, nil before.
func (d Drifter) Outcome(stream config.WorkstreamID, k int) (*coreadapter.OperationResult, error) {
	transitions, err := trace.Read[trace.Transition](d.repository, stream)
	if err != nil {
		return nil, err
	}
	transition, _ := DriftIDs(k)
	for _, t := range transitions {
		switch t.ID {
		case transition + "-" + DriftRebased, transition + "-" + DriftSkipped, transition + "-" + DriftHeld, transition + "-" + DriftRetried:
			return &coreadapter.OperationResult{Outcome: "succeeded", Evidence: t.Reason}, nil
		}
	}
	return nil, nil
}

// Latest returns the latest record of drift rebase k, and whether one is.
func (d Drifter) Latest(stream config.WorkstreamID, k int) (DriftRebase, bool, error) {
	records, err := d.Records(stream, k)
	if err != nil || len(records) == 0 {
		return DriftRebase{}, false, err
	}
	return records[len(records)-1], true, nil
}

// Inspect reads the recorded transitions, documents and the clone. A
// recorded outcome completes the operation; otherwise it is absent, with
// evidence of how far the recorded drift rebase got: a replay the branch has
// or has not moved to yet, a carry of unfinished units, a conflict
// Resolution, or no replay at all. Apply continues from there without
// replaying again.
func (d Drifter) Inspect(ctx context.Context, op coreadapter.Operation) (coreadapter.Observation, error) {
	in, err := DecodeDrift(op)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	stream, err := d.Stream(op, in)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	result, err := d.Outcome(stream, in.Drift)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	if result != nil {
		return coreadapter.Observation{State: coreadapter.EffectCompleted, Evidence: "drift rebase " + result.Outcome, Result: result}, nil
	}
	r, found, err := d.Latest(stream, in.Drift)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	if found && Resolving(r.Outcome) {
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: fmt.Sprintf("drift rebase %d of %s onto %s is %s in its conflict resolution; the branch stays at %s until a reviewer approves the resolution", in.Drift, r.Before, r.Upstream.Commit, r.Outcome, r.Before)}, nil
	}
	branch := featureBranch(stream)
	g, err := featureWorkspaces(d.cfg, d.repository).Of(stream)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	tip, exists, err := g.Branch(ctx, branch)
	if err != nil {
		return coreadapter.Observation{}, err
	}
	switch {
	case found && r.Outcome == DriftCarrying:
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: fmt.Sprintf("drift rebase %d moved feature branch %s from %s to %s and carries the unfinished units onto it; the outcome is recorded once they are current", in.Drift, branch, r.Before, r.Commit)}, nil
	case found && r.Outcome == DriftReplayed && exists && tip == r.Commit && r.Commit != r.Before:
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: fmt.Sprintf("feature branch %s is at %s, drift rebase %d's recorded replay of %s onto %s; the seal and outcome are recorded without replaying again", branch, tip, in.Drift, r.Before, r.Upstream.Commit)}, nil
	case found && r.Outcome == DriftReplayed:
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: fmt.Sprintf("drift rebase %d replayed %s onto %s as %s; the branch moves to it and the seal follows", in.Drift, r.Before, r.Upstream.Commit, r.Commit)}, nil
	}
	if !exists {
		return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: fmt.Sprintf("the clone has no feature branch %s", branch)}, nil
	}
	return coreadapter.Observation{State: coreadapter.EffectAbsent, Evidence: fmt.Sprintf("feature branch %s is at %s; the drift rebase has not replayed it", branch, tip)}, nil
}

// Apply runs drift rebase k. A replay this operation recorded is not
// replayed again: the branch moves to its commit. Otherwise the workstream
// must be eligible and not paused, and its feature branch must exist;
// the foreman fetches the configured upstream base branch and replays
// the feature branch onto it. A conflicted replay records the upstream
// commit and the conflicted paths and changes neither the branch nor the
// seal: the conflicts are resolved and reviewed as resolve says, and the
// operation stays pending, holding its workstream's landings and other
// drift rebases, until a reviewer approves the resolved
// branch, which is then the replay's commit, or the resolution stops and
// the drift rebase is held, as resolve says. A
// workstream that becomes ineligible for drift while its conflicts
// are resolved is skipped, and its resolution workspace removed. A clean
// replay records drift/rebase.json with the rebased commit before
// the branch moves, so a retry moves it to the same commit. Once the branch
// is at the rebased commit, one commit records the next revision of
// drift/rebase.json, the next revision of seal.json with the upstream commit
// as its base when the base changed, and the rebase's outcome. A workstream
// that no longer qualifies, or whose branch moved during the rebase, is
// skipped with the reason as its result. Storage, fetch and Git errors leave
// the operation pending for another attempt. Remote observations run before the local step,
// whose feature and resolution checkpoints settle before the clone lock is
// released. Cancellation restores that step before unlocking; a process
// crash leaves its checkpoints for startup recovery.
func (d Drifter) Apply(ctx context.Context, op coreadapter.Operation) (coreadapter.OperationResult, error) {
	in, err := DecodeDrift(op)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	stream, err := d.Stream(op, in)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if result, err := d.Outcome(stream, in.Drift); err != nil || result != nil {
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		return *result, nil
	}
	requested, err := d.requestedAt(stream, op.ID)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	var providers []workspace.Provider
	for _, kind := range []streamWorkspaces{featureWorkspaces(d.cfg, d.repository), DriftWorkspaces(d.cfg, d.repository)} {
		g, err := kind.Of(stream)
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		providers = append(providers, g)
	}
	selected, result, err := d.driftBase(ctx, op.ID, stream, in)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if result != nil {
		return *result, nil
	}
	if err := d.recoverView(ctx, stream, driftMasonAgent, func() (string, error) {
		w, err := (Resolutions{DriftWorkspaces(d.cfg, d.repository)}).Find(ctx, stream)
		return w.Path, err
	}); err != nil {
		return coreadapter.OperationResult{}, err
	}
	return checkpointed(ctx, string(stream)+"/"+op.ID, requested, providers, func(ctx context.Context) (coreadapter.OperationResult, error) {
		return d.Drift(ctx, op.ID, stream, in, requested, selected)
	})
}

// Drift is one attempt of the drift rebase Apply describes.
func (d Drifter) Drift(ctx context.Context, operation string, stream config.WorkstreamID, in DriftInput, requested time.Time, selected seal.Base) (coreadapter.OperationResult, error) {
	rebase, found, err := d.Latest(stream, in.Drift)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if found && rebase.Outcome == DriftCarrying {
		return d.FinishCarry(ctx, stream, rebase)
	}
	if found && Resolving(rebase.Outcome) {
		if reason, err := d.Building(stream); err != nil {
			return coreadapter.OperationResult{}, err
		} else if reason != "" {
			if err := d.Release(ctx, stream); err != nil {
				return coreadapter.OperationResult{}, err
			}
			return d.Skip(ctx, stream, in.Drift, operation, reason+"; its conflict resolution is dropped")
		}
		var held DriftHeldError
		if rebase, err = d.Resolve(ctx, stream, rebase); errors.As(err, &held) {
			return d.Hold(ctx, stream, rebase, operation, held)
		} else if err != nil {
			return coreadapter.OperationResult{}, err
		}
	}
	replayed := found && rebase.Outcome == DriftReplayed
	g, err := featureWorkspaces(d.cfg, d.repository).Of(stream)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	branch := featureBranch(stream)
	tip, exists, err := g.Branch(ctx, branch)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if !replayed {
		if reason, err := d.Eligible(stream); err != nil {
			return coreadapter.OperationResult{}, err
		} else if reason != "" {
			return d.Skip(ctx, stream, in.Drift, operation, reason)
		}
		if !exists {
			return d.Skip(ctx, stream, in.Drift, operation, fmt.Sprintf("the clone has no feature branch %s", branch))
		}
		currentBase, err := BranchBase(ctx, d.repository, stream, g, tip)
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		fetched := selected.Commit
		rebase = DriftRebase{Drift: in.Drift, Operation: operation, Branch: branch, Upstream: selected, From: currentBase.Commit, Before: tip}
		if err := d.s.Step("drift-replaying"); err != nil {
			return coreadapter.OperationResult{}, err
		}
		commit, conflicts, err := g.ReplayFrom(ctx, currentBase.Commit, tip, fetched, requested)
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		if len(conflicts) > 0 {
			rebase.Outcome, rebase.Conflicts = DriftConflicted, conflicts
			if err := d.Conflict(ctx, stream, rebase); err != nil {
				return coreadapter.OperationResult{}, err
			}
			var held DriftHeldError
			if rebase, err = d.Resolve(ctx, stream, rebase); errors.As(err, &held) {
				return d.Hold(ctx, stream, rebase, operation, held)
			} else if err != nil {
				return coreadapter.OperationResult{}, err
			}
		} else {
			rebase.Outcome, rebase.Commit = DriftReplayed, commit
			if err := d.RecordReplay(ctx, stream, rebase); err != nil {
				return coreadapter.OperationResult{}, err
			}
			if err := d.s.Step("drift-replayed"); err != nil {
				return coreadapter.OperationResult{}, err
			}
		}
	}
	if !exists || (tip != rebase.Before && tip != rebase.Commit) {
		if !exists {
			tip = "nothing"
		}
		return d.Skip(ctx, stream, in.Drift, operation, fmt.Sprintf("feature branch %s moved to %s during the drift rebase, which replayed %s", branch, tip, rebase.Before))
	}
	if rebase.Candidate != "" {
		if err := d.Release(ctx, stream); err != nil {
			return coreadapter.OperationResult{}, err
		}
	}
	if rebase.Commit != rebase.Before {
		acquired, err := g.Acquire(ctx, vcs.Request{Name: string(stream), Branch: branch})
		if err != nil {
			return coreadapter.OperationResult{}, fmt.Errorf("feature branch %s: %w", branch, err)
		}
		if err := g.Move(ctx, acquired.(workspace.Worktree), rebase.Before, rebase.Commit); err != nil {
			return coreadapter.OperationResult{}, err
		}
	}
	if err := d.s.Step("drift-moved"); err != nil {
		return coreadapter.OperationResult{}, err
	}
	current, sealDoc, found, err := seal.Latest(d.repository, stream)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if !found {
		return coreadapter.OperationResult{}, fmt.Errorf("workstream %s has no seal", stream)
	}
	rebase.Outcome, rebase.Seal, rebase.SealRevision = DriftRebased, current.Seal, sealDoc.Revision
	var moved *trace.Document
	resealed := fmt.Sprintf("seal %d keeps its base %s", current.Seal, current.Base.Commit)
	if current.Base != rebase.Upstream {
		next := current
		next.Base = rebase.Upstream
		content, err := seal.Encode(next)
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		rebase.SealRevision = sealDoc.Revision + 1
		moved = &trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: seal.DocumentID, Revision: rebase.SealRevision, Project: d.repository.Project(), Workstream: stream, At: d.s.Now(), Actor: foremanActor, Cause: operation},
			Path: seal.Path, Content: string(content)}
		resealed = fmt.Sprintf("seal %d moves from base %s to %s in %s revision %d", current.Seal, current.Base.Commit, rebase.Upstream.Commit, seal.Path, rebase.SealRevision)
	}
	onto := fmt.Sprintf("%s/%s at %s", rebase.Upstream.Remote, rebase.Upstream.Branch, rebase.Upstream.Commit)
	reason := fmt.Sprintf("feature branch %s is rebased from %s onto %s as %s; %s", branch, rebase.Before, onto, rebase.Commit, resealed)
	if rebase.Commit == rebase.Before {
		reason = fmt.Sprintf("feature branch %s at %s already descends from %s; %s", branch, rebase.Before, onto, resealed)
	}
	visible := ""
	if moved != nil {
		if visible, err = d.Invalidates(stream); err != nil {
			return coreadapter.OperationResult{}, err
		}
	}
	b, found, err := d.read(stream)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	needsCarry := false
	if found {
		units := newUnitWorkspaces(d.cfg, d.repository)
		for _, unit := range b.Plan().Units {
			state := b.States()[trace.UnitSubject(unit.ID)].Value
			if state == "" || state == UnitPlanned || state == UnitMerged {
				continue
			}
			behind, err := units.Behind(ctx, stream, unit.ID)
			if err != nil {
				return coreadapter.OperationResult{}, err
			}
			needsCarry = needsCarry || behind
		}
	}
	if needsCarry {
		rebase.Outcome = DriftCarrying
		if _, err := d.Record(ctx, stream, rebase, moved, DriftCarrying, reason, visible); err != nil {
			return coreadapter.OperationResult{}, err
		}
		return d.FinishCarry(ctx, stream, rebase)
	}
	return d.Record(ctx, stream, rebase, moved, DriftRebased, reason, visible)
}

// Invalidates returns what moving the seal's upstream base does to the
// workstream's latest final report: why it no longer authorises delivery
// when it is a completed final review on the base the seal names now, or ""
// when there is no such report.
func (d Drifter) Invalidates(stream config.WorkstreamID) (string, error) {
	report, found, err := latestFinalReport(d.repository, stream)
	if err != nil || !found || report.Outcome != finalReviewed {
		return "", err
	}
	if stale, err := finalReportBaseStale(d.repository, stream); err != nil || stale {
		return "", err
	}
	return fmt.Sprintf("final review %d read the feature branch on the old upstream base and no longer authorises delivery; a new final review is required", report.Review), nil
}

// FinishCarry uses the unit rebase path while the drift operation holds its
// workstream's landings. Each requested rebase and conflict turn is durable, so a
// retry only asks for work that has not already been recorded.
func (d Drifter) FinishCarry(ctx context.Context, stream config.WorkstreamID, rebase DriftRebase) (coreadapter.OperationResult, error) {
	b, found, err := d.read(stream)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if !found {
		return coreadapter.OperationResult{}, fmt.Errorf("workstream %s disappeared during drift", stream)
	}
	ops, err := d.repository.Operations(stream)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	rebasing, rebased, dispatched := map[string]bool{}, map[string][]string{}, map[string]bool{}
	for _, o := range ops {
		switch o.Operation.Action {
		case RebaseAction:
			in, err := decodeRebase(o.Operation)
			if err != nil {
				return coreadapter.OperationResult{}, err
			}
			if o.Result == nil {
				rebasing[in.Unit] = true
			} else if o.Result.Outcome == "succeeded" {
				rebased[in.Unit] = append(rebased[in.Unit], in.Onto)
			}
		default:
			if in, err := thread.DecodeTurn(o.Operation); err == nil {
				dispatched[in.Agent+"/"+in.Turn] = true
			}
		}
	}
	current, err := d.refresh(ctx, b, rebasing, dispatched, rebased)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if !current {
		return coreadapter.OperationResult{}, fmt.Errorf("drift rebase %d awaits unit carryover", rebase.Drift)
	}
	units := newUnitWorkspaces(d.cfg, d.repository)
	for _, unit := range b.Plan().Units {
		state := b.States()[trace.UnitSubject(unit.ID)].Value
		if state == "" || state == UnitPlanned || state == UnitMerged {
			continue
		}
		behind, err := units.Behind(ctx, stream, unit.ID)
		if err != nil {
			return coreadapter.OperationResult{}, err
		}
		if behind {
			return coreadapter.OperationResult{}, fmt.Errorf("drift rebase %d awaits unit %s's workspace at %s", rebase.Drift, unit.ID, rebase.Commit)
		}
	}
	rebase.Outcome = DriftRebased
	reason := fmt.Sprintf("feature branch %s and every unfinished unit are current at %s, or a conflict turn is queued", rebase.Branch, rebase.Commit)
	return d.Record(ctx, stream, rebase, nil, DriftRebased, reason, "")
}

// Eligible returns why the workstream takes no drift rebase now, or "" when
// it is building, assembled or delivered with a pull request and not paused.
func (d Drifter) Eligible(stream config.WorkstreamID) (string, error) {
	if reason, err := d.Building(stream); err != nil || reason != "" {
		return reason, err
	}
	state, _ := d.s.Effective()
	if scheduler.Paused(state.Pauses, d.cfg.Project.ID, stream) {
		return "the workstream is paused", nil
	}
	return "", nil
}

// Building returns why the workstream cannot rebase its feature branch,
// which includes a building workstream whose kind takes no upstream drift.
func (d Drifter) Building(stream config.WorkstreamID) (string, error) {
	feature, err := d.repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return "", err
	}
	if feature.Value == DeliveredState {
		if _, found, err := currentOwnPublication(d.repository, stream); err != nil || !found {
			return "the delivered workstream has no pull request", err
		}
		if finished, err := ownPullRequestFinished(d.repository, stream); err != nil || finished {
			return "the pull request is merged or closed", err
		}
		return "", nil
	}
	if feature.Value != BuildingState && feature.Value != AssembledState {
		return fmt.Sprintf("the workstream is %s, not building, assembled or delivered with a pull request", featureState(feature.Value)), nil
	}
	if feature.Value == BuildingState {
		return d.buildingDrift(stream)
	}
	return "", nil
}

// buildingDrift returns why the workstream's kind takes no upstream drift
// while it is building: the kind's flags forbid it, or this build does not
// register the kind.
func (d Drifter) buildingDrift(stream config.WorkstreamID) (string, error) {
	kind, stored, ok, err := intake.WorkstreamKind(d.repository, stream)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return fmt.Sprintf("the workstream's kind %q is not one this build runs", stored), nil
	case !kind.Flags.UpstreamDrift:
		return fmt.Sprintf("the %s kind takes no upstream drift while building", kind.Name), nil
	}
	return "", nil
}

// Document returns the next revision of drift/rebase.json holding rebase.
func (d Drifter) Document(stream config.WorkstreamID, rebase DriftRebase) (trace.Document, error) {
	content, err := json.MarshalIndent(rebase, "", "  ")
	if err != nil {
		return trace.Document{}, err
	}
	revision, err := nextRevision(d.repository, stream, DriftDocument)
	if err != nil {
		return trace.Document{}, err
	}
	return trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: DriftDocument, Revision: revision, Project: d.repository.Project(), Workstream: stream, At: d.s.Now(), Actor: foremanActor, Cause: rebase.Operation}, Path: DriftPath, Content: string(content) + "\n"}, nil
}

// RecordReplay records the replay of a drift rebase before its branch moves.
func (d Drifter) RecordReplay(ctx context.Context, stream config.WorkstreamID, rebase DriftRebase) error {
	doc, err := d.Document(stream, rebase)
	if err != nil {
		return err
	}
	return d.repository.RecordDocuments(ctx, []trace.Document{doc})
}

// Record records, in one commit, drift/rebase.json, the moved seal when
// there is one, and the drift subject's move to the outcome, with an
// upstream moved event when visible says what the move does that is
// visible. An outcome already recorded returns its result and records
// nothing more.
func (d Drifter) Record(ctx context.Context, stream config.WorkstreamID, rebase DriftRebase, moved *trace.Document, outcome, reason, visible string) (coreadapter.OperationResult, error) {
	doc, err := d.Document(stream, rebase)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	docs := []trace.Document{doc}
	if moved != nil {
		docs = append(docs, *moved)
	}
	state, err := d.repository.Workflow(stream, DriftSubject)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	transition, _ := DriftIDs(rebase.Drift)
	tx := trace.Transaction{ExpectedVersion: state.Version, Transition: codeDefault(trace.Transition{Header: d.header(transition+"-"+outcome, stream, "", rebase.Operation, d.s.Now()), Subject: DriftSubject, From: state.Value, To: fmt.Sprintf("%s-%d", outcome, rebase.Drift), Reason: reason})}
	if visible != "" {
		tx.Events = []trace.Event{trace.UpstreamMoved(tx.Transition.ID, stream, rebase.Move(), visible)}
	}
	if _, err := d.repository.RecordDocumentsWith(ctx, docs, tx); err != nil {
		if errors.Is(err, trace.ErrConflict) {
			if recorded, outcomeErr := d.Outcome(stream, rebase.Drift); outcomeErr == nil && recorded != nil {
				return *recorded, nil
			}
		}
		return coreadapter.OperationResult{}, err
	}
	if err := d.s.Step("drift-recorded"); err != nil {
		return coreadapter.OperationResult{}, err
	}
	return coreadapter.OperationResult{Outcome: "succeeded", Evidence: reason}, nil
}

// Hold finishes the conflict resolution of the drift rebase that rebase
// records, which stops for the reason held names: its resolution workspace is
// removed, and the router decides the drift subject's next state. By default
// it moves to held-<k> with a notice, the feature branch and the seal stay,
// and the workstream takes no other drift rebase until the owner asks for
// one or the manager hands this one back. Jev may instead ask for the
// drift rebase again from the start. Either ends this operation. A hold the
// router keeps without moving leaves the operation pending for another
// attempt.
func (d Drifter) Hold(ctx context.Context, stream config.WorkstreamID, rebase DriftRebase, operation string, held DriftHeldError) (coreadapter.OperationResult, error) {
	if err := d.Release(ctx, stream); err != nil {
		return coreadapter.OperationResult{}, err
	}
	state, err := d.repository.Workflow(stream, DriftSubject)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	if recorded, outcomeErr := d.Outcome(stream, rebase.Drift); outcomeErr == nil && recorded != nil {
		return *recorded, nil
	}
	res, err := d.s.routeExit(ctx, d.heldExit(stream, state, rebase, operation, held))
	if err != nil {
		if errors.Is(err, trace.ErrConflict) {
			if recorded, outcomeErr := d.Outcome(stream, rebase.Drift); outcomeErr == nil && recorded != nil {
				return *recorded, nil
			}
		}
		return coreadapter.OperationResult{}, err
	}
	if !res.Committed {
		if recorded, outcomeErr := d.Outcome(stream, rebase.Drift); outcomeErr == nil && recorded != nil {
			return *recorded, nil
		}
		return coreadapter.OperationResult{}, fmt.Errorf("drift rebase %d is held by the router (%s), not moved: %s", rebase.Drift, res.Hold, held.Why)
	}
	recorded, err := d.Outcome(stream, rebase.Drift)
	if err != nil || recorded == nil {
		return coreadapter.OperationResult{}, fmt.Errorf("drift rebase %d: the router's move is not recorded as its outcome: %v", rebase.Drift, err)
	}
	return *recorded, nil
}

// DriftRebaseNotes describes every drift rebase of the workstream whose
// Conflict resolution the reviewer approved, one line per drift rebase,
// naming its conflicted paths. A later final or delivery review that reads
// a branch such a drift rebase moved includes these notes in what the
// reader is given, attributing the resolved paths to the drift rebase
// rather than treating them as out of the workstream's own scope.
func DriftRebaseNotes(repository *trace.Repository, stream config.WorkstreamID) ([]string, error) {
	docs, err := trace.Read[trace.Document](repository, stream)
	if err != nil {
		return nil, err
	}
	approved := map[int][]string{}
	for _, doc := range docs {
		if doc.ID != DriftDocument {
			continue
		}
		var r DriftRebase
		if err := json.Unmarshal([]byte(doc.Content), &r); err != nil {
			return nil, fmt.Errorf("%s revision %d: %w", doc.Path, doc.Revision, err)
		}
		if len(r.Conflicts) == 0 || r.Verdict == nil || r.Verdict.Decision != "satisfactory" {
			continue
		}
		approved[r.Drift] = r.Conflicts
	}
	drifts := make([]int, 0, len(approved))
	for k := range approved {
		drifts = append(drifts, k)
	}
	slices.Sort(drifts)
	var notes []string
	for _, k := range drifts {
		notes = append(notes, fmt.Sprintf("Drift rebase %d resolved a conflict with upstream in %s, approved by the drift reviewer; treat that change as the drift rebase's, not as outside this workstream's scope.", k, strings.Join(approved[k], ", ")))
	}
	return notes, nil
}

// Skip records that drift rebase k changed nothing, and why.
func (d Drifter) Skip(ctx context.Context, stream config.WorkstreamID, k int, operation, why string) (coreadapter.OperationResult, error) {
	state, err := d.repository.Workflow(stream, DriftSubject)
	if err != nil {
		return coreadapter.OperationResult{}, err
	}
	transition, _ := DriftIDs(k)
	reason := fmt.Sprintf("drift rebase %d changed nothing: %s", k, why)
	tx := trace.Transaction{ExpectedVersion: state.Version, Transition: codeDefault(trace.Transition{Header: d.header(transition+"-"+DriftSkipped, stream, "", operation, d.s.Now()), Subject: DriftSubject, From: state.Value, To: fmt.Sprintf("%s-%d", DriftSkipped, k), Reason: reason})}
	if _, err := d.repository.Transact(ctx, tx); err != nil {
		if errors.Is(err, trace.ErrConflict) {
			if recorded, outcomeErr := d.Outcome(stream, k); outcomeErr == nil && recorded != nil {
				return *recorded, nil
			}
		}
		return coreadapter.OperationResult{}, err
	}
	return coreadapter.OperationResult{Outcome: "succeeded", Evidence: reason}, nil
}

func (d Drifter) driftBase(ctx context.Context, operation string, stream config.WorkstreamID, in DriftInput) (seal.Base, *coreadapter.OperationResult, error) {
	previous, found, err := d.Latest(stream, in.Drift)
	if err != nil {
		return seal.Base{}, nil, err
	}
	if found && (previous.Outcome == DriftCarrying || previous.Outcome == DriftReplayed || Resolving(previous.Outcome)) {
		return seal.Base{}, nil, nil
	}
	if reason, err := d.Eligible(stream); err != nil {
		return seal.Base{}, nil, err
	} else if reason != "" {
		result, err := d.Skip(ctx, stream, in.Drift, operation, reason)
		return seal.Base{}, &result, err
	}
	g, err := featureWorkspaces(d.cfg, d.repository).Of(stream)
	if err != nil {
		return seal.Base{}, nil, err
	}
	if _, exists, err := g.Branch(ctx, featureBranch(stream)); err != nil {
		return seal.Base{}, nil, err
	} else if !exists {
		result, err := d.Skip(ctx, stream, in.Drift, operation, fmt.Sprintf("the clone has no feature branch %s", featureBranch(stream)))
		return seal.Base{}, &result, err
	}
	feature, err := d.repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return seal.Base{}, nil, err
	}
	if feature.Value == DeliveredState {
		publication, _, err := currentOwnPublication(d.repository, stream)
		if err != nil {
			return seal.Base{}, nil, err
		}
		if !pulls.Credentialed(d.s.Options.PullRequests) {
			return seal.Base{}, nil, errNoPullRequestCredential
		}
		found, err := d.s.Options.PullRequests.Find(ctx, publication.Upstream, publication.Fork, publication.Branch)
		if err != nil {
			return seal.Base{}, nil, err
		}
		open := false
		for _, pr := range found {
			if pr.Number != publication.PullRequest {
				continue
			}
			reconciled, err := d.s.reconcileOwnPullRequest(ctx, d.repository, stream, publication, &pr)
			if err != nil {
				return seal.Base{}, nil, err
			}
			open = reconciled.Disposition == delivery.OwnPullRequestOpen
			break
		}
		if !open {
			result, err := d.Skip(ctx, stream, in.Drift, operation, "the delivered pull request is no longer open")
			return seal.Base{}, &result, err
		}
	}
	_, _, found, err = seal.Latest(d.repository, stream)
	if err != nil {
		return seal.Base{}, nil, err
	}
	if !found {
		return seal.Base{}, nil, fmt.Errorf("workstream %s has no seal", stream)
	}
	selected, err := d.s.ResolveBase(ctx, d.cfg, d.repository, stream, g)
	if err != nil {
		return seal.Base{}, nil, err
	}
	return selected, nil, nil
}
