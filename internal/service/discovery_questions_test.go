package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/jev/jevfixture"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

const supplierRuling = "Decline it: supplier work stays out of this feature, and the consumer ships against fixtures."

func discoveryEscalation(id string, workstream config.WorkstreamID) json.RawMessage {
	in := map[string]any{
		"id":             id,
		"question":       "Should the consumer wait for a real supplier artifact that spec#1 needs but no member builds?",
		"conflict":       "spec#1 needs a real supplier artifact, and the ratified spec excludes supplier work.",
		"blocked":        "Assembly of the workstream.",
		"options":        []string{"Add the supplier project by an owner-approved amendment: the consumer waits for its artifact.", "Decline the discovery: the consumer ships against fixtures and spec#1 is met only in tests."},
		"recommendation": "Add the supplier project, because declining relaxes spec#1.",
	}
	if workstream != "" {
		in["workstream"] = workstream
	}
	raw, _ := json.Marshal(in)
	return raw
}

func callTool(t *testing.T, tool coreadapter.Tool, input any) map[string]any {
	t.Helper()
	raw, ok := input.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(input)
	}
	out, err := tool.Handle(context.Background(), raw)
	fixturekit.Must(t, err)
	var result map[string]any
	fixturekit.Must(t, json.Unmarshal(out, &result))
	return result
}

func ownerRulingNotices(t *testing.T, r *trace.Repository, stream config.WorkstreamID, id string) []trace.OutboxEntry {
	t.Helper()
	outbox, err := r.Outbox(stream)
	fixturekit.Must(t, err)
	var out []trace.OutboxEntry
	for _, e := range outbox {
		if e.Event.Kind == trace.NoticeKind && strings.Contains(e.Event.Body, "The owner ruled on inbox entry") && strings.Contains(e.Event.Body, id) {
			out = append(out, e)
		}
	}
	return out
}

func confidentJev(t *testing.T, r *trace.Repository, stream config.WorkstreamID, id string, now func() time.Time) {
	t.Helper()
	provider := &jevtest.Provider{Results: []jevtest.Result{jevfixture.Pick("decline", 0.99, "assign", "retain")}}
	res := jevfixture.Decide(jevfixture.Answering(now, provider), r, r.Project(), stream, jev.KindDiscovery, jev.DiscoveryKey(id), "assign", "decline", "retain")
	if res.Status != jev.Binding || res.Pick != "decline" {
		t.Fatalf("the fake Jev did not choose confidently: %+v", res)
	}
}

func TestSharedManagerRaisesAMemberDiscoveryToTheOwnersInbox(t *testing.T) {
	t.Parallel()
	d := openMemberDiscovery(t)
	escalate := escalateDiscovery(d.wg, d.scope, d.now)
	raised := callTool(t, escalate, discoveryEscalation(d.id, d.m2))
	number, _ := raised["number"].(float64)
	if raised["recorded"] != true || raised["reused"] != false || number < 1 || raised["workstream"] != string(d.m2) {
		t.Fatalf("escalate_discovery: %v", raised)
	}
	if next, _ := raised["next"].(string); !strings.Contains(next, "Only the owner's explicit ruling answers it") {
		t.Fatalf("escalate_discovery does not say only the owner answers: %v", raised)
	}
	entries, err := discoveryEntries(d.r2, d.m2)
	fixturekit.Must(t, err)
	if len(entries) != 1 {
		t.Fatalf("inbox entries %+v", entries)
	}
	e := entries[0]
	if e.Kind != intake.InboxDiscoveryQuestion || e.Number != int(number) || e.Workstream != d.m2 || e.Discovery != d.id || e.Criterion != "spec#1" ||
		!strings.Contains(e.Conflict, "excludes supplier work") || e.Blocked != "Assembly of the workstream." || len(e.Options) != 2 || !strings.Contains(e.Options[1], "spec#1 is met only in tests") ||
		!strings.Contains(e.Recommendation, "declining relaxes spec#1") || e.Answer.Path != "/v1/inbox/"+jsonNumber(number) || e.QuickReply != "" {
		t.Fatalf("inbox entry %+v", e)
	}

	again := callTool(t, escalate, discoveryEscalation(d.id, d.m2))
	if again["reused"] != true || again["number"] != raised["number"] {
		t.Fatalf("a repeated escalation raised another question: %v", again)
	}
	entries, err = discoveryEntries(d.r2, d.m2)
	fixturekit.Must(t, err)
	if len(entries) != 1 {
		t.Fatalf("a repeated escalation listed %d entries", len(entries))
	}
	hosted, err := intake.DiscoveryQuestions(d.wg, config.WorkstreamID(d.scope.Workstream))
	fixturekit.Must(t, err)
	if len(hosted) != 0 {
		t.Fatalf("the member's question was recorded on the host: %+v", hosted)
	}
}

