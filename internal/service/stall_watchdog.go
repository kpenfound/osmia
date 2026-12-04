package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kb"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

var stallActor = trace.Actor{Kind: "service", ID: "stall-watchdog"}

type stallClocks struct {
	mu        sync.Mutex
	ran       map[config.ProjectID]time.Time
	scans     map[config.ProjectID]stallScan
	confirmed map[string]stallConfirmation
}

const stallCheckEvery = time.Minute

func (c *stallClocks) due(project config.ProjectID, now time.Time, every time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ran == nil {
		c.ran = map[config.ProjectID]time.Time{}
	}
	last, ok := c.ran[project]
	if !ok {
		c.ran[project] = now
		return false
	}
	if now.Sub(last) < every && !now.Before(last) {
		return false
	}
	c.ran[project] = now
	return true
}

type stallWatch struct {
	s          *Service
	cfg        *config.Config
	repository *trace.Repository
	submit     func(router.Exit) bool
}

func (w stallWatch) Run(ctx context.Context) error {
	if w.cfg.StallWindow() <= 0 {
		w.s.stalls.reset(w.repository.Project())
		return nil
	}
	if !w.s.stalls.due(w.repository.Project(), time.Now(), stallCheckEvery) {
		return nil
	}
	if err := w.Pass(ctx); err != nil && ctx.Err() == nil {
		w.s.log().Warn("the stall watchdog could not read the project", "project", string(w.repository.Project()), "error", err.Error())
	}
	return nil
}

func (w stallWatch) Pass(ctx context.Context) error {
	project, now := w.repository.Project(), w.s.now()
	if w.cfg.StallWindow() <= 0 {
		w.s.stalls.reset(project)
		return nil
	}
	if !w.s.stalls.begin(project, now) {
		return nil
	}
	p, err := w.snapshot(ctx)
	if err != nil || p == nil {
		w.s.stalls.finish(project, now, nil)
		return err
	}
	confirmed := w.s.stalls.finish(project, now, p.observations)
	for _, observation := range confirmed {
		if !w.s.stalls.contains(observation.task) {
			continue
		}
		if err := observation.deliver(ctx); err != nil {
			w.s.stalls.reset(project)
			return err
		}
	}
	return nil
}

func (w stallWatch) snapshot(ctx context.Context) (*stallPass, error) {
	after := w.cfg.StallWindow()
	if after <= 0 {
		return nil, nil
	}
	streams, err := intake.NonSessionWorkstreams(w.repository)
	if err != nil {
		return nil, err
	}
	statuses, err := w.repository.Statuses()
	if err != nil {
		return nil, err
	}
	escalations, err := w.repository.Inbox()
	if err != nil {
		return nil, err
	}
	p := &stallPass{observations: map[string]stallObservation{}, statuses: statuses, escalations: escalations, after: after, now: w.s.now()}
	var failed []error
	for _, stream := range streams {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(statuses, func(s trace.WorkstreamStatus) bool { return s.Workstream == stream })
		if i < 0 {
			failed = append(failed, fmt.Errorf("missing status for %s", stream))
			continue
		}
		if err := w.workstream(ctx, p, statuses[i]); err != nil {
			failed = append(failed, fmt.Errorf("workstream %s: %w", stream, err))
		}
		if err := w.changes(ctx, p, stream); err != nil {
			failed = append(failed, fmt.Errorf("workgroup changes of %s: %w", stream, err))
		}
	}
	if err := w.crossRepoChanges(ctx, p, streams); err != nil {
		failed = append(failed, err)
	}
	return p, errors.Join(failed...)
}

type stallPass struct {
	observations map[string]stallObservation
	statuses     []trace.WorkstreamStatus
	escalations  []trace.InboxEntry
	after        time.Duration
	now          time.Time
}

func stallKey(project config.ProjectID, stream config.WorkstreamID, unit string) string {
	return fmt.Sprintf("%s/%s/%s", project, stream, unit)
}

type stallReading struct {
	feature    trace.WorkflowState
	created    time.Time
	progress   stallProgress
	routeWait  map[string]bool
	live       map[string]time.Time
	done       map[string]time.Time
	completed  map[string][]admission.Evidence
	threads    map[string][]trace.Thread
	ownerWork  bool
	card       bool
	unitsHeld  bool
	unitCards  map[string]bool
	groupCard  bool
	paused     bool
	waiting    bool
	capacity   bool
	reserved   bool
	amendments map[string]bool
	work       map[string]scheduler.WorkObservation
	deliveries map[string]string
}

