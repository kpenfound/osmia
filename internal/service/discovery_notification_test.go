package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

const discoveryWork = "Update the dependent fake for the new protocol"

type discoveryNotices struct {
	*followUpKit
	s     *Service
	calls int
	act   func(context.Context, coreadapter.PreparedTurn) error
}

func newDiscoveryNotices(t *testing.T) *discoveryNotices {
	t.Helper()
	k := &discoveryNotices{followUpKit: newFollowUpKit(t)}
	k.s = notificationService(k.followUpKit)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: plan.SpecDocument, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "ratification"}
	fixturekit.Must(t, k.repo.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: plan.SpecPath, Content: fixturekit.ValidSpec}}))
	_, err := k.repo.EnsureManager(context.Background(), k.stream, k.at, serviceActor)
	fixturekit.Must(t, err)
	return k
}

func (k *discoveryNotices) masonRecords(t *testing.T, key, description, criterion string) string {
	t.Helper()
	ctx := context.Background()
	h := trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, Revision: 1, ID: "mason-resume", Project: k.project.ID, Workstream: k.stream, Unit: "resume", At: k.at, Actor: serviceActor, Cause: "test"}
	fixturekit.Must(t, k.repo.CreateThread(ctx, trace.Agent{Header: h, Role: masonRole, ThreadID: "mason-resume"}))
	h.Schema, h.ID = "osmia.trace.turn-request", "mason-request"
	profile, _ := followUpProfile()
	_, err := k.repo.EnqueueTurn(ctx, trace.TurnRequest{Header: h, AgentID: "mason-resume", ThreadID: "mason-resume", TurnID: "implement", Profile: profile, Prompt: "Implement resume"})
	fixturekit.Must(t, err)
	q, err := k.repo.ClaimTurn(ctx, k.stream, "mason-resume", "mason-token", filepath.Join(t.TempDir(), "mason"), k.at)
	fixturekit.Must(t, err)
	scope := coreadapter.Scope{Project: string(k.project.ID), Workstream: string(k.stream), Unit: "resume", Role: masonRole, Thread: "mason-resume", Turn: "implement"}
	input, err := json.Marshal(map[string]string{"key": key, "description": description, "criterion": criterion})
	fixturekit.Must(t, err)
	raw, err := recordDiscovery(k.repo, scope, k.now).Handle(ctx, input)
	fixturekit.Must(t, err)
	var out struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	fixturekit.Must(t, json.Unmarshal(raw, &out))
	if out.ID == "" || out.Revision != 1 {
		t.Fatalf("mason discovery was not recorded: %s", raw)
	}
	h = q.Request.Header
	h.Schema, h.ID = "osmia.trace.turn-response", "mason-response"
	fixturekit.Must(t, k.repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: h, AgentID: "mason-resume", ThreadID: "mason-resume", TurnID: "implement", RequestID: q.Request.ID, RequestRevision: 1, Result: coreadapter.SessionResult{StartedAt: k.at, SessionDirectory: q.Claim.SessionDirectory, Session: coreadapter.BackendSession{Backend: "claude", ID: "mason-session"}, FinalResponse: "Recorded the discovered work."}}))
	fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, "mason-resume", "implement", q.Claim.Token, k.at))
	return out.ID
}

func (k *discoveryNotices) revise(t *testing.T, id string, change func(*workDiscovery), reason string) {
	t.Helper()
	docs, err := trace.DocumentRevisions(k.repo, k.stream, "discoveries/"+id+".json")
	fixturekit.Must(t, err)
	prior := docs[len(docs)-1]
	var old, next workDiscovery
	fixturekit.Must(t, json.Unmarshal([]byte(prior.Content), &old))
	next = old
	next.Reason = reason
	change(&next)
	data, err := json.MarshalIndent(next, "", "  ")
	fixturekit.Must(t, err)
	rev := prior.Revision + 1
	id2 := fmt.Sprintf("%s-%d", id, rev)
	actor := trace.Actor{Kind: "agent", ID: trace.Manager}
	doc := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: rev, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: actor, Cause: "manager-turn"}, Path: prior.Path, Content: string(data) + "\n"}
	tx := trace.Transaction{ExpectedVersion: uint64(prior.Revision), Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: id2, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: actor, Cause: "manager-turn"}, Subject: id, From: old.Disposition, To: next.Disposition, Reason: next.Description + "; " + reason}, Events: []trace.Event{trace.Notice(id2, "discovery", next.Description+"; disposition: "+next.Disposition)}}
	_, err = k.repo.RecordDocumentsWith(context.Background(), []trace.Document{doc}, tx)
	fixturekit.Must(t, err)
}

