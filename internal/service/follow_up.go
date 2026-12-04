package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/trace"
)

const followUpTool = "follow_up"
const followUpFamily = "manager-watch"
const stallTurnRule = "You may finish when the outstanding decision has an outcome. The service reassesses deterministically; another agent turn requires fresh actionable evidence."

var followUpActor = trace.Actor{Kind: "service", ID: "follow-up"}

const (
	followUpPending   = "pending"
	followUpFired     = "fired"
	followUpCancelled = "cancelled"
	followUpObsolete  = "obsolete"
)

type followUp struct {
	ID              string               `json:"id"`
	Workstream      config.WorkstreamID  `json:"workstream,omitempty"`
	Reason          string               `json:"reason"`
	ScheduledAt     time.Time            `json:"scheduled_at"`
	Due             time.Time            `json:"due"`
	By              string               `json:"by"`
	Turn            string               `json:"turn"`
	State           string               `json:"state"`
	FiredTurn       string               `json:"fired_turn,omitempty"`
	Replaces        string               `json:"replaces,omitempty"`
	Refires         int                  `json:"refires,omitempty"`
	Condition       *watchCondition      `json:"condition,omitempty"`
	Decision        watchDecision        `json:"decision,omitzero"`
	Baseline        []admission.Evidence `json:"baseline,omitempty"`
	DecisionVersion uint64               `json:"decision_version,omitempty"`
	Generation      int                  `json:"generation,omitempty"`
	Assessment      admission.Assessment `json:"assessment,omitzero"`
	Delivery        admission.Reference  `json:"delivery,omitzero"`
	Explanation     string               `json:"explanation,omitempty"`
}

type followUpRecords struct {
	latest   map[string]followUp
	revision map[string]int
}

func followUpID(thread string, named config.WorkstreamID) string {
	sum := sha256.Sum256([]byte(thread + "\n" + string(named)))
	return "follow-up-" + hex.EncodeToString(sum[:])
}

func readFollowUps(r *trace.Repository, stream config.WorkstreamID) (followUpRecords, error) {
	out := followUpRecords{latest: map[string]followUp{}, revision: map[string]int{}}
	docs, err := trace.Documents(r, stream, false)
	if err != nil {
		return out, err
	}
	for _, d := range docs {
		if !strings.HasPrefix(d.Path, "follow-ups/") || strings.HasPrefix(d.ID, "follow-up-acted-") {
			continue
		}
		var f followUp
		if err := json.Unmarshal([]byte(d.Content), &f); err != nil {
			return out, err
		}
		if d.Revision > out.revision[d.ID] {
			out.latest[d.ID], out.revision[d.ID] = f, d.Revision
		}
	}
	return out, nil
}

func (f followUpRecords) pending() []followUp {
	var out []followUp
	for _, x := range f.latest {
		if x.State == followUpPending {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Due.Equal(out[j].Due) {
			return out[i].ID < out[j].ID
		}
		return out[i].Due.Before(out[j].Due)
	})
	return out
}

func recordFollowUp(ctx context.Context, r *trace.Repository, stream config.WorkstreamID, revision int, f followUp, actor trace.Actor, cause string, at time.Time) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	doc := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: f.ID, Revision: revision, Project: r.Project(), Workstream: stream, At: at, Actor: actor, Cause: cause}, Path: "follow-ups/" + f.ID + ".json", Content: string(data) + "\n"}
	return r.RecordDocuments(ctx, []trace.Document{doc})
}

const watchAlternatives = "Supported conditions: task_result with agent and turn; blocker_removed with blocker {kind: unit or question, id}; outcome_missing with unit, expected: merged, and an RFC3339 deadline within 24h. A decision is {kind: resolve_contested, id: unit} or {kind: answer_question, id: question}. Use action: cancel to cancel the member's watch. Observations never promise a timed turn."