func (r stallReading) streamQuiet() scheduler.Quiet {
	since := latest(r.created, r.progress.stream, latestOf(r.done))
	return scheduler.Quiet{Since: since, Card: r.card || len(r.unitCards) > 0, Paused: r.paused, Turn: r.live[""], Waiting: r.waiting}
}

func (w stallWatch) read(ctx context.Context, p *stallPass, status trace.WorkstreamStatus, feature trace.WorkflowState) (stallReading, error) {
	stream := status.Workstream
	r := stallReading{feature: feature, created: status.CreatedAt}
	var err error
	if r.progress, err = readStallProgress(w.repository, stream); err != nil {
		return r, err
	}
	if err := w.readHolds(&r, stream); err != nil {
		return r, err
	}
	if err := w.readTurns(ctx, &r, stream); err != nil {
		return r, err
	}
	if err := w.readCards(ctx, &r, status, p.escalations); err != nil {
		return r, err
	}
	if err := w.readWaits(&r, stream); err != nil {
		return r, err
	}
	if err := w.readOperations(&r, stream); err != nil {
		return r, err
	}
	if w.s.store != nil {
		st, _ := w.s.effective()
		_, r.paused = scheduler.Pausing(st.Pauses, w.repository.Project(), stream)
	}
	return r, nil
}

func (w stallWatch) workstream(ctx context.Context, p *stallPass, status trace.WorkstreamStatus) error {
	stream := status.Workstream
	feature, err := w.repository.Workflow(stream, trace.FeatureSubject)
	if err != nil {
		return err
	}
	if feature.Value == "" || intake.Finished(feature.Value) {
		return nil
	}
	r, err := w.read(ctx, p, status, feature)
	if err != nil {
		return err
	}
	now, after := p.now, p.after

	q := r.streamQuiet()
	raw, err := w.repository.RawWorkflow(stream, trace.FeatureSubject)
	if err != nil {
		return err
	}
	if feature.Value != BuildingState && feature.Value != AssembledState {
		return w.assess(ctx, p, stream, "", raw, q, q.Since, r, now, after)
	}
	states, err := w.repository.WorkflowStates(stream)
	if err != nil {
		return err
	}
	deps := map[string][]string{}
	current, err := execution.ReadCurrentPlan(w.repository, stream)
	if err != nil {
		return err
	}
	var graph plan.Plan
	sealed := false
	if b, ok, err := (&masons{s: w.s, cfg: w.cfg, repository: w.repository}).read(stream); err != nil {
		return err
	} else if ok {
		graph, sealed = b.Plan(), true
		for _, u := range b.Plan().Units {
			deps[u.ID] = u.DependsOn
		}
	}
	merged := func(id string) bool { return states[trace.UnitSubject(id)].Value == UnitMerged }
	units := make([]string, 0, len(states))
	for subject := range states {
		if unit, ok := r.progress.unitOf(subject); ok && states[subject].Value != UnitRemoved && current.Membership(unit) != execution.PlanAbsent {
			units = append(units, unit)
		}
	}
	readyWait := map[string]bool{}
	var inFlight []string
	implementing := 0
	var entities kb.Map
	mapped := false
	for _, unit := range units {
		state := states[trace.UnitSubject(unit)]
		if state.Value == UnitImplementing {
			implementing++
		}
		if state.Value == UnitImplementing || state.Value == UnitWaiting {
			inFlight = append(inFlight, unit)
		}
	}
	for _, unit := range units {
		state := states[trace.UnitSubject(unit)]
		if state.Value != UnitReady && state.Value != UnitPlanned {
			continue
		}
		if !sealed {
			return fmt.Errorf("unit %s has no sealed dispatch authority", unit)
		}
		if !mapped {
			var err error
			entities, err = kb.Load(w.repository)
			if err != nil {
				return err
			}
			mapped = true
		}
		decision, err := plan.DecideStart(graph, entities, unit, inFlight)
		if err != nil {
			return err
		}
		readyWait[unit] = !decision.CanStart
		r.capacity, r.reserved = w.s.pool.WorkWait(w.repository.Project(), stream, "mason", &w.cfg.Capacity)
		r.capacity = r.capacity || implementing >= w.cfg.Project.Capacity.PerWorkstream
		work := r.work[unit]
		work.Capacity = r.capacity
		r.work[unit] = work
	}
	if err := w.assess(ctx, p, stream, "", raw, q, q.Since, r, now, after); err != nil {
		return err
	}

	slices.Sort(units)
	for _, unit := range units {
		state := states[trace.UnitSubject(unit)]
		if state.Value == "" || state.Value == UnitMerged {
			continue
		}
		since := latest(r.created, r.progress.units[unit], r.progress.owner, r.done[unit])
		waiting := r.waiting || r.amendments[unit] || readyWait[unit]
		if state.Value == UnitPlanned {
			waiting = waiting || slices.ContainsFunc(deps[unit], func(id string) bool { return !merged(id) })
		}
		turn := r.live[unit]
		if state.Value == UnitReady {
			turn = latest(turn, r.live[""])
		}
		q := scheduler.Quiet{Since: since, Card: r.unitsHeld || r.unitCards[unit], Paused: r.paused, Turn: turn, Waiting: waiting}
		if err := w.assess(ctx, p, stream, unit, state, q, since, r, now, after); err != nil {
			return err
		}
	}
	return nil
}