func (k *discoveryNotices) runner() thread.Runner {
	return thread.Runner{Store: k.repo, Now: k.now, Assess: k.s.assessTurn(k.repo), Turns: stallTurns(func(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
		k.calls++
		if k.act != nil {
			if err := k.act(ctx, p); err != nil {
				return coreadapter.SessionResult{}, err
			}
		}
		return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: fmt.Sprintf("manager-%d", k.calls)}, FinalResponse: "Considered the discovered work."}, nil
	})}
}

func (k *discoveryNotices) runManager(t *testing.T, want bool) {
	t.Helper()
	_, err := k.runner().RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	if want {
		fixturekit.Must(t, err)
		return
	}
	if !errors.Is(err, trace.ErrNoTurn) {
		t.Fatalf("no manager decision should be queued: %v", err)
	}
}

func (k *discoveryNotices) reopenAll(t *testing.T) {
	t.Helper()
	k.reopen(t)
	k.s.projects[0].repository = k.repo
}

func (k *discoveryNotices) pass(t *testing.T) {
	t.Helper()
	fixturekit.Must(t, notificationDeliverer(t, k.s, k.repo, k.repo).Pass(context.Background()))
}

func (k *discoveryNotices) entry(t *testing.T, transition string) trace.OutboxEntry {
	t.Helper()
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	for _, e := range entries {
		if e.TransitionID == transition {
			return e
		}
	}
	t.Fatalf("no outbox entry for %s", transition)
	return trace.OutboxEntry{}
}

func (k *discoveryNotices) observe(t *testing.T, transition string) (admission.Task, admission.Assessment) {
	t.Helper()
	task, observed := k.s.notificationTask(context.Background(), k.repo, k.stream, k.entry(t, transition))
	return task, observed.Normalize(k.at)
}

func (k *discoveryNotices) settled(t *testing.T) {
	t.Helper()
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	for _, e := range entries {
		if !e.Acknowledged {
			t.Fatalf("notification did not settle: %+v", e)
		}
	}
}

func (k *discoveryNotices) decisions(t *testing.T) []trace.QueuedTurn {
	t.Helper()
	manager, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	return manager.Turns
}

func TestManagerReRecordingOpenDiscoveryRunsOneDecision(t *testing.T) {
	t.Parallel()
	k := newDiscoveryNotices(t)
	id := k.masonRecords(t, "repair-fake", discoveryWork, "spec#1")
	k.act = func(ctx context.Context, p coreadapter.PreparedTurn) error {
		input, err := json.Marshal(map[string]any{"id": id, "revision": 1, "disposition": "open", "reason": "No unapproved unit can take this work yet."})
		if err != nil {
			return err
		}
		raw, err := recordDiscovery(k.repo, p.Scope, k.now).Handle(ctx, input)
		if err != nil {
			return err
		}
		if !strings.Contains(string(raw), `"revision":2`) {
			return fmt.Errorf("manager re-record refused: %s", raw)
		}
		return nil
	}
	k.pass(t)
	k.pass(t)
	k.runManager(t, true)
	for range 3 {
		k.pass(t)
		k.runManager(t, false)
	}
	k.reopenAll(t)
	for range 2 {
		k.pass(t)
		k.runManager(t, false)
	}
	if k.calls != 1 {
		t.Fatalf("manager decisions executed: %d", k.calls)
	}
	turns := k.decisions(t)
	if len(turns) != 1 || turns[0].Response == nil || turns[0].Request.Task == (admission.Reference{}) {
		t.Fatalf("one executed discovery decision expected: %+v", turns)
	}
	docs, err := trace.DocumentRevisions(k.repo, k.stream, "discoveries/"+id+".json")
	fixturekit.Must(t, err)
	var latest workDiscovery
	fixturekit.Must(t, json.Unmarshal([]byte(docs[len(docs)-1].Content), &latest))
	if len(docs) != 2 || latest.Disposition != "open" || latest.Description != discoveryWork || latest.Criterion != "spec#1" || !strings.Contains(latest.Reason, "No unapproved unit") {
		t.Fatalf("manager did not leave the discovery open with a new reason: %+v", latest)
	}
	k.settled(t)
	first, _ := k.observe(t, id+"-1")
	second, observed := k.observe(t, id+"-2")
	if observed.Disposition != admission.Actionable || second.Identity() != first.Identity() || turns[0].Request.Task.Delivery != first.Identity() {
		t.Fatalf("unchanged open discovery changed decision identity: %+v %+v", first, second)
	}
	pending, err := unresolvedWork(k.repo, k.stream)
	fixturekit.Must(t, err)
	if !pending {
		t.Fatal("settled notification released the open discovery's assembly and delivery gate")
	}
}