func newFollowUpTool(r *trace.Repository, scope coreadapter.Scope, now func() time.Time) coreadapter.Tool {
	return coreadapter.Tool{Name: followUpTool, Effect: coreadapter.ToolMemory,
		Description: "Observe a structured condition for an outstanding manager decision. One watch per member; registration replaces it. workstream must share this manager; omit for this conversation's member. False and unknown conditions stay quiet. Automatically handled results settle quietly. " + watchAlternatives,
		InputSchema: json.RawMessage(watchSchema),
		Handle: func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if err := r.ActiveTurn(scope); err != nil {
				return nil, err
			}
			if scope.Role != trace.Manager {
				return nil, errors.New("follow_up is granted to the manager only")
			}
			var in struct {
				Action     string              `json:"action"`
				Workstream config.WorkstreamID `json:"workstream"`
				Condition  *watchCondition     `json:"condition"`
				Decision   watchDecision       `json:"decision"`
			}
			refuse := func(why string) (json.RawMessage, error) { return priorityRefusal(why + ". " + watchAlternatives) }
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil {
				return refuse(err.Error())
			}
			if err := d.Decode(new(any)); err != io.EOF {
				return refuse("supply one object")
			}
			if in.Action != "" && in.Action != "watch" && in.Action != "cancel" {
				return refuse("action must be watch or cancel")
			}
			target, stream, why, err := managerMember(r, scope, in.Workstream)
			if err != nil {
				return nil, err
			}
			if why != "" {
				return refuse(why)
			}
			host := config.WorkstreamID(scope.Workstream)
			recs, err := readFollowUps(r, host)
			if err != nil {
				return nil, err
			}
			id := followUpID(scope.Thread, stream)
			prior, exists := recs.latest[id]
			at := now()
			actor := trace.Actor{Kind: "agent", ID: scope.Thread}
			if in.Action == "cancel" {
				if in.Condition != nil || in.Decision != (watchDecision{}) {
					return refuse("cancel accepts only workstream")
				}
				if exists && (prior.State == followUpPending || prior.State == followUpFired) {
					prior.State, prior.Explanation = followUpCancelled, "explicitly cancelled by manager"
					if err := recordFollowUp(ctx, r, host, recs.revision[id]+1, prior, actor, scope.Turn, at); err != nil {
						return nil, err
					}
					if err := settleWatchDelivery(ctx, r, host, prior, at); err != nil {
						return nil, err
					}
				}
				return json.Marshal(map[string]any{"recorded": true, "state": followUpCancelled, "watch": id})
			}
			if in.Condition == nil {
				return refuse("condition is required")
			}
			baseline, version, err := validateWatch(target, stream, *in.Condition, in.Decision, at)
			if err != nil {
				return refuse(err.Error())
			}
			x := followUp{ID: id, Workstream: stream, Reason: in.Decision.Kind + " " + in.Decision.ID, ScheduledAt: at, Due: at, By: trace.ManagerKey, Turn: scope.Turn, State: followUpPending, Condition: in.Condition, Decision: in.Decision, Baseline: baseline, DecisionVersion: version, Generation: recs.revision[id] + 1}
			if exists {
				x.Replaces = prior.Reason
			}
			if err := recordFollowUp(ctx, r, host, recs.revision[id]+1, x, actor, scope.Turn, at); err != nil {
				return nil, err
			}
			if exists && prior.Delivery != (admission.Reference{}) {
				prior.State, prior.Explanation = followUpObsolete, "replaced by another watch"
				if err := settleWatchDelivery(ctx, r, host, prior, at); err != nil {
					return nil, err
				}
			}
			return json.Marshal(map[string]any{"recorded": true, "watch": id, "state": x.State, "condition": x.Condition, "decision": x.Decision, "next_observation": x.Due, "replaced": x.Replaces})
		}}
}