func (w stallWatch) assess(ctx context.Context, p *stallPass, stream config.WorkstreamID, unit string, state trace.WorkflowState, q scheduler.Quiet, identity time.Time, r stallReading, now time.Time, after time.Duration) error {
	work := r.work[unit]
	if unit == "" {
		work.Capacity, work.Reserved = r.capacity, r.reserved
	}
	work.Complete, work.Owner, work.Paused, work.Dependency, work.External = true, q.Card || r.ownerWork, q.Paused, q.Waiting, r.routeWait[unit] || r.routeWait["*"]
	work.Threads = r.threads[unit]
	if unit != "" && state.Value == UnitReady {
		work.Threads = r.threads[""]
	}
	if unit != "" && (state.Value == UnitReady || state.Value == UnitPlanned) {
		capacity, reserved := w.s.pool.WorkWait(w.repository.Project(), stream, "mason", &w.cfg.Capacity)
		work.Capacity, work.Reserved = work.Capacity || capacity, work.Reserved || reserved
	}
	task := stallTask(w.repository, stream, unit, state.Value, state.Version, identity)
	task.Evidence = append(task.Evidence, r.completed[unit]...)
	if unit == "" && r.progress.streamRef != "" {
		task.Evidence = append(task.Evidence, admission.Evidence{Ref: "workflow-progress", Version: r.progress.streamRef})
	}
	if r.progress.ownerRef != "" {
		task.Evidence = append(task.Evidence, admission.Evidence{Ref: "owner-progress", Version: r.progress.ownerRef})
	}
	work.Operations = slices.DeleteFunc(slices.Clone(work.Operations), func(o scheduler.ObservedOperation) bool {
		in, err := thread.DecodeTurn(o.Record.Operation)
		return err == nil && r.deliveries[in.Agent+"/"+in.Turn] == task.Identity()
	})
	observed := stallAssessment(work, q.Since, now, after, task.Evidence)
	var exit *router.Exit
	if observed.Disposition == admission.Actionable {
		var err error
		exit, err = w.exit(stream, unit, state, scheduler.Stall{Stalled: true, Quiet: now.Sub(q.Since)}, identity, task.Identity(), r, now)
		if err != nil {
			return err
		}
		if exit == nil {
			return fmt.Errorf("stall exit unavailable for %s", task.Key)
		}
		exit.Task = &task
		exit.Evidence.Facts["stall_identity"] = task.Identity()
		exit.Evidence.Facts["complete_scans"] = 2
	}
	key := stallKey(w.repository.Project(), stream, unit)
	p.observations[key] = stallObservation{task: task, assessment: observed, deliver: func(ctx context.Context) error {
		x := exit
		if rec, err := router.Lookup(w.repository, stream, *x); err != nil {
			return err
		} else if rec != nil && rec.Finished() {
			return w.openRecovery(ctx, stream, unit, state, *rec, now, after)
		}
		submit := w.submit
		if submit == nil {
			submit = func(x router.Exit) bool { return w.s.SubmitExit(x, nil) }
		}
		submit(*x)
		return nil
	}}
	return nil
}