func TestUnchangedOpenDiscoveryKeepsQueuedDecision(t *testing.T) {
	t.Parallel()
	k := newDiscoveryNotices(t)
	id := k.masonRecords(t, "repair-fake", discoveryWork, "spec#1")
	k.pass(t)
	queued := k.decisions(t)
	if len(queued) != 1 {
		t.Fatalf("discovery did not queue its decision: %+v", queued)
	}
	ref := queued[0].Request.Task
	k.revise(t, id, func(*workDiscovery) {}, "Still waiting for a unit to take it.")
	k.revise(t, id, func(*workDiscovery) {}, "Still waiting, with another reason.")
	original, _ := k.observe(t, id+"-1")
	for _, rev := range []string{"-1", "-2", "-3"} {
		task, observed := k.observe(t, id+rev)
		if observed.Disposition != admission.Actionable || task.Identity() != original.Identity() || task.Identity() != ref.Delivery {
			t.Fatalf("revision %s changed or retired the decision: %+v %+v", rev, task, observed)
		}
	}
	for range 3 {
		k.pass(t)
	}
	k.reopenAll(t)
	k.pass(t)
	k.pass(t)
	turns := k.decisions(t)
	if len(turns) != 1 || turns[0].Request.Task != ref || turns[0].Admission != nil || !turns[0].CompletedAt.IsZero() {
		t.Fatalf("repeated observation duplicated or suppressed the queued decision: %+v", turns)
	}
	deliveries, err := k.repo.TaskDeliveries(k.stream)
	fixturekit.Must(t, err)
	if len(deliveries) != 1 || deliveries[0].Reference != ref {
		t.Fatalf("logical deliveries: %+v", deliveries)
	}
	k.runManager(t, true)
	turns = k.decisions(t)
	if k.calls != 1 || len(turns) != 1 || turns[0].Response == nil || turns[0].Admission != nil {
		t.Fatalf("queued decision was not delivered: calls=%d %+v", k.calls, turns)
	}
	for range 3 {
		k.pass(t)
		k.runManager(t, false)
	}
	k.settled(t)
	if k.calls != 1 {
		t.Fatalf("settled decision ran again: %d", k.calls)
	}
}

func TestSubstantiveDiscoveryChangesAdmitFreshDecisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		changes []func(*workDiscovery)
		fresh   bool
	}{
		{"declined-reopened", []func(*workDiscovery){func(x *workDiscovery) { x.Disposition = "declined" }, func(x *workDiscovery) { x.Disposition = "open" }}, true},
		{"suggestion-reopened", []func(*workDiscovery){func(x *workDiscovery) { x.Disposition = "suggestion" }, func(x *workDiscovery) { x.Disposition = "open" }}, true},
		{"description", []func(*workDiscovery){func(x *workDiscovery) { x.Description = "Update the dependent fake and its golden files" }}, true},
		{"criterion", []func(*workDiscovery){func(x *workDiscovery) { x.Criterion = "spec#2" }}, true},
		{"reason", []func(*workDiscovery){func(*workDiscovery) {}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := newDiscoveryNotices(t)
			id := k.masonRecords(t, "repair-fake", discoveryWork, "spec#1")
					k.pass(t)
			k.runManager(t, true)
			k.pass(t)
			k.settled(t)
			first, _ := k.observe(t, id+"-1")
			for _, change := range tc.changes {
				k.revise(t, id, change, "Reconsidered against the approved intent.")
			}
			last := fmt.Sprintf("%s-%d", id, len(tc.changes)+1)
			task, observed := k.observe(t, last)
			if observed.Disposition != admission.Actionable {
				t.Fatalf("open discovery is not outstanding: %+v", observed)
			}
			if fresh := task.Identity() != first.Identity(); fresh != tc.fresh {
				t.Fatalf("fresh decision = %v, want %v: %+v", fresh, tc.fresh, task)
			}
			if tc.fresh && task.Evidence[0] != (admission.Evidence{Ref: id, Version: last}) {
				t.Fatalf("fresh decision does not pin its opening: %+v", task.Evidence)
			}
			for range 2 {
				k.pass(t)
			}
			k.reopenAll(t)
					k.pass(t)
			want := 1
			if tc.fresh {
				want = 2
				k.runManager(t, true)
			}
			k.runManager(t, false)
			k.pass(t)
			k.settled(t)
			if k.calls != want || len(k.decisions(t)) != want {
				t.Fatalf("decisions executed=%d turns=%d, want %d", k.calls, len(k.decisions(t)), want)
			}
			if tc.fresh {
				if got := k.decisions(t)[1].Request.Task.Delivery; got != task.Identity() || got == first.Identity() {
					t.Fatalf("fresh decision ran under identity %s", got)
				}
			}
			pending, err := unresolvedWork(k.repo, k.stream)
			fixturekit.Must(t, err)
			if !pending {
				t.Fatal("open discovery stopped blocking assembly and delivery")
			}
		})
	}
}