func renderFollowUps(r *trace.Repository, host config.WorkstreamID) (string, error) {
	recs, err := readFollowUps(r, host)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString("\n## Pending watches\nDeterministic observation; a deadline alone never starts a manager turn.\n")
	if len(recs.pending()) == 0 {
		out.WriteString("None.\n")
	}
	for _, x := range recs.pending() {
		if x.Condition == nil {
			fmt.Fprintf(&out, "- %s: legacy record awaiting deterministic settlement.\n", x.ID)
			continue
		}
		data, _ := json.Marshal(x.Condition)
		fmt.Fprintf(&out, "- %s, member %s: %s; decision %s %s. Next observation %s; %s: %s\n", x.ID, x.Workstream, data, x.Decision.Kind, x.Decision.ID, x.Due.UTC().Format(time.RFC3339), x.Assessment.Disposition, x.Assessment.Explanation)
	}
	return out.String(), nil
}

type followUps struct {
	now      func() time.Time
	profile  func() (coreadapter.Profile, error)
	system   func(context.Context, *trace.Repository, config.WorkstreamID) (string, string, error)
	archived func(string) (runtime.Archive, bool)
}

func (f followUps) port(r *trace.Repository, host config.WorkstreamID) TaskAdmission {
	return TaskAdmission{Store: r, Now: f.now, Resolve: func(ctx context.Context, t admission.Task) admission.Assessment { return f.resolve(ctx, r, host, t) }}
}

func (f followUps) pass(ctx context.Context, r *trace.Repository, streams []config.WorkstreamID) error {
	var failed []error
	for _, host := range streams {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := f.stream(ctx, r, host); err != nil {
			failed = append(failed, fmt.Errorf("watches of %s: %w", host, err))
		}
	}
	return errors.Join(failed...)
}

func (f followUps) stream(ctx context.Context, r *trace.Repository, host config.WorkstreamID) error {
	th, err := r.Thread(host, trace.Manager)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	recs, err := readFollowUps(r, host)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(recs.latest))
	for id := range recs.latest {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var failed []error
	for _, id := range ids {
		x := recs.latest[id]
		if x.State == followUpCancelled || x.State == followUpObsolete {
			if err := settleWatchDelivery(ctx, r, host, x, f.now()); err != nil {
				failed = append(failed, err)
			}
			continue
		}
		if x.State != followUpPending && x.State != followUpFired {
			continue
		}
		if err := f.observe(ctx, r, host, th, x, recs.revision[id]); err != nil && !errors.Is(err, trace.ErrConflict) {
			failed = append(failed, fmt.Errorf("watch %s: %w", id, err))
		}
	}
	return errors.Join(failed...)
}