func (w stallWatch) exit(stream config.WorkstreamID, unit string, state trace.WorkflowState, v scheduler.Stall, since time.Time, cause string, r stallReading, now time.Time) (*router.Exit, error) {
	name := "workstream " + string(stream)
	last, what := r.progress.streamAt, r.progress.streamWhat
	if unit != "" {
		name = "unit " + unit
		last, what = r.progress.units[unit], r.progress.unitWhat[unit]
	}
	minutes := int(v.Quiet / time.Minute)
	if what == "" {
		what = "its creation"
	}
	if last.IsZero() {
		last = r.created
	}
	facts := map[string]any{"minutes_quiet": minutes, "state": state.Value, "last_progress": last.UTC().Format(time.RFC3339), "last_progress_was": what, "operations_without_result": len(v.Unresolved)}
	var records []router.Entry
	var failures []string
	for _, o := range v.Unresolved {
		text := fmt.Sprintf("operation %s has no result: %d consecutive failures, latest attempt at %s", o.Action, o.Failures, o.LastAttempt.UTC().Format(time.RFC3339))
		if o.LastFailure != "" {
			text += "; last failure: " + o.LastFailure
			failures = append(failures, fmt.Sprintf("%s: %s", o.Action, o.LastFailure))
		}
		if o.Held == scheduler.HeldByOther {
			text += "; it is held for a reason that is no pause, owner card or dependency wait"
		}
		records = append(records, router.Entry{Kind: "operation", Text: text})
	}
	body := fmt.Sprintf("%s has made no progress for %d minutes (since %s, %s) and nothing explains the quiet: no owner card about it, pause, running or queued turn, operation awaiting reconciliation, dependency or external wait, backoff or existing failure handling.", strings.ToUpper(name[:1])+name[1:], minutes, last.UTC().Format(time.RFC3339), what)
	if len(failures) > 0 {
		body += " Last failure: " + strings.Join(failures, "; ") + "."
	}
	body += " " + stallTurnRule
	evidence := router.Evidence{Facts: facts, Records: records}
	reason := fmt.Sprintf("Stalled: %s made no progress for %d minutes with nothing to explain it", name, minutes)
	if unit == "" {
		x := w.s.lifecycle().StalledExit(w.repository, stream, state, lifecycle.StalledInput{Cause: cause, Actor: stallActor, Notice: body, Reason: reason, Evidence: evidence, At: now})
		return &x, nil
	}
	id := cause
	if len(id) > 120 {
		id = fmt.Sprintf("unit-stalled-%d-%s", state.Version, since.UTC().Format("20060102T150405Z"))
	}
	x, err := w.s.execution().UnitExit(execution.UnitExitInput{
		Repo: w.repository, Stream: stream, Unit: unit, Trigger: execution.TriggerStalled, Cause: cause, State: state,
		Default: execution.TargetWait, Targets: execution.StalledTargets(state.Value), Actor: stallActor, Note: reason,
		Evidence: evidence, ID: id, HeaderCause: cause, Reason: reason, Active: true,
		Events: []trace.Event{trace.Notice(id, trace.ManagerKey, body)},
	})
	if err != nil {
		return nil, err
	}
	return &x, nil
}

func latest(times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if t.After(out) {
			out = t
		}
	}
	return out
}

func latestOf[K comparable](m map[K]time.Time) time.Time {
	var out time.Time
	for _, t := range m {
		if t.After(out) {
			out = t
		}
	}
	return out
}

type stallProgress struct {
	stream     time.Time
	streamAt   time.Time
	streamWhat string
	streamRef  string
	ownerRef   string
	units      map[string]time.Time
	unitWhat   map[string]string
	names      map[string]string
	owner      time.Time
}

func (p stallProgress) unitOf(subject string) (string, bool) {
	if unit, ok := p.names[subject]; ok {
		return unit, true
	}
	if unit, ok := strings.CutPrefix(subject, "unit-"); ok {
		return unit, true
	}
	return "", false
}