func TestOtherNotificationFamiliesKeepTransitionIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	s := notificationService(k)
	check := func(subject, to, decision string) {
		t.Helper()
		first := notificationTransition(t, k, subject, to, trace.NoticeKind)
		task, observed := s.notificationTask(ctx, k.repo, k.stream, first)
		if observed.Normalize(k.at).Disposition != admission.Actionable || task.Decision != decision || task.Evidence[0] != (admission.Evidence{Ref: subject, Version: first.TransitionID}) {
			t.Fatalf("%s notification changed its decision evidence: %+v %+v", subject, task, observed)
		}
		next := notificationTransition(t, k, subject, to, trace.NoticeKind)
		if _, observed := s.notificationTask(ctx, k.repo, k.stream, first); observed.Normalize(k.at).Disposition != admission.Obsolete {
			t.Fatalf("%s notification survived a later transition: %+v", subject, observed)
		}
		later, observed := s.notificationTask(ctx, k.repo, k.stream, next)
		if observed.Normalize(k.at).Disposition != admission.Actionable || later.Identity() == task.Identity() {
			t.Fatalf("%s notification did not admit its later occurrence: %+v", subject, later)
		}
	}
	check(trace.UnitSubject("review"), UnitContested, "resolve contested unit review")
	notificationTransition(t, k, trace.FeatureSubject, AssembledState, trace.ProgressKind)
	content, err := json.Marshal(delivery.FinalReport{Review: 1, Outcome: "failed", Failure: "review could not complete", Commit: "reviewed-commit"})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: delivery.FinalReportDocument, Revision: 1, Project: k.project.ID, Workstream: k.stream, At: k.at, Actor: serviceActor, Cause: "final-read"}
	fixturekit.Must(t, k.repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: delivery.FinalReportPath, Content: string(content)}}))
	check(delivery.FinalReviewSubject, "failed-1", "resolve failed final review")

	k.unit(t, "upload", UnitImplementing)
	k.worker(t)
	_, err = k.repo.ClaimTurn(ctx, k.stream, "worker", "worker-token", filepath.Join(t.TempDir(), "worker"), k.at)
	fixturekit.Must(t, err)
	question, err := k.repo.Ask(ctx, "worker", coreadapter.Scope{Project: string(k.project.ID), Workstream: string(k.stream), Unit: "upload", Role: "mason", Thread: "worker", Turn: "implement"}, "Which format?", k.at)
	fixturekit.Must(t, err)
	entries, err := k.repo.Outbox(k.stream)
	fixturekit.Must(t, err)
	found := false
	for _, entry := range entries {
		task, observed := s.notificationTask(ctx, k.repo, k.stream, entry)
		if task.Key != trace.QuestionSubject(question.ID) {
			continue
		}
		found = true
		if observed.Normalize(k.at).Disposition != admission.Actionable || task.Decision != "answer question "+question.ID || len(task.Evidence) != 2 || task.Evidence[0] != (admission.Evidence{Ref: task.Key, Version: entry.TransitionID}) {
			t.Fatalf("question notification changed its decision evidence: %+v %+v", task, observed)
		}
	}
	if !found {
		t.Fatal("open question admitted no notification")
	}
}