func (f followUps) observe(ctx context.Context, r *trace.Repository, host config.WorkstreamID, th trace.Thread, x followUp, revision int) error {
	now := f.now()
	if x.Condition == nil {
		x.State, x.Explanation = followUpObsolete, "legacy prose does not identify a safe structured condition and outstanding decision; ordinary workflow and stall assessment continue"
		if err := recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now); err != nil {
			return err
		}
		return nil
	}
	decisionVersion := x.DecisionVersion
	observed := f.assess(ctx, r, host, &x).Normalize(now)
	if x.DecisionVersion == decisionVersion && now.Before(x.Due) && observed.Disposition == x.Assessment.Disposition && observed.Explanation == x.Assessment.Explanation && slices.Equal(observed.Evidence, x.Assessment.Evidence) {
		return nil
	}
	x.Assessment, x.Due = observed, observed.NextObservation
	if observed.Disposition == admission.Obsolete {
		x.State, x.Explanation = followUpObsolete, observed.Explanation
		if err := recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now); err != nil {
			return err
		}
		return settleWatchDelivery(ctx, r, host, x, now)
	}
	if observed.Disposition != admission.Actionable {
		return recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now)
	}
	if x.DecisionVersion != decisionVersion {
		if err := recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now); err != nil {
			return err
		}
		revision++
	}
	if x.Delivery != (admission.Reference{}) {
		delivery, err := r.TaskDelivery(x.Delivery)
		if err != nil {
			return err
		}
		if slices.Equal(observed.Evidence, delivery.Task.Evidence) {
			_, err := f.port(r, host).Enqueue(ctx, x.Delivery)
			var blocked *admission.Blocked
			if errors.As(err, &blocked) {
				return nil
			}
			return err
		}
		prior := x
		prior.Explanation = "relevant evidence superseded the queued delivery"
		if err := settleWatchDelivery(ctx, r, host, prior, now); err != nil {
			return err
		}
		x.Delivery = admission.Reference{}
	}
	profile, err := f.profile()
	if err != nil {
		return err
	}
	system, turnContext := "", ""
	if f.system != nil {
		system, turnContext, err = f.system(ctx, r, host)
		if errors.Is(err, trace.ErrNoLiveWorkgroupContext) {
			x.State, x.Explanation = followUpObsolete, err.Error()
			if err := recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now); err != nil {
				return err
			}
			return settleWatchDelivery(ctx, r, host, x, now)
		}
		if err != nil {
			return err
		}
	}
	task := watchTask(r, host, x, observed)
	delivered, err := watchDecisionDelivered(r, host, x.Turn, task)
	if err != nil {
		return err
	}
	if delivered {
		x.State, x.Explanation = followUpObsolete, "this decision on unchanged evidence already has an execution; registration does not reset delivery or retry bounds"
		return recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now)
	}
	condition, _ := json.Marshal(x.Condition)
	evidence, _ := json.Marshal(observed.Evidence)
	prompt := fmt.Sprintf("Satisfied watch: %s. Member: %s. Originating turn: %s.\nLive evidence: %s\n%s\nRequired decision: %s %s.\n%s", condition, x.Workstream, x.Turn, evidence, observed.Explanation, x.Decision.Kind, x.Decision.ID, stallTurnRule)
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, Revision: 1, Project: r.Project(), Workstream: host, At: now, Actor: followUpActor, Cause: x.Turn}, AgentID: trace.Manager, ThreadID: th.Identity.ThreadID, Profile: profile, SystemPrompt: system, Context: turnContext, Prompt: prompt}
	port := f.port(r, host)
	delivery, err := port.Reserve(ctx, task, req)
	if err != nil {
		var blocked *admission.Blocked
		if errors.As(err, &blocked) {
			return nil
		}
		return err
	}
	if _, err := port.Enqueue(ctx, delivery.Reference); err != nil {
		var blocked *admission.Blocked
		if errors.As(err, &blocked) {
			return nil
		}
		return err
	}
	x.State, x.FiredTurn, x.Delivery = followUpFired, delivery.Request.TurnID, delivery.Reference
	return recordFollowUp(ctx, r, host, revision+1, x, followUpActor, x.Turn, now)
}

func watchTask(r *trace.Repository, host config.WorkstreamID, x followUp, a admission.Assessment) admission.Task {
	return admission.Task{Family: followUpFamily, Key: fmt.Sprintf("%s/%s/watch-%d", x.Decision.Kind, x.Decision.ID, x.Generation), Target: admission.Target{Project: string(r.Project()), Workstream: string(host), Member: string(x.Workstream), Kind: x.Decision.Kind, ID: x.Decision.ID}, Cause: fmt.Sprintf("%s/%d", x.ID, x.Generation), Decision: x.Decision.Kind + " " + x.Decision.ID, Evidence: a.Evidence}
}