func readStallProgress(repository *trace.Repository, stream config.WorkstreamID) (stallProgress, error) {
	records, err := trace.RecordMetadata(repository, stream)
	if err != nil {
		return stallProgress{}, err
	}
	out := stallProgress{units: map[string]time.Time{}, unitWhat: map[string]string{}, names: map[string]string{}}
	mark := func(h trace.Header, why string) {
		at := h.At
		if !at.Before(out.stream) {
			out.stream, out.streamAt, out.streamWhat = at, at, why
			out.streamRef = fmt.Sprintf("%s/%d", h.ID, h.Revision)
		}
	}
	for _, record := range records {
		switch r := record.(type) {
		case trace.Transition:
			if r.Unit != "" && (strings.HasPrefix(r.Subject, "unit-") || strings.HasPrefix(r.Subject, "unit_")) {
				out.names[r.Subject] = r.Unit
			}
			if r.Actor == managerActor || router.IsJournal(r.Subject) {
				continue
			}
			switch {
			case r.Actor.Kind == ownerActor.Kind:
				mark(r.Header, "an owner action")
				if !r.At.Before(out.owner) {
					out.owner = r.At
					out.ownerRef = fmt.Sprintf("%s/%d", r.ID, r.Revision)
				}
			case r.From == r.To:
			case r.Subject == trace.FeatureSubject:
				mark(r.Header, "the workstream moving to "+featureState(r.To))
			case strings.HasPrefix(r.Subject, "unit-") || strings.HasPrefix(r.Subject, "unit_"):
				if !slices.Contains(unitProgress, r.To) {
					continue
				}
				unit, _ := out.unitOf(r.Subject)
				why := fmt.Sprintf("unit %s moving to %s", unit, r.To)
				mark(r.Header, why)
				if !r.At.Before(out.units[unit]) {
					out.units[unit], out.unitWhat[unit] = r.At, why
				}
			case r.Subject == shedSubject, strings.HasPrefix(r.Subject, amendmentSubject("")), r.Subject == finalReviewSubject, r.Subject == publicationSubject:
				mark(r.Header, fmt.Sprintf("%s moving to %s", r.Subject, r.To))
			case r.Subject == loopGuardSubject && strings.HasPrefix(r.To, "released-"):
				mark(r.Header, "the owner resuming it")
			}
		case trace.Document:
			if r.Actor.Kind == ownerActor.Kind && (r.ID == "spec" || r.ID == "plan" || r.ID == "seal") {
				mark(r.Header, "an owner action")
				if !r.At.Before(out.owner) {
					out.owner = r.At
					out.ownerRef = fmt.Sprintf("%s/%d", r.ID, r.Revision)
				}
			}
		case trace.TurnRequest:
			if r.Actor.Kind == ownerActor.Kind {
				mark(r.Header, "an owner message")
				if !r.At.Before(out.owner) {
					out.owner = r.At
					out.ownerRef = fmt.Sprintf("%s/%d", r.ID, r.Revision)
				}
			}
		}
	}
	if out.streamWhat == "" {
		out.streamWhat = "its creation"
	}
	return out, nil
}

func (w stallWatch) readHolds(r *stallReading, stream config.WorkstreamID) error {
	records, err := router.Records(w.repository, stream)
	if err != nil {
		return err
	}
	r.routeWait = map[string]bool{}
	for _, rec := range records {
		switch rec.State {
		case router.StateHeld, router.StateOwner, router.StateRefused, router.StateDecided:
		default:
			continue
		}
		if rec.Trigger == intake.TriggerStalled || rec.Trigger == execution.TriggerStalled {
			continue
		}
		current, err := w.repository.RawWorkflow(stream, rec.Subject)
		if err != nil {
			return err
		}
		if current.Value != rec.From || current.Version != rec.Version {
			continue
		}
		r.routeWait[""] = true
		if rec.Unit != "" {
			r.routeWait[rec.Unit] = true
		} else {
			r.routeWait["*"] = true
		}
	}

	return nil
}

