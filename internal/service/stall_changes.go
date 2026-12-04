package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/scheduler"
	"github.com/kpenfound/osmia/internal/trace"
)

const changeSubjectPrefix = "workgroup-change-"

func isChangeSubject(subject string) bool { return strings.HasPrefix(subject, changeSubjectPrefix) }

func changeOfSubject(subject string) (string, bool) {
	id, ok := strings.CutPrefix(subject, changeSubjectPrefix)
	return id, ok && id != ""
}

const changeStateTarget = "failed"

func watchedChange(state string) bool {
	switch state {
	case "drafting", "debating", "answering", "presenting", "approved", "applying", "releasing":
		return true
	}
	return false
}

type changeWatch struct {
	id          string
	what        string
	state       string
	version     uint64
	since       time.Time
	failure     string
	endable     bool
	evidence    string
	application []config.WorkstreamID
}

func (c changeWatch) subject() string { return lifecycle.WorkgroupChangeDocument(c.id) }

type changeJournal struct {
	trace   *trace.Repository
	host    config.WorkstreamID
	at      config.WorkstreamID
	members []trace.CrossRepoMember
}

func (w stallWatch) changes(ctx context.Context, p *stallPass, host config.WorkstreamID) error {
	groups, _, err := trace.Workgroups(w.repository)
	if err != nil {
		return err
	}
	g, ok := trace.WorkgroupOf(groups, host)
	if ok && (len(g.Members) == 0 || g.Members[0] != host) {
		return nil
	}
	members := []trace.CrossRepoMember{{Project: w.repository, Workstream: host}}
	if ok {
		members = nil
		for _, stream := range g.Members {
			members = append(members, trace.CrossRepoMember{Project: w.repository, Workstream: stream})
		}
	}
	return w.journal(ctx, p, changeJournal{trace: w.repository, host: host, at: host, members: members}, func() (config.WorkgroupID, error) { return g.ID, nil })
}