func watchDecisionDelivered(r *trace.Repository, host config.WorkstreamID, origin string, task admission.Task) (bool, error) {
	deliveries, err := r.TaskDeliveries(host)
	if err != nil {
		return false, err
	}
	th, err := r.Thread(host, trace.Manager)
	if err != nil {
		return false, err
	}
	registered := slices.IndexFunc(th.Turns, func(q trace.QueuedTurn) bool { return q.Request.TurnID == origin })
	for _, delivery := range deliveries {
		notification := sameManagerDecision(task, delivery.Task)
		if delivery.Reference.Delivery == task.Identity() || !notification && (delivery.Task.Family != followUpFamily || delivery.Task.Target != task.Target || delivery.Task.Decision != task.Decision || !slices.Equal(delivery.Task.Evidence, task.Evidence)) {
			continue
		}
		for i, q := range th.Turns {
			if q.Request.Task != delivery.Reference || notification && i <= registered {
				continue
			}
			if q.Response != nil {
				return true, nil
			}
			if notification && q.CompletedAt.IsZero() {
				return true, nil
			}
			if slices.ContainsFunc(q.Attempts, func(a trace.TurnAttempt) bool { return a.Admission == nil }) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (f followUps) resolve(ctx context.Context, r *trace.Repository, host config.WorkstreamID, t admission.Task) admission.Assessment {
	recs, err := readFollowUps(r, host)
	if err != nil {
		return admission.Assessment{Disposition: admission.Unknown, Explanation: err.Error()}
	}
	for _, x := range recs.latest {
		if t.Cause != fmt.Sprintf("%s/%d", x.ID, x.Generation) {
			continue
		}
		if x.State != followUpPending && x.State != followUpFired {
			return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "watch was cancelled or replaced"}
		}
		return f.assess(ctx, r, host, &x)
	}
	return admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: "watch was replaced or retired"}
}

func settleWatchDelivery(ctx context.Context, r *trace.Repository, host config.WorkstreamID, x followUp, at time.Time) error {
	if x.Delivery == (admission.Reference{}) {

		deliveries, err := r.TaskDeliveries(host)
		if err != nil {
			return err
		}
		for _, delivery := range deliveries {
			if delivery.Task.Family != followUpFamily || delivery.Task.Cause != fmt.Sprintf("%s/%d", x.ID, x.Generation) {
				continue
			}
			x.Delivery, x.FiredTurn = delivery.Reference, delivery.Request.TurnID
			if err := settleWatchDelivery(ctx, r, host, x, at); err != nil {
				return err
			}
		}
		return nil
	}
	a := admission.Assessment{Disposition: admission.Obsolete, Complete: true, Explanation: x.Explanation}
	if err := r.RecordTaskObservation(ctx, x.Delivery, a, at); err != nil {
		return err
	}
	return nil
}

const followUpPrompt = "You are the manager for workstream %s. A structured watch found a condition requiring your outstanding decision. The prompt identifies its live evidence and required decision."

const followUpEvery = 5 * time.Second

func (p *conversationPath) followUps(ctx context.Context, repository *trace.Repository) error {
	if p.followUpRan == nil {
		p.followUpRan = map[*trace.Repository]time.Time{}
	}
	if last, ok := p.followUpRan[repository]; ok && p.s.now().Sub(last) < followUpEvery {
		return nil
	}
	p.followUpRan[repository] = p.s.now()
	var streams []config.WorkstreamID
	var err error
	if repository != p.repository {
		streams, err = p.streams(repository)
	} else {
		streams, err = intake.NonSessionWorkstreams(repository)
	}
	if err != nil {
		return err
	}
	s := p.s
	cfg := s.current()
	f := followUps{now: s.now, system: s.followUpSystem, archived: s.archivedWorkstream,
		profile: func() (coreadapter.Profile, error) {
			_, profile, err := s.managerOverride(cfg)
			return profile, err
		}}
	return f.pass(ctx, repository, streams)
}

func (s *Service) followUpSystem(ctx context.Context, target *trace.Repository, host config.WorkstreamID) (string, string, error) {
	bundle, err := target.ProjectFor(host)
	if err != nil {
		return "", "", err
	}
	context, err := managerContext(ctx, s.Context(), target, func() {}, bundle.Project(), host)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf(followUpPrompt, host) + "\n\n" + managerGuidance(), context, nil
}