func (w stallWatch) readTurns(ctx context.Context, r *stallReading, stream config.WorkstreamID) error {
	threads, err := w.repository.Threads(stream)
	if err != nil {
		return err
	}
	shared, host, _, close, err := w.s.lifecycle().ManagerRepositoryForRead(ctx, w.repository, stream)
	if err != nil {
		return err
	}
	if shared != w.repository || host != stream {
		additional, err := shared.Threads(host)
		close()
		if err != nil {
			return err
		}
		for _, t := range additional {
			if !ratifiedOrLater(r.feature.Value) || trace.ManagerLike(t.Identity.Role) {
				threads = append(threads, t)
			}
		}
	} else {
		close()
	}

	r.live, r.done = map[string]time.Time{}, map[string]time.Time{}
	r.completed = map[string][]admission.Evidence{}
	r.threads = map[string][]trace.Thread{}
	r.deliveries = map[string]string{}
	for _, t := range threads {
		if trace.ManagerLike(t.Identity.Role) {
			for _, q := range t.Turns {
				r.deliveries[t.Identity.ID+"/"+q.Request.TurnID] = q.Request.Task.Delivery
				if q.CompletedAt.IsZero() && q.Request.Actor.Kind == ownerActor.Kind {
					r.ownerWork = true
				}
			}
			continue
		}
		r.threads[""] = append(r.threads[""], t)
		for _, q := range t.Turns {
			if q.Request.Unit != "" {
				r.threads[q.Request.Unit] = append(r.threads[q.Request.Unit], trace.Thread{Identity: t.Identity, Turns: []trace.QueuedTurn{q}})
			}
			if q.CompletedAt.IsZero() {
				at := turnActivity(q)
				for _, unit := range []string{q.Request.Unit, ""} {
					if at.After(r.live[unit]) {
						r.live[unit] = at
					}
				}
			} else if q.Response != nil && (!q.Response.Result.Cancelled || len(q.Attempts) > 0) && q.CompletedAt.After(r.done[q.Request.Unit]) {
				r.done[q.Request.Unit] = q.CompletedAt
			}
			if !q.CompletedAt.IsZero() && q.Response != nil && (!q.Response.Result.Cancelled || len(q.Attempts) > 0) {
				evidence := admission.Evidence{Ref: "turn/" + q.Request.ID, Version: fmt.Sprintf("%s/%d", q.Response.ID, q.Response.Revision)}
				r.completed[""] = append(r.completed[""], evidence)
				if q.Request.Unit != "" {
					r.completed[q.Request.Unit] = append(r.completed[q.Request.Unit], evidence)
				}
			}

		}
	}
	for unit, at := range r.done {
		if unit != "" && at.After(r.done[""]) {
			r.done[""] = at
		}
	}
	return nil
}

func turnActivity(q trace.QueuedTurn) time.Time {
	at := q.Request.At
	if q.Claim != nil {
		at = latest(at, q.Claim.At)
	}
	for _, a := range q.Attempts {
		at = latest(at, a.At)
	}
	return at
}

func cardHoldsUnits(kind string) bool {
	switch kind {
	case InboxRatification, InboxDrift, InboxBase, InboxLoop:
		return true
	}
	return false
}

func ratifiedOrLater(state string) bool {
	switch state {
	case RatifiedState, BuildingState, AssembledState, DeliveredState:
		return true
	}
	return false
}

func (w stallWatch) readCards(ctx context.Context, r *stallReading, status trace.WorkstreamStatus, escalations []trace.InboxEntry) error {
	r.unitCards = map[string]bool{}
	entries, err := w.s.openDecisions(ctx, w.repository, status)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Unit != "" {
			r.unitCards[e.Unit] = true
			continue
		}
		r.card = true
		if cardHoldsUnits(e.Kind) {
			r.unitsHeld = true
		}
	}
	for _, e := range escalations {
		if e.State != trace.QuestionEscalated || e.Workstream != status.Workstream {
			continue
		}
		unit := false
		for _, q := range e.Questions {
			if q.Asked.Unit != "" {
				r.unitCards[q.Asked.Unit] = true
				unit = true
			}
		}
		if !unit {
			r.card = true
		}
	}
	questions, amendments, err := w.repository.QuestionActions(status.Workstream)
	if err != nil {
		return err
	}
	for _, question := range questions {
		if question.State == trace.QuestionAnswered {
			continue
		}
		if question.Asked.Unit == "" {
			r.card = true
		} else {
			r.unitCards[question.Asked.Unit] = true
		}
	}
	r.amendments = map[string]bool{}
	for _, amendment := range amendments {
		if amendment.Unit == "" {
			continue
		}
		state, err := w.repository.Workflow(status.Workstream, amendmentSubject(amendment.ID))
		if err != nil {
			return err
		}
		switch state.Value {
		case "filed", "drafting", intake.AmendmentWaiting, "proposed", "debating", "heard", "answering", "answered", intake.AmendmentPresented, "approved", "resealed", "unapplied":
			r.amendments[amendment.Unit] = true
		}
	}

	if !ratifiedOrLater(r.feature.Value) {
		asked, err := w.s.intake().GroupApprovalAsked(ctx, w.repository, status.Workstream)
		if err != nil {
			return err
		}
		if asked {
			r.card, r.groupCard = true, true
		}
	}
	return nil
}