func jsonNumber(n float64) string {
	raw, _ := json.Marshal(int(n))
	return string(raw)
}

func TestAnInvalidSourceRaisesNoOwnerQuestion(t *testing.T) {
	t.Parallel()
	d := openMemberDiscovery(t)
	escalate := escalateDiscovery(d.wg, d.scope, d.now)
	missing := "discovery-" + strings.Repeat("b", 64)
	cases := map[string]struct {
		input json.RawMessage
		want  string
	}{
		"outside the workgroup": {discoveryEscalation(d.id, "w_00000000000000000000000000000099"), "does not share this manager"},
		"unknown discovery":     {discoveryEscalation(missing, d.m2), "there is no discovery"},
		"one option": {func() json.RawMessage {
			var in map[string]any
			_ = json.Unmarshal(discoveryEscalation(d.id, d.m2), &in)
			in["options"] = []string{"Decline it."}
			raw, _ := json.Marshal(in)
			return raw
		}(), "at least two"},
	}
	for name, c := range cases {
		got := callTool(t, escalate, c.input)
		if got["recorded"] != false || !strings.Contains(got["reason"].(string), c.want) {
			t.Fatalf("%s: %v", name, got)
		}
	}
	asked, err := intake.DiscoveryQuestions(d.r2, d.m2)
	fixturekit.Must(t, err)
	if len(asked) != 0 {
		t.Fatalf("an invalid source raised an owner question: %+v", asked)
	}
	worker := d.scope
	worker.Role = masonRole
	if _, err := escalateDiscovery(d.wg, worker, d.now).Handle(context.Background(), discoveryEscalation(d.id, "")); err == nil {
		t.Fatal("a worker raised a discovery to the owner")
	}
}

func TestOnlyTheOwnersRulingSettlesARaisedDiscovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openMemberDiscovery(t)
	raised := callTool(t, escalateDiscovery(d.wg, d.scope, d.now), discoveryEscalation(d.id, d.m2))
	number := int(raised["number"].(float64))
	confidentJev(t, d.r2, d.m2, d.id, d.now)

	record := recordDiscovery(d.wg, d.scope, d.now)
	declined := callTool(t, record, map[string]any{"workstream": d.m2, "id": d.id, "revision": 1, "disposition": "declined", "reason": "Jev picked decline."})
	if declined["recorded"] != false || !strings.Contains(declined["reason"].(string), "only the owner's ruling settles it") {
		t.Fatalf("a disposition settled a discovery waiting for the owner: %v", declined)
	}
	if _, why, err := (&Service{}).discoverySubject(ctx, d.r2, d.m2, d.id); err != nil || !strings.Contains(why, "only the owner's ruling settles it") {
		t.Fatalf("decide accepted a discovery waiting for the owner: %q %v", why, err)
	}
	if _, err := intake.RuleDiscoveryQuestion(ctx, d.r2, number, supplierRuling, trace.JevActor, d.now()); err == nil {
		t.Fatal("Jev ruled on an owner question about a discovery")
	}
	entries, err := discoveryEntries(d.r2, d.m2)
	fixturekit.Must(t, err)
	if len(entries) != 1 || entries[0].Number != number {
		t.Fatalf("the owner question no longer waits: %+v", entries)
	}
	if notices := ownerRulingNotices(t, d.r2, d.m2, d.id); len(notices) != 0 {
		t.Fatalf("a ruling reached the manager without the owner: %+v", notices)
	}
}