func (w stallWatch) crossRepoChanges(ctx context.Context, p *stallPass, streams []config.WorkstreamID) error {
	seen := map[config.WorkgroupID]bool{}
	var failed []error
	for _, stream := range streams {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, err := w.repository.CrossRepoWorkgroupOf(stream)
		if err != nil {
			failed = append(failed, fmt.Errorf("workgroup of %s: %w", stream, err))
			continue
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if err := w.crossRepoGroupChanges(ctx, p, id, streams); err != nil {
			failed = append(failed, fmt.Errorf("workgroup changes of %s: %w", id, err))
		}
	}
	return errors.Join(failed...)
}

func (w stallWatch) crossRepoGroupChanges(ctx context.Context, p *stallPass, id config.WorkgroupID, streams []config.WorkstreamID) error {
	g, _, err := w.repository.CrossRepoWorkgroup(id)
	if err != nil || len(g.Members) < 2 {
		return err
	}
	leader := w.s.lifecycle().ChangeLeader(g.Members[1:])
	if leader == "" || !slices.Contains(streams, leader) {
		return nil
	}
	wt, err := trace.OpenWorkgroupAuthority(w.s.current().Root, id)
	if err != nil {
		if wt != nil {
			wt.Close()
		}
		return err
	}
	defer wt.Close()
	var members []trace.CrossRepoMember
	for _, stream := range g.Members[1:] {
		repo, err := w.s.lifecycle().ChangeMemberRepository(wt, stream)
		if errors.Is(err, trace.ErrMemberRetired) {
			continue
		}
		if err != nil {
			return err
		}
		members = append(members, trace.CrossRepoMember{Project: repo, Workstream: stream})
	}
	return w.journal(ctx, p, changeJournal{trace: wt, host: g.Members[0], at: leader, members: members}, func() (config.WorkgroupID, error) { return id, nil })
}

func (w stallWatch) journal(ctx context.Context, p *stallPass, j changeJournal, workgroup func() (config.WorkgroupID, error)) error {
	changes, err := lifecycle.ReadChanges(j.trace, j.host)
	if err != nil {
		return err
	}
	moved, err := changeRevisionTimes(j.trace, j.host)
	if err != nil {
		return err
	}
	pending := false
	for _, c := range changes {
		if c.State != "applied" && c.State != "rejected" && c.State != "failed" {
			pending = true
		}
		if !watchedChange(c.State) {
			continue
		}
		watch := changeWatch{id: c.ID, what: "workgroup change " + c.ID, state: c.State, version: uint64(c.Revision), since: moved[lifecycle.WorkgroupChangeDocument(c.ID)], failure: c.Failure, endable: lifecycle.StalledChangeEndable(c.State), evidence: changeEvidence(c)}
		if c.State == "approved" || c.State == "applying" || c.State == "releasing" {
			for _, row := range c.Impact.Streams {
				if c.MemberPending(row.Workstream) {
					watch.application = append(watch.application, row.Workstream)
					if followup := c.Followups[row.Workstream]; followup != "" {
						watch.application = append(watch.application, followup)
					}
				}
			}
		}
		if err := w.change(ctx, p, j, watch); err != nil {
			return err
		}
	}
	if pending {
		return nil
	}
	requests, _, err := trace.ProjectAmendments(j.trace)
	if err != nil || len(requests) == 0 {
		return err
	}
	group, err := workgroup()
	if err != nil || group == "" {
		return err
	}
	for _, r := range requests {
		id := "contract-" + r.ID
		if r.Workgroup != group || slices.ContainsFunc(changes, func(c lifecycle.WorkgroupChange) bool { return c.ID == id }) {
			continue
		}
		watch := changeWatch{id: id, what: fmt.Sprintf("project amendment request %s of workgroup %s", r.ID, group), state: "requested", since: r.At}
		return w.change(ctx, p, j, watch)
	}
	return nil
}

func changeEvidence(c lifecycle.WorkgroupChange) string {
	c.Revision = 0
	data, _ := json.Marshal(c)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func changeRevisionTimes(repository *trace.Repository, host config.WorkstreamID) (map[string]time.Time, error) {
	docs, err := trace.Documents(repository, host, false)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	evidence := map[string]string{}
	revisions := map[string]int{}
	for _, doc := range docs {
		if !strings.HasPrefix(doc.ID, changeSubjectPrefix) || doc.Revision <= revisions[doc.ID] {
			continue
		}
		var change lifecycle.WorkgroupChange
		if err := json.Unmarshal([]byte(doc.Content), &change); err != nil {
			return nil, err
		}
		current := changeEvidence(change)
		if current != evidence[doc.ID] {
			out[doc.ID] = doc.At
		}
		evidence[doc.ID], revisions[doc.ID] = current, doc.Revision
	}
	return out, nil
}

func (w stallWatch) change(ctx context.Context, p *stallPass, j changeJournal, c changeWatch) error {
	threads, done, completed, err := changeTurns(j, c.id)
	if err != nil {
		return err
	}
	work := scheduler.WorkObservation{Complete: true, Threads: threads}
	for _, member := range j.members {
		mw := w
		mw.repository = member.Project
		_, paused := w.s.pausing(member.Project.Project(), member.Workstream)
		work.Paused = work.Paused || paused
		if c.state == "applying" || c.state == "releasing" {
			base, err := baseWaiting(member.Project, member.Workstream)
			if err != nil {
				return err
			}
			edge, err := edgeWaiting(member.Project, member.Workstream)
			if err != nil {
				return err
			}
			work.Dependency = work.Dependency || base || edge
		}
		application := slices.Contains(c.application, member.Workstream)
		if application {
			idle, err := lifecycle.ChangeIdle(member.Project, member.Workstream)
			if err != nil {
				return err
			}
			work.External = work.External || !idle
			turns, at, evidence, err := changeTurns(changeJournal{trace: member.Project, host: member.Workstream}, c.id)
			if err != nil {
				return err
			}
			work.Threads = append(work.Threads, turns...)
			done, completed = latest(done, at), append(completed, evidence...)
		}
		role := "architect"
		if c.state == "debating" {
			role = "committee"
		}
		capacity, reserved := w.s.pool.WorkWait(member.Project.Project(), member.Workstream, role, &w.cfg.Capacity)
		work.Capacity, work.Reserved = work.Capacity || capacity, work.Reserved || reserved

		records, err := member.Project.Operations(member.Workstream)
		if err != nil {
			return err
		}
		for _, record := range records {
			if record.Acknowledged {
				continue
			}
			if application && record.Operation.Action == lifecycle.SealAction {
				work.Operations = append(work.Operations, mw.observedOperation(record, w.s.holdingCause(member.Project)(member.Workstream, record.Operation)))
				continue
			}
			if record.Operation.Action != deltaTurnAction {
				continue
			}
			in, err := lifecycle.DecodeDeltaTurn(record.Operation)
			if err != nil {
				return err
			}
			if in.Change != c.id {
				continue
			}
			work.Operations = append(work.Operations, mw.observedOperation(record, w.s.holdingCause(member.Project)(member.Workstream, record.Operation)))
		}
	}
	identity := latest(c.since, done)
	task := stallTask(j.trace, j.host, "", c.state, c.version, identity)
	task.Evidence = append(task.Evidence, completed...)
	task.Key, task.Target.Kind, task.Target.ID = "change/"+c.id, "workgroup-change", c.id
	task.Cause = string(w.repository.Project()) + "/" + string(j.at)
	ref := lifecycle.WorkgroupChangePath(c.id)
	if c.state == "requested" {
		ref = trace.ProjectAmendmentsPath + "#" + strings.TrimPrefix(c.id, "contract-")
	}
	task.Evidence[0] = admission.Evidence{Ref: ref, Version: c.state + "/" + c.evidence}
	observed := stallAssessment(work, identity, p.now, p.after, task.Evidence)
	key := stallKey(j.trace.Project(), j.host, c.subject())
	p.observations[key] = stallObservation{task: task, assessment: observed, deliver: func(ctx context.Context) error {
		x := w.changeExit(j.at, c, scheduler.Stall{Stalled: true, Quiet: p.now.Sub(identity)}, identity, p.now)
		x.Cause, x.HeaderCause, x.Task = task.Identity(), task.Identity(), &task
		x.Evidence.Facts["stall_identity"] = task.Identity()
		x.Evidence.Facts["complete_scans"] = 2
		x.TransitionID = func(router.Target) string { return task.Identity() }
		if rec, err := router.Lookup(w.repository, j.at, x); err != nil {
			return err
		} else if rec != nil && rec.Finished() {
			return w.openChangeRecovery(ctx, j.at, c, *rec, p.now, p.after)
		}
		submit := w.submit
		if submit == nil {
			submit = func(x router.Exit) bool { return w.s.SubmitExit(x, nil) }
		}
		submit(x)
		return nil
	}}
	return nil
}

func changeTurns(j changeJournal, id string) ([]trace.Thread, time.Time, []admission.Evidence, error) {
	threads, err := j.trace.Threads(j.host)
	if err != nil {
		return nil, time.Time{}, nil, err
	}
	cause := lifecycle.WorkgroupChangeDocument(id)
	var out []trace.Thread
	var completed []admission.Evidence
	var done time.Time
	for _, t := range threads {
		for _, q := range t.Turns {
			if q.Request.Cause != cause {
				continue
			}
			if q.CompletedAt.IsZero() {
				out = append(out, trace.Thread{Identity: t.Identity, Turns: []trace.QueuedTurn{q}})
			} else if q.Response != nil && (!q.Response.Result.Cancelled || len(q.Attempts) > 0) {
				done = latest(done, q.CompletedAt)
				completed = append(completed, admission.Evidence{Ref: "turn/" + q.Request.ID, Version: fmt.Sprintf("%s/%d", q.Response.ID, q.Response.Revision)})
			}
		}
	}
	return out, done, completed, nil
}

func (w stallWatch) changeExit(host config.WorkstreamID, c changeWatch, v scheduler.Stall, since, now time.Time) router.Exit {
	minutes := int(v.Quiet / time.Minute)
	cause := fmt.Sprintf("stalled-%d-%s", c.version, since.UTC().Format("20060102T150405Z"))
	facts := map[string]any{"minutes_quiet": minutes, "state": c.state, "revision": c.version, "last_progress": since.UTC().Format(time.RFC3339), "operations_without_result": len(v.Unresolved)}
	body := fmt.Sprintf("%s has sat %s for %d minutes (since %s) and nothing explains the quiet: no pause, running or queued delta turn or delta turn operation in flight.", strings.ToUpper(c.what[:1])+c.what[1:], c.state, minutes, since.UTC().Format(time.RFC3339))
	if c.failure != "" {
		facts["held"] = c.failure
		body += " It is held: " + c.failure + "."
	}
	var records []router.Entry
	for _, o := range v.Unresolved {
		text := fmt.Sprintf("operation %s has no result: %d consecutive failures, latest attempt at %s", o.Action, o.Failures, o.LastAttempt.UTC().Format(time.RFC3339))
		if o.LastFailure != "" {
			text += "; last failure: " + o.LastFailure
			body += fmt.Sprintf(" Last failure of %s: %s.", o.Action, o.LastFailure)
		}
		records = append(records, router.Entry{Kind: "operation", Text: text})
	}
	reason := fmt.Sprintf("Stalled: %s sat %s for %d minutes with nothing to explain it", c.what, c.state, minutes)
	id := cause
	return router.Exit{
		Repo: w.repository, Project: w.repository.Project(), Workstream: host, Machine: intake.WorkstreamMachine,
		Subject: c.subject(), Trigger: intake.TriggerStalled, Cause: cause, HeaderCause: cause, Actor: stallActor, At: now,
		Default: intake.TargetWait, Targets: []router.Target{intake.ExitTarget(intake.TriggerStalled, router.Target{Name: intake.TargetWait, Stay: true, NoMove: true})},
		Questions: intake.ExitQuestions(intake.TriggerStalled), Evidence: router.Evidence{Facts: facts, Records: records},
		TransitionID: func(router.Target) string { return id },
		Enter: func(context.Context, router.Plan) (router.Effect, error) {
			return router.Effect{Events: []trace.Event{trace.Notice(id+"-"+cause, trace.ManagerKey, body)}, Reason: reason}, nil
		},
	}
}

func (w stallWatch) openChangeRecovery(ctx context.Context, host config.WorkstreamID, c changeWatch, rec router.Record, now time.Time, after time.Duration) error {
	if !c.endable || rec.State == router.StateOwner || rec.State == router.StateStale || rec.State == router.StateDecided {
		return nil
	}
	decided := rec.Decided
	if decided.IsZero() {
		decided = rec.Raised
	}
	if now.Sub(decided) < after {
		return nil
	}
	marks, revisions, _, err := readRecoveryRecords(w.repository, host)
	if err != nil {
		return err
	}
	if _, opened := marks[rec.Occurrence]; opened {
		return nil
	}
	reason := fmt.Sprintf("%s has sat %s and neither Jev nor the manager moved it within a further %d minutes, so ending it as failed, which lets a new change be requested, is yours to approve", c.what, c.state, int(after/time.Minute))
	move := api.RecoveryMove{Occurrence: rec.Occurrence, Machine: rec.Machine, Subject: rec.Subject, From: c.state, Version: c.version, Target: changeStateTarget, Origin: api.RecoveryStall, Reason: reason}
	err = writeRecoveryRecord(ctx, w.repository, host, recoveryRecord{RecoveryMove: move, State: recoveryOpen, Opened: now}, revisions[rec.Occurrence], stallActor, now)
	if errors.Is(err, trace.ErrConflict) {
		return nil
	}
	return err
}

func (s *Service) changeState(repo *trace.Repository, stream config.WorkstreamID, id string) (trace.WorkflowState, error) {
	journal, host := repo, stream
	group, err := repo.CrossRepoWorkgroupOf(stream)
	if err != nil {
		return trace.WorkflowState{}, err
	}
	if group != "" {
		g, _, err := repo.CrossRepoWorkgroup(group)
		if err != nil {
			return trace.WorkflowState{}, err
		}
		if len(g.Members) == 0 {
			return trace.WorkflowState{}, nil
		}
		wt, err := trace.OpenWorkgroupAuthority(s.current().Root, group)
		if err != nil {
			if wt != nil {
				wt.Close()
			}
			return trace.WorkflowState{}, err
		}
		defer wt.Close()
		journal, host = wt, g.Members[0]
	}
	changes, err := lifecycle.ReadChanges(journal, host)
	if err != nil {
		return trace.WorkflowState{}, err
	}
	if i := slices.IndexFunc(changes, func(c lifecycle.WorkgroupChange) bool { return c.ID == id }); i >= 0 {
		return trace.WorkflowState{Value: changes[i].State, Version: uint64(changes[i].Revision)}, nil
	}
	return trace.WorkflowState{}, nil
}