func (w stallWatch) readWaits(r *stallReading, stream config.WorkstreamID) error {
	base, err := baseWaiting(w.repository, stream)
	if err != nil {
		return err
	}
	edge, err := edgeWaiting(w.repository, stream)
	if err != nil {
		return err
	}
	approved, err := w.repository.GroupApproved(stream)
	if err != nil {
		return err
	}
	r.waiting = base || (edge && approved)
	return nil
}

func liveDependencyWait(repository *trace.Repository, stream config.WorkstreamID) (bool, error) {
	upstreams, err := liveDependencyUpstreams(repository, stream)
	return len(upstreams) > 0, err
}

func liveDependencyUpstreams(repository *trace.Repository, stream config.WorkstreamID) ([]config.WorkstreamID, error) {
	var out []config.WorkstreamID
	if waiting, err := baseWaiting(repository, stream); err != nil {
		return nil, err
	} else if waiting {
		dependency, err := repository.WorkstreamBase(stream)
		if err != nil {
			return nil, err
		}
		if dependency.Base != "" {
			parent, err := repository.Workflow(dependency.Base, trace.FeatureSubject)
			if err != nil {
				return nil, err
			}
			if parent.Value != AbandonedState {
				out = append(out, dependency.Base)
			}
		}
	}
	waiting, err := edgeWaiting(repository, stream)
	if err != nil || !waiting {
		return out, err
	}
	edges, err := lifecycle.IncomingMergeEdges(repository, stream)
	if err != nil {
		return nil, err
	}
	observed, _, _, err := lifecycle.EdgeObservationAt(repository, stream)
	if err != nil {
		return nil, err
	}
	var live []config.WorkstreamID
	for _, e := range lifecycle.EdgesOfType(edges, trace.EdgeHardBlock) {
		i := slices.IndexFunc(observed.Edges, func(m lifecycle.EdgeMergeStatus) bool { return m.Upstream == e.From && m.Type == e.Type })
		if i >= 0 && observed.Edges[i].Merged {
			continue
		}
		if i >= 0 && (observed.Edges[i].Ended != "" || observed.Edges[i].Integrated != "") {
			return out, nil
		}
		live = append(live, e.From)
	}
	return append(out, live...), nil
}

func (w stallWatch) readOperations(r *stallReading, stream config.WorkstreamID) error {
	records, err := w.repository.Operations(stream)
	if err != nil {
		return err
	}
	r.work = map[string]scheduler.WorkObservation{}
	cause := w.s.holdingCause(w.repository)
	for _, rec := range records {
		if rec.Acknowledged {
			continue
		}

		held := cause(stream, rec.Operation)
		switch {
		case held == scheduler.HeldByDependency && !r.waiting, held == scheduler.HeldByCard && !r.groupCard:
			held = scheduler.HeldByOther
		}
		observed := w.observedOperation(rec, held)
		work := r.work[""]
		work.Operations = append(work.Operations, observed)
		r.work[""] = work
		if unit := operationUnitOf(rec.Operation); unit != "" {
			work := r.work[unit]
			work.Operations = append(work.Operations, observed)
			r.work[unit] = work
		}
	}
	return nil
}

func operationUnitOf(op coreadapter.Operation) string {
	var in struct {
		Unit string `json:"unit"`
	}
	if json.Unmarshal(op.Input, &in) != nil {
		return ""
	}
	return in.Unit
}