func TestTheOwnersRulingReachesTheSharedManagerAndAuthorizesOneDisposition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openMemberDiscovery(t)
	raised := callTool(t, escalateDiscovery(d.wg, d.scope, d.now), discoveryEscalation(d.id, d.m2))
	number := int(raised["number"].(float64))
	owner := trace.Actor{Kind: "owner", ID: "local"}

	ruled, err := intake.RuleDiscoveryQuestion(ctx, d.r2, number, supplierRuling, owner, d.now())
	fixturekit.Must(t, err)
	if ruled.State != intake.DiscoveryQuestionRuled || ruled.Workstream != d.m2 || ruled.Manager != config.WorkstreamID(d.scope.Workstream) {
		t.Fatalf("ruling %+v", ruled)
	}
	notices := ownerRulingNotices(t, d.r2, d.m2, d.id)
	if len(notices) != 1 {
		t.Fatalf("ruling notices %+v", notices)
	}
	task, observed := (&Service{}).notificationTask(ctx, d.r2, d.m2, notices[0])
	if observed.Disposition != admission.Actionable || !strings.Contains(task.Decision, d.id) {
		t.Fatalf("the owner's ruling requires no manager action: %+v %+v", task, observed)
	}
	body := notices[0].Event.Body
	for _, want := range []string{supplierRuling, string(d.m2), "spec#1", "owner_ruling " + jsonNumber(float64(number)), "route_amendment"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the ruling notice lacks %q: %s", want, body)
		}
	}
	if _, err := intake.RuleDiscoveryQuestion(ctx, d.r2, number, supplierRuling, owner, d.now()); err != nil {
		t.Fatalf("repeating the same ruling: %v", err)
	}
	if _, err := intake.RuleDiscoveryQuestion(ctx, d.r2, number, "Add the supplier project.", owner, d.now()); !errors.Is(err, trace.ErrRuled) {
		t.Fatalf("a second, different ruling: %v", err)
	}
	if again := ownerRulingNotices(t, d.r2, d.m2, d.id); len(again) != 1 || again[0].Event.ID != notices[0].Event.ID {
		t.Fatalf("a repeated ruling raised another notice: %+v", again)
	}
	entries, err := discoveryEntries(d.r2, d.m2)
	fixturekit.Must(t, err)
	if len(entries) != 0 {
		t.Fatalf("a ruled question still waits in the inbox: %+v", entries)
	}
	escalated := callTool(t, escalateDiscovery(d.wg, d.scope, d.now), discoveryEscalation(d.id, d.m2))
	if escalated["recorded"] != false || !strings.Contains(escalated["reason"].(string), "already ruled") {
		t.Fatalf("a ruled discovery was raised again: %v", escalated)
	}

	record := recordDiscovery(d.wg, d.scope, d.now)
	wrong := callTool(t, record, map[string]any{"workstream": d.m2, "id": d.id, "revision": 1, "disposition": "declined", "reason": supplierRuling, "owner_ruling": number + 1})
	if wrong["recorded"] != false {
		t.Fatalf("another inbox number authorized the disposition: %v", wrong)
	}
	declined := callTool(t, record, map[string]any{"workstream": d.m2, "id": d.id, "revision": 1, "disposition": "declined", "reason": supplierRuling, "owner_ruling": number})
	if declined["recorded"] != true {
		t.Fatalf("the owner's ruling did not authorize the disposition: %v", declined)
	}
	ds, err := discoveries(d.r2, d.m2)
	fixturekit.Must(t, err)
	if got := ds[d.id]; got.Disposition != "declined" || got.DecidedBy != trace.DecidedByOwner || got.OwnerRuling != number {
		t.Fatalf("discovery %+v", got)
	}
	settled, _, err := intake.LatestDiscoveryQuestion(d.r2, d.m2, d.id)
	fixturekit.Must(t, err)
	if settled.State != intake.DiscoveryQuestionSettled || settled.Ruling != supplierRuling {
		t.Fatalf("question %+v", settled)
	}
	_, observed = (&Service{}).notificationTask(ctx, d.r2, d.m2, notices[0])
	if observed.Disposition != admission.Obsolete {
		t.Fatalf("a settled ruling still requires manager action: %+v", observed)
	}
	reused := callTool(t, record, map[string]any{"workstream": d.m2, "id": d.id, "revision": 2, "disposition": "suggestion", "reason": supplierRuling, "owner_ruling": number})
	if reused["recorded"] != false {
		t.Fatalf("one ruling authorized a second disposition: %v", reused)
	}
	pending, err := unresolvedWork(d.r2, d.m2)
	fixturekit.Must(t, err)
	if pending {
		t.Fatal("the discovery declined under the owner's ruling still holds the member")
	}
}

type soloDiscovery struct {
	root     config.Root
	project  config.Project
	stream   config.WorkstreamID
	id       string
	scope    coreadapter.Scope
	now      func() time.Time
	restarts int
}

func openSoloDiscovery(t *testing.T) (*soloDiscovery, *trace.Repository) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 12, 6, 17, 0, 0, 0, time.UTC)
	owner := trace.Actor{Kind: "owner", ID: "local"}
	const (
		p      config.ProjectID    = "p_00000000000000000000000000000031"
		stream config.WorkstreamID = "w_00000000000000000000000000000031"
	)
	base := t.TempDir()
	root, err := config.ResolveRoot(filepath.Join(base, "osmia"), "")
	fixturekit.Must(t, err)
	clone := filepath.Join(base, string(p))
	fixturekit.DemoGit(t, base, "init", "-q", clone)
	project := config.Project{ID: p, Clone: clone}
	r, err := trace.Create(ctx, root, project, at, owner)
	fixturekit.Must(t, err)
	fixturekit.Must(t, r.CreateWorkstream(ctx, stream, at, owner))
	_, err = r.SetFeatureState(ctx, trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "building", Revision: 1, Project: p, Workstream: stream, At: at, Actor: owner, Cause: "test"}, BuildingState, "test")
	fixturekit.Must(t, err)
	id := "discovery-" + strings.Repeat("c", 64)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Project: p, Workstream: stream, At: at, Actor: trace.Actor{Kind: "agent", ID: "reviewer_thread"}, Cause: "review"}
	content, _ := json.Marshal(workDiscovery{ID: id, Description: "The consumer needs a real supplier artifact", Criterion: "spec#1", Disposition: "open"})
	opened := h
	opened.Schema, opened.ID = "osmia.trace.transition", id+"-1"
	_, err = r.RecordDocumentsWith(ctx, []trace.Document{{Header: h, Path: "discoveries/" + id + ".json", Content: string(content)}}, trace.Transaction{Transition: trace.Transition{Header: opened, Subject: id, To: "open", Reason: "review"}})
	fixturekit.Must(t, err)
	header := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_events_1", Revision: 1, Project: p, Workstream: stream, At: at, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "test", Depth: 1}
	_, err = r.EnqueueTurn(ctx, trace.TurnRequest{Header: header, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "events_1", Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, SystemPrompt: "test", Prompt: "test"})
	fixturekit.Must(t, err)
	_, err = r.ClaimTurn(ctx, stream, trace.Manager, "token_events_1", "/owned/events_1", at)
	fixturekit.Must(t, err)
	scope := coreadapter.Scope{Project: string(p), Workstream: string(stream), Thread: trace.Manager, Turn: "events_1", Role: trace.Manager}
	return &soloDiscovery{root: root, project: project, stream: stream, id: id, scope: scope, now: func() time.Time { return at }}, r
}

func (d *soloDiscovery) reopen(t *testing.T, r *trace.Repository) *trace.Repository {
	t.Helper()
	fixturekit.Must(t, r.Close())
	reopened, err := trace.Open(d.root, d.project)
	fixturekit.Must(t, err)
	t.Cleanup(func() { reopened.Close() })
	ctx := context.Background()
	fixturekit.Must(t, reopened.AbandonTurn(ctx, d.stream, trace.Manager, d.scope.Turn, d.now()))
	d.restarts++
	d.scope.Turn = fmt.Sprintf("events_%d", d.restarts+1)
	header := trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + d.scope.Turn, Revision: 1, Project: d.project.ID, Workstream: d.stream, At: d.now(), Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "recovery", Depth: 1}
	_, err = reopened.EnqueueTurn(ctx, trace.TurnRequest{Header: header, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: d.scope.Turn, Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, SystemPrompt: "test", Prompt: "Recover the discovery decision."})
	fixturekit.Must(t, err)
	_, err = reopened.ClaimTurn(ctx, d.stream, trace.Manager, "token_"+d.scope.Turn, "/owned/"+d.scope.Turn, d.now())
	fixturekit.Must(t, err)
	return reopened
}

func TestARaisedDiscoveryAndItsRulingSurviveARestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, r := openSoloDiscovery(t)
	raised := callTool(t, escalateDiscovery(r, d.scope, d.now), discoveryEscalation(d.id, ""))
	number := raised["number"]

	r = d.reopen(t, r)
	recovered := callTool(t, escalateDiscovery(r, d.scope, d.now), discoveryEscalation(d.id, ""))
	if recovered["reused"] != true || recovered["number"] != number {
		t.Fatalf("recovering the escalation raised another question: %v", recovered)
	}
	entries, err := discoveryEntries(r, d.stream)
	fixturekit.Must(t, err)
	if len(entries) != 1 {
		t.Fatalf("inbox entries after a restart %+v", entries)
	}
	_, err = intake.RuleDiscoveryQuestion(ctx, r, int(number.(float64)), supplierRuling, trace.Actor{Kind: "owner", ID: "local"}, d.now())
	fixturekit.Must(t, err)
	before := ownerRulingNotices(t, r, d.stream, d.id)

	r = d.reopen(t, r)
	q, recorded, err := intake.LatestDiscoveryQuestion(r, d.stream, d.id)
	fixturekit.Must(t, err)
	if !recorded || q.State != intake.DiscoveryQuestionRuled || q.Ruling != supplierRuling {
		t.Fatalf("the ruling did not survive a restart: %+v", q)
	}
	after := ownerRulingNotices(t, r, d.stream, d.id)
	if len(before) != 1 || len(after) != 1 || after[0].Event.ID != before[0].Event.ID || after[0].TransitionID != before[0].TransitionID {
		t.Fatalf("the ruling's delivery changed identity across a restart: %+v then %+v", before, after)
	}
	if _, err := intake.RuleDiscoveryQuestion(ctx, r, int(number.(float64)), supplierRuling, trace.Actor{Kind: "owner", ID: "local"}, d.now()); err != nil {
		t.Fatalf("repeating the ruling after a restart: %v", err)
	}
	if again := ownerRulingNotices(t, r, d.stream, d.id); len(again) != 1 {
		t.Fatalf("repeating the ruling after a restart raised another notice: %+v", again)
	}
	declined := callTool(t, recordDiscovery(r, d.scope, d.now), map[string]any{"id": d.id, "revision": 1, "disposition": "declined", "reason": supplierRuling, "owner_ruling": number})
	if declined["recorded"] != true {
		t.Fatalf("the recovered ruling did not authorize the disposition: %v", declined)
	}
}

func TestOrdinaryDiscoveryDispositionStaysWithinApprovedIntent(t *testing.T) {
	t.Parallel()
	d := openMemberDiscovery(t)
	confidentJev(t, d.r2, d.m2, d.id, d.now)
	declined := callTool(t, recordDiscovery(d.wg, d.scope, d.now), map[string]any{"workstream": d.m2, "id": d.id, "revision": 1, "disposition": "declined", "reason": "The selected checks cover it."})
	if declined["recorded"] != true {
		t.Fatalf("an engineering disposition of an unraised discovery was refused: %v", declined)
	}
	ds, err := discoveries(d.r2, d.m2)
	fixturekit.Must(t, err)
	if got := ds[d.id]; got.DecidedBy != trace.DecidedByJev || got.OwnerRuling != 0 {
		t.Fatalf("discovery %+v", got)
	}
}

func TestDiscoveryResultsDirectTheManagerToEscalate(t *testing.T) {
	t.Parallel()
	d := openMemberDiscovery(t)
	reopened := callTool(t, recordDiscovery(d.wg, d.scope, d.now), map[string]any{"workstream": d.m2, "id": d.id, "revision": 1, "disposition": "open", "reason": "No unit can take it."})
	if next, _ := reopened["next"].(string); reopened["recorded"] != true || !strings.Contains(next, "settles nothing") || !strings.Contains(next, "escalate_discovery") {
		t.Fatalf("recording the discovery open again: %v", reopened)
	}
	raw, err := decisionResult(decisionSubject{kind: jev.KindDiscovery}, jev.Result{Status: jev.Nonbinding, Confidence: 0.5, Threshold: 0.9})
	fixturekit.Must(t, err)
	if !strings.Contains(string(raw), "disposes of nothing") || !strings.Contains(string(raw), "escalate_discovery") || !strings.Contains(string(raw), "would relax approved acceptance") {
		t.Fatalf("a discovery decision left to the manager: %s", raw)
	}
	tool := recordDiscovery(d.wg, d.scope, d.now)
	if !strings.Contains(tool.Description, "escalate_discovery") || !strings.Contains(string(tool.InputSchema), `"owner_ruling"`) {
		t.Fatalf("record_discovery does not describe the escalation path: %s", tool.Description)
	}
	for _, want := range []string{"escalate_discovery", "exceed the plan's scope", "relax approved acceptance", "Do not record it open again", "owner_ruling"} {
		if !strings.Contains(intake.DiscoveryGuidance, want) {
			t.Fatalf("manager guidance lacks %q", want)
		}
	}
	if !strings.Contains(managerGuidance(), intake.DiscoveryGuidance) {
		t.Fatal("owner-message manager turns lack the discovery guidance")
	}
}
