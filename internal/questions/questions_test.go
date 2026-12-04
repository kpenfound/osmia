package questions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/questions"
	"github.com/kpenfound/osmia/internal/trace"
)

const (
	project config.ProjectID    = "p_00000000000000000000000000000001"
	stream  config.WorkstreamID = "w_00000000000000000000000000000001"
	other   config.WorkstreamID = "w_00000000000000000000000000000002"
)

var (
	start = time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	owner = trace.Actor{Kind: "owner", ID: "local"}
)

type fixture struct {
	repo    *trace.Repository
	root    config.Root
	project config.Project
}

func setup(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	root, err := config.ResolveRoot(filepath.Join(base, "osmia"), "")
	if err != nil {
		t.Fatal(err)
	}
	p := config.Project{ID: project, Clone: filepath.Join(base, "target")}
	if err := os.Mkdir(p.Clone, 0700); err != nil {
		t.Fatal(err)
	}
	repo, err := trace.Create(ctx, root, p, start, owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })
	for _, s := range []config.WorkstreamID{stream, other} {
		if err := repo.CreateWorkstream(ctx, s, start, owner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.EditCharter(ctx, 1, "# Charter\n\n1. Every change has a test.\n2. Keep state in files.\n3. First of two.\n3. Second of two.\n", start); err != nil {
		t.Fatal(err)
	}
	document := func(id, path, content string) trace.Document {
		return trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "draft"}, Path: path, Content: content}
	}
	if err := repo.RecordDocuments(ctx, []trace.Document{
		document("spec", "spec.md", "# Uploads\n\n## Acceptance criteria\n\n1. Uploads resume after a restart.\n2. Progress is reported.\n"),
		document("plan", "plan.json", `{"version":2,"units":[{"id":"resume","task":"Make spec#1 hold.", "acceptance":["spec#1 holds, shown by TestResume (test)"], "criteria":["spec#1"],"depends_on":[],"footprint":[]}]}`),
	}); err != nil {
		t.Fatal(err)
	}
	return fixture{repo: repo, root: root, project: p}
}

func TestRoutedAmendmentParksAndSurvivesRestart(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	feature := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "building", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "test"}
	if _, err := f.repo.SetFeatureState(ctx, feature, "building", "test"); err != nil {
		t.Fatal(err)
	}
	unit := trace.UnitSubject("resume")
	_, err := f.repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "implementing", Revision: 1, Project: project, Workstream: stream, Unit: "resume", At: start, Actor: owner, Cause: "test"}, Subject: unit, To: "implementing", Reason: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	seal := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: "seal", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "test"}, Path: "seal.json", Content: `{"seal":1,"spec_hash":"sha256:test"}`}
	if err := f.repo.RecordDocuments(ctx, []trace.Document{seal}); err != nil {
		t.Fatal(err)
	}
	scope := f.turn(t, "mason1", "mason", "build1")
	if _, has := tools(t, f, "mason1", scope, start)[questions.AmendTool]; has {
		t.Fatal("a unit mason holds amend")
	}
	if got := call(t, tools(t, f, "mason1", scope, start)[questions.AskTool], `{"question":"Restart behavior is not in the spec. Should it be?"}`); !strings.Contains(got, `"question":"1"`) {
		t.Fatal(got)
	}
	manager := f.turn(t, "manager", trace.Manager, "manager1")
	tool := tools(t, f, "manager", manager, start)[questions.RouteAmendmentTool]
	input := `{"question":"1","citations":["spec#1","plan#resume"],"change":"Clarify restart behavior","reason":"The task needs another state"}`
	if got := call(t, tool, input); !strings.Contains(got, `"amendment":"1"`) {
		t.Fatal(got)
	}
	if got := call(t, tool, input); !strings.Contains(got, `"amendment":"1"`) {
		t.Fatal(got)
	}
	state, err := f.repo.Workflow(stream, unit)
	if err != nil || state.Value != "waiting" {
		t.Fatalf("state %+v: %v", state, err)
	}
	if err := f.repo.Close(); err != nil {
		t.Fatal(err)
	}
	f.repo, err = trace.Open(f.root, f.project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.repo.Close() })
	requests, err := trace.Read[trace.Amendment](f.repo, stream)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests %+v: %v", requests, err)
	}
	if requests[0].Requester.ID != "mason1" || requests[0].Unit != "resume" || requests[0].SpecHash != "sha256:test" {
		t.Fatalf("request %+v", requests[0])
	}
	transitions, err := trace.Read[trace.Transition](f.repo, stream)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tr := range transitions {
		if tr.ID == "amendment_1_filed" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("filing transitions: %d", n)
	}
	outbox, err := f.repo.Outbox(stream)
	if err != nil {
		t.Fatal(err)
	}
	n = 0
	for _, entry := range outbox {
		if entry.TransitionID == "amendment_1_filed" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("filing notices: %d", n)
	}
}

func TestRoutedAmendmentsCheckLifecycleAndCitations(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	seal := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: "seal", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "test"}, Path: "seal.json", Content: `{"seal":1,"spec_hash":"sha256:test"}`}
	if err := f.repo.RecordDocuments(ctx, []trace.Document{seal}); err != nil {
		t.Fatal(err)
	}
	reviewer := f.turn(t, "reviewer1", "reviewer", "review1")
	reviewerTools := tools(t, f, "reviewer1", reviewer, start)
	if _, has := reviewerTools[questions.AmendTool]; has {
		t.Fatal("a unit reviewer holds amend")
	}
	if got := call(t, reviewerTools[questions.AskTool], `{"question":"The plan names no check for resume. Should it?"}`); !strings.Contains(got, `"question":"1"`) {
		t.Fatal(got)
	}
	manager := f.turn(t, "manager", trace.Manager, "manager1")
	route := tools(t, f, "manager", manager, start)[questions.RouteAmendmentTool]
	valid := `{"question":"1","citations":["plan#resume"],"change":"Add a check","reason":"Review found a gap"}`
	before := f.head(t)
	if got := call(t, route, valid); !strings.Contains(got, "building or assembled") {
		t.Fatal(got)
	}
	if got := f.head(t); got != before {
		t.Fatal("invalid lifecycle changed trace")
	}
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "building", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "test"}
	if _, err := f.repo.SetFeatureState(ctx, h, "building", "test"); err != nil {
		t.Fatal(err)
	}
	unit := trace.UnitSubject("resume")
	_, err := f.repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "reviewing", Revision: 1, Project: project, Workstream: stream, Unit: "resume", At: start, Actor: owner, Cause: "test"}, Subject: unit, To: "reviewing", Reason: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	before = f.head(t)
	for _, bad := range []string{`{"question":"1","citations":["spec#9"],"change":"x","reason":"y"}`, `{"question":"1","citations":["plan#missing"],"change":"x","reason":"y"}`} {
		if got := call(t, route, bad); !strings.Contains(got, `"recorded":false`) {
			t.Fatal(got)
		}
	}
	if got := f.head(t); got != before {
		t.Fatal("invalid citation changed trace")
	}
	if got := call(t, route, valid); !strings.Contains(got, `"amendment":"1"`) {
		t.Fatal(got)
	}
	if got := call(t, route, valid); !strings.Contains(got, `"amendment":"1"`) {
		t.Fatal(got)
	}
	requests, err := trace.Read[trace.Amendment](f.repo, stream)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests %+v: %v", requests, err)
	}
	if requests[0].Requester.ID != "reviewer1" || requests[0].Actor.ID != "manager" || requests[0].QuestionID != "1" || requests[0].Unit != "resume" {
		t.Fatalf("routed %+v", requests[0])
	}
	if states(t, f)["1"].State != trace.QuestionRouted {
		t.Fatal("question was not routed")
	}
	state, err := f.repo.Workflow(stream, unit)
	if err != nil || state.Value != "waiting" {
		t.Fatalf("reviewer state %+v: %v", state, err)
	}
}

func (f fixture) turn(t *testing.T, agent, role, turn string) coreadapter.Scope {
	t.Helper()
	ctx := context.Background()
	header := func(kind, id string) trace.Header {
		return trace.Header{Schema: "osmia.trace." + kind, Version: trace.Version, ID: id, Revision: 1, Project: project, Workstream: stream, At: start, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "test", Depth: 1}
	}
	if err := f.repo.CreateThread(ctx, trace.Agent{Header: header("agent", agent), Role: role, ThreadID: agent + "_thread"}); err != nil {
		t.Fatal(err)
	}
	req := trace.TurnRequest{Header: header("turn-request", "request_"+turn), AgentID: agent, ThreadID: agent + "_thread", TurnID: turn,
		Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, SystemPrompt: "You are the " + role + ".", Prompt: "Work"}
	req.Unit = "resume"
	if _, err := f.repo.EnqueueTurn(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ClaimTurn(ctx, stream, agent, "token_"+turn, "/owned/"+turn, start); err != nil {
		t.Fatal(err)
	}
	return coreadapter.Scope{Project: string(project), Workstream: string(stream), Unit: "resume", Thread: agent + "_thread", Turn: turn, Role: role}
}

func (f fixture) head(t *testing.T) string {
	t.Helper()
	var counts []int
	for _, s := range []config.WorkstreamID{"", stream, other} {
		n, err := f.repo.CommitCount(string(s))
		if err != nil {
			t.Fatal(err)
		}
		counts = append(counts, n)
	}
	return fmt.Sprint(counts)
}

func tools(t *testing.T, f fixture, agent string, scope coreadapter.Scope, now time.Time) map[string]coreadapter.Tool {
	t.Helper()
	list, err := questions.Tools(f.repo, agent, scope, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if scope.Role == trace.Manager {
		for _, s := range []config.WorkstreamID{stream, other} {
			qs, err := f.repo.Questions(s)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range qs {
				if q.State == trace.QuestionOpen {
					decideFallback(t, f.repo, s, q.Asked.ID)
				}
			}
		}
		list = decided(t, f.repo, stream, list)
	}
	out := map[string]coreadapter.Tool{}
	for _, tool := range list {
		if tool.Effect != coreadapter.ToolMemory || tool.Handle == nil || !json.Valid(tool.InputSchema) {
			t.Fatalf("tool %s: %+v", tool.Name, tool)
		}
		out[tool.Name] = tool
	}
	return out
}

func call(t *testing.T, tool coreadapter.Tool, input string) string {
	t.Helper()
	out, err := tool.Handle(context.Background(), json.RawMessage(input))
	if err != nil {
		t.Fatalf("%s %s: %v", tool.Name, input, err)
	}
	return string(out)
}

func states(t *testing.T, f fixture) map[string]trace.QuestionState {
	t.Helper()
	list, err := f.repo.Questions(stream)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]trace.QuestionState{}
	for _, q := range list {
		out[q.Asked.ID] = q
	}
	return out
}

func TestResolveCitations(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	manager := f.turn(t, "manager", trace.Manager, "manager1")
	mason := f.turn(t, "mason1", "mason", "build1")
	if _, err := f.repo.Ask(ctx, "mason1", mason, "Where does state live?", start); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.AnswerQuestion(ctx, "manager", manager, "1", "In files.", []string{"charter#2"}, start); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"charter#1", "charter#2", "ruling#1", "spec#1", "spec#2", "plan#resume"} {
		if err := questions.Resolve(ctx, f.repo, stream, c); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	for c, reason := range map[string]string{
		"charter#3":        "the charter has no rule numbered 3 exactly once",
		"charter#9":        "the charter has no rule numbered 9 exactly once",
		"charter#0":        "it is not one of " + questions.CitationForms,
		"kb/store.md":      "it is not one of " + questions.CitationForms,
		"kb/../charter.md": "it is not one of " + questions.CitationForms,
		"ruling#2":         "this workstream records no ruling 2",
		"spec#3":           "the spec has no acceptance criterion numbered 3 exactly once",
		"plan#upload":      "the plan has no unit upload exactly once",
		"the code":         "it is not one of " + questions.CitationForms,
		"":                 "it is not one of " + questions.CitationForms,
	} {
		var unresolved *questions.Unresolved
		if err := questions.Resolve(ctx, f.repo, stream, c); !errors.As(err, &unresolved) || unresolved.Reason != reason || unresolved.Citation != c {
			t.Errorf("%q: %v, want reason %q", c, err, reason)
		}
	}
	for c, reason := range map[string]string{
		"ruling#1":    "this workstream records no ruling 1",
		"spec#1":      "this workstream has no recorded spec",
		"plan#resume": "this workstream has no recorded plan",
	} {
		var unresolved *questions.Unresolved
		if err := questions.Resolve(ctx, f.repo, other, c); !errors.As(err, &unresolved) || unresolved.Reason != reason {
			t.Errorf("%q in another workstream: %v, want reason %q", c, err, reason)
		}
	}
}

func TestToolDescriptionsAndGuidanceNameTheManager(t *testing.T) {
	f := setup(t)
	var texts []string
	for _, role := range []string{trace.Manager, "mason", "reviewer", "architect", "committee"} {
		list, err := questions.Tools(f.repo, role+"1", f.turn(t, role+"1", role, "turn_"+role), time.Now)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range list {
			texts = append(texts, tool.Name+": "+tool.Description)
		}
	}
	texts = append(texts, questions.Guidance)
	var asked bool
	for _, text := range texts {
		asked = asked || strings.HasPrefix(text, "ask: Ask the manager a question")
	}
	if !asked {
		t.Fatal("the ask tool does not tell its caller to ask the manager")
	}
}

func TestToolsFollowTheRole(t *testing.T) {
	f := setup(t)
	names := func(scope coreadapter.Scope, agent string) []string {
		list, err := questions.Tools(f.repo, agent, scope, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tool := range list {
			out = append(out, tool.Name)
		}
		return out
	}
	if got := names(f.turn(t, "manager", trace.Manager, "manager1"), "manager"); !reflect.DeepEqual(got, questions.ManagerTools) || strings.Contains(strings.Join(got, " "), "ask") {
		t.Fatalf("manager tools: %v", got)
	}
	for _, role := range []string{"mason", "reviewer", "architect", "committee", "foreman"} {
		want := []string{"ask"}
		if got := names(f.turn(t, role+"1", role, "turn_"+role), role+"1"); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s tools: %v", role, got)
		}
	}
	if _, err := questions.Tools(nil, "manager", coreadapter.Scope{}, time.Now); err == nil {
		t.Fatal("tools without a trace")
	}
}

type askedFixture struct {
	fixture
	mason, reviewer, managerScope coreadapter.Scope
	manager                       map[string]coreadapter.Tool
}

func askedQuestions(t *testing.T) askedFixture {
	t.Helper()
	f := setup(t)
	a := askedFixture{
		fixture:      f,
		managerScope: f.turn(t, "manager", trace.Manager, "manager1"),
		mason:        f.turn(t, "mason1", "mason", "build1"),
		reviewer:     f.turn(t, "reviewer1", "reviewer", "review1"),
	}
	call(t, tools(t, f, "mason1", a.mason, start.Add(time.Minute))["ask"], `{"question":"Where does state live?"}`)
	call(t, tools(t, f, "reviewer1", a.reviewer, start.Add(2*time.Minute))["ask"], `{"question":"Is the log format fixed?"}`)
	a.manager = tools(t, f, "manager", a.managerScope, start.Add(time.Hour))
	return a
}

func (a askedFixture) deliverer(profiles map[string]int) *questions.Deliverer {
	return &questions.Deliverer{Repository: a.repo, Now: func() time.Time { return start.Add(2 * time.Hour) },
		Profile: func(role, _ string) (coreadapter.Profile, error) {
			profiles[role]++
			return coreadapter.Profile{Name: "strong", Backend: "fake", Model: "for-" + role}, nil
		}}
}

func TestAskRecordsTheQuestionAndRefusesASecondInTheSameTurn(t *testing.T) {
	f := setup(t)
	masonScope := f.turn(t, "mason1", "mason", "build1")
	reviewerScope := f.turn(t, "reviewer1", "reviewer", "review1")
	if got := call(t, tools(t, f, "mason1", masonScope, start.Add(time.Minute))["ask"], `{"question":"Where does state live?"}`); got != `{"recorded":true,"question":"1","next":"End your turn now. The answer arrives as your next turn on this thread."}` {
		t.Fatalf("ask: %s", got)
	}
	if got := call(t, tools(t, f, "mason1", masonScope, start.Add(time.Minute))["ask"], `{"question":"And the key?"}`); got != `{"recorded":false,"reason":"this turn already asked question 1; end the turn, the answer arrives as your next turn"}` {
		t.Fatalf("second ask: %s", got)
	}
	if got := call(t, tools(t, f, "reviewer1", reviewerScope, start.Add(2*time.Minute))["ask"], `{"question":"Is the log format fixed?"}`); !strings.Contains(got, `"question":"2"`) {
		t.Fatalf("reviewer ask: %s", got)
	}
}

func TestAskRejectsAnUnknownField(t *testing.T) {
	f := setup(t)
	scope := f.turn(t, "mason1", "mason", "build1")
	if _, err := tools(t, f, "mason1", scope, start)["ask"].Handle(context.Background(), json.RawMessage(`{"question":"x","thread":"other"}`)); err == nil {
		t.Fatal("ask accepted an unknown field")
	}
}

func TestRefusedManagerCallsCommitNothingAndLeaveQuestionsOpen(t *testing.T) {
	a := askedQuestions(t)
	before := a.head(t)
	for _, c := range [][3]string{
		{"answer", `{"question":"1","text":"In files.","citations":[]}`, `{"recorded":false,"reason":"an answer needs at least one citation; escalate a question the record does not settle"}`},
		{"answer", `{"question":"1","text":"In files.","citations":["kb/store.md"]}`, `{"recorded":false,"reason":"citation \"kb/store.md\" does not resolve: it is not one of ` + questions.CitationForms + `"}`},
		{"answer", `{"question":"1","text":"In files.","citations":["the code"]}`, `{"recorded":false,"reason":"citation \"the code\" does not resolve: it is not one of ` + questions.CitationForms + `"}`},
		{"answer", `{"question":"1","text":"In files.","citations":["spec#9"]}`, `{"recorded":false,"reason":"citation \"spec#9\" does not resolve: the spec has no acceptance criterion numbered 9 exactly once"}`},
		{"answer", `{"question":"1","text":"In files.","citations":["charter#2","charter#9"]}`, `{"recorded":false,"reason":"citation \"charter#9\" does not resolve: the charter has no rule numbered 9 exactly once"}`},
		{"answer", `{"question":"1","text":"In files.","citations":["charter#3"]}`, `{"recorded":false,"reason":"citation \"charter#3\" does not resolve: the charter has no rule numbered 3 exactly once"}`},
		{"answer", `{"question":"5","text":"In files.","citations":["charter#2"]}`, `{"recorded":false,"reason":"there is no question 5 in this workstream"}`},
		{"route_amendment", `{"question":"1","citations":["spec#1"],"change":"Amend criterion 1.","reason":"Needed"}`, `{"recorded":false,"reason":"this workstream has no seal"}`},
		{"route_amendment", `{"question":"1","citations":["spec#9"],"change":"Amend","reason":"Needed"}`, `{"recorded":false,"reason":"citation \"spec#9\" does not resolve: the spec has no acceptance criterion numbered 9 exactly once"}`},
		{"propose_charter", `{"question":"1","rule":"Every upload resumes."}`, `{"recorded":false,"reason":"question 1 has no ruling from the owner; only a ruling the owner gave can become a charter rule"}`},
	} {
		if got := call(t, a.manager[c[0]], c[1]); got != c[2] {
			t.Fatalf("%s %s:\n%s\nwant\n%s", c[0], c[1], got, c[2])
		}
	}
	if s := states(t, a.fixture); s["1"].State != trace.QuestionOpen || s["2"].State != trace.QuestionOpen || a.head(t) != before {
		t.Fatalf("refusals changed a question or committed: %+v", s)
	}
}

func TestDelivererLeavesOpenQuestionsUndelivered(t *testing.T) {
	a := askedQuestions(t)
	profiles := map[string]int{}
	if err := a.deliverer(profiles).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if th, _ := a.repo.Thread(stream, "mason1"); len(th.Turns) != 1 || len(profiles) != 0 {
		t.Fatalf("an open question was delivered: %+v", th.Turns)
	}
}

func TestAnswerIsRecordedOnceAndAnsweredQuestionsRefuseASecond(t *testing.T) {
	a := askedQuestions(t)
	if got := call(t, a.manager["answer"], `{"question":"1","text":"In files under the root.","citations":["charter#2","spec#1"]}`); got != `{"recorded":true,"question":"1","next":"The answer is delivered to the asker as its next turn."}` {
		t.Fatalf("answer: %s", got)
	}
	if got := call(t, a.manager["answer"], `{"question":"1","text":"In a database.","citations":["charter#1"]}`); got != `{"recorded":false,"reason":"question 1 is already answered"}` {
		t.Fatalf("second answer: %s", got)
	}
}

func TestEscalatedQuestionOnlyTheOwnersRulingAnswers(t *testing.T) {
	a := askedQuestions(t)
	if got := call(t, a.manager["escalate"], `{"questions":["2"],"rephrasing":"Is the log format part of the contract?","blocked":"The review of the upload unit.","options":["Fixed","Free"],"recommendation":"Fixed."}`); got != `{"recorded":true,"batch":"escalation_2","questions":["2"]}` {
		t.Fatalf("escalate: %s", got)
	}
	if got := call(t, a.manager["answer"], `{"question":"2","text":"Fixed.","citations":["charter#1"]}`); got != `{"recorded":false,"reason":"question 2 is escalated to the owner; only the owner's ruling answers it"}` {
		t.Fatalf("answer after escalation: %s", got)
	}
}

func TestQuestionsNotAskedThroughAskCannotBeAnsweredOrEscalated(t *testing.T) {
	a := askedQuestions(t)
	ctx := context.Background()
	unasked := trace.Header{Schema: "osmia.trace.question", Version: trace.Version, ID: "unasked", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "import"}
	if err := a.repo.Append(ctx, trace.Question{Header: unasked, AskedBy: trace.Actor{Kind: "agent", ID: "reviewer1"}, Thread: "reviewer1_thread", Turn: "review1", Question: "A question recorded without ask"}); err != nil {
		t.Fatal(err)
	}
	unasked.Schema, unasked.ID = "osmia.trace.ruling", "unasked-ruling"
	if err := a.repo.Append(ctx, trace.Ruling{Header: unasked, QuestionID: "unasked", QuestionRevision: 1, Decision: "Owner ruled", ReturnedAnswer: "Not yet relayed"}); err != nil {
		t.Fatal(err)
	}
	refused := `{"recorded":false,"reason":"question unasked was not asked through ask and cannot be chosen for"}`
	if got := call(t, a.manager["answer"], `{"question":"unasked","text":"x","citations":["charter#1"]}`); got != refused {
		t.Fatalf("answer to an unasked question: %s", got)
	}
	if got := call(t, a.manager["escalate"], `{"questions":["unasked"],"rephrasing":"r","blocked":"b","options":[],"recommendation":"c"}`); got != refused {
		t.Fatalf("escalation of an unasked question: %s", got)
	}
}

func TestDelivererQueuesTheAnswerAsTheAskersNextTurn(t *testing.T) {
	a := askedQuestions(t)
	ctx := context.Background()
	call(t, a.manager["answer"], `{"question":"1","text":"In files under the root.","citations":["charter#2","spec#1"]}`)
	profiles := map[string]int{}
	d := a.deliverer(profiles)
	for range 3 {
		if err := d.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	th, err := a.repo.Thread(stream, "mason1")
	if err != nil || len(th.Turns) != 2 {
		t.Fatalf("answer turns: %+v %v", th.Turns, err)
	}
	req := th.Turns[1].Request
	wantPrompt := "Answer to your question 1.\n\n<<< osmia:question | asker (copied by Osmia) | bytes=22 >>>\n| Where does state live?\n<<< /osmia:question >>>\n<<< osmia:answer | manager | bytes=24 >>>\n| In files under the root.\n<<< /osmia:answer >>>\n<<< osmia:citations | manager | bytes=16 >>>\n| charter#2\n| spec#1\n<<< /osmia:citations >>>\n"
	if req.TurnID != "answer_1" || req.TurnID != questions.TurnID("1") || req.ID != "request_answer_1" || req.AgentID != "mason1" || req.ThreadID != "mason1_thread" || req.Unit != "resume" ||
		req.Prompt != wantPrompt || req.SystemPrompt != "You are the mason." || req.Actor != questions.Actor || req.Cause != "question_1_answered" ||
		req.Profile != (coreadapter.Profile{Name: "strong", Backend: "fake", Model: "for-mason"}) || !req.At.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("answer turn: %+v", req)
	}
	if !reflect.DeepEqual(profiles, map[string]int{"mason": 1}) {
		t.Fatalf("profile lookups: %v", profiles)
	}
}

func TestDelivererSkipsSkippedWorkstreamsAndEscalatedQuestions(t *testing.T) {
	a := askedQuestions(t)
	ctx := context.Background()
	call(t, a.manager["answer"], `{"question":"1","text":"In files.","citations":["charter#2"]}`)
	call(t, a.manager["escalate"], `{"questions":["2"],"rephrasing":"Is the log format part of the contract?","blocked":"The review.","options":["Fixed","Free"],"recommendation":"Fixed."}`)
	d := a.deliverer(map[string]int{})
	d.Skip = func(config.WorkstreamID) (bool, error) { return true, nil }
	if err := d.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if th, _ := a.repo.Thread(stream, "mason1"); len(th.Turns) != 1 {
		t.Fatalf("a skipped workstream was delivered: %+v", th.Turns)
	}
	d.Skip = nil
	if err := d.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if th, _ := a.repo.Thread(stream, "reviewer1"); len(th.Turns) != 1 {
		t.Fatalf("an escalated question was delivered: %+v", th.Turns)
	}
}

func TestDeliverQueuesNothingForAnUndeliverableQuestion(t *testing.T) {
	a := askedQuestions(t)
	ctx := context.Background()
	call(t, a.manager["answer"], `{"question":"1","text":"In files.","citations":["charter#2"]}`)
	if err := a.deliverer(map[string]int{}).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	noProfile := func(string, string) (coreadapter.Profile, error) {
		t.Error("profile looked up for an undeliverable question")
		return coreadapter.Profile{}, nil
	}
	delivered := states(t, a.fixture)["1"]
	unruled, stranger := delivered, delivered
	unruled.Ruling, stranger.Asked.AskedBy.ID = nil, "nobody"
	for name, q := range map[string]trace.QuestionState{"no ruling": unruled, "unknown agent": stranger, "already delivered": delivered} {
		if queued, err := questions.Deliver(ctx, a.repo, q, noProfile, start); queued || err != nil {
			t.Fatalf("%s: queued %v, %v", name, queued, err)
		}
	}
}

func TestDelivererFailsWithoutAProfileAndQueuesNothing(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	manager := f.turn(t, "manager", trace.Manager, "manager1")
	if _, err := f.repo.Ask(ctx, "mason1", f.turn(t, "mason1", "mason", "build1"), "Where?", start); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.AnswerQuestion(ctx, "manager", manager, "1", "In files.", []string{"charter#2"}, start); err != nil {
		t.Fatal(err)
	}
	broken := &questions.Deliverer{Repository: f.repo, Now: time.Now, Profile: func(string, string) (coreadapter.Profile, error) {
		return coreadapter.Profile{}, errors.New("no profile")
	}}
	if err := broken.Pass(ctx); err == nil || !strings.Contains(err.Error(), "question 1") || !strings.Contains(err.Error(), "profile of role mason: no profile") {
		t.Fatalf("pass without a profile: %v", err)
	}
	if th, _ := f.repo.Thread(stream, "mason1"); len(th.Turns) != 1 {
		t.Fatalf("delivered without a profile: %+v", th.Turns)
	}
}

func TestAnUnconfiguredDelivererRefusesToRun(t *testing.T) {
	if err := (&questions.Deliverer{}).Pass(context.Background()); err == nil {
		t.Fatal("an unconfigured deliverer passed")
	}
}

type fakeTurns struct {
	result coreadapter.SessionResult
	err    error
	during func()
}

func (f *fakeTurns) Run(context.Context, coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	if f.during != nil {
		f.during()
	}
	return f.result, f.err
}

type resumableTurns struct {
	fakeTurns
	checked int
}

func (r *resumableTurns) CheckResume(context.Context, coreadapter.Profile, coreadapter.Profile, coreadapter.BackendSession) error {
	r.checked++
	return nil
}

func TestTurnThatAskedEndsWaiting(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	asking := f.turn(t, "mason1", "mason", "build1")
	quiet := f.turn(t, "mason2", "mason", "build2")
	failure := errors.New("backend failed")
	inner := &fakeTurns{result: coreadapter.SessionResult{FinalResponse: "I asked.", Outcome: &coreadapter.Outcome{Status: "done", Report: "Finished"}}, err: failure}
	inner.during = func() {
		if _, err := f.repo.Ask(ctx, "mason1", asking, "Where does state live?", start); err != nil {
			t.Error(err)
		}
	}
	turns := &questions.Turns{Turns: inner, Repository: f.repo}
	got, err := turns.Run(ctx, coreadapter.PreparedTurn{Scope: asking})
	if !errors.Is(err, failure) || got.FinalResponse != "I asked." || got.Outcome == nil || *got.Outcome != (coreadapter.Outcome{Status: "waiting", Report: "Asked question 1"}) {
		t.Fatalf("asking turn: %+v %v", got.Outcome, err)
	}
	inner.during, inner.err = nil, nil
	if got, err := turns.Run(ctx, coreadapter.PreparedTurn{Scope: quiet}); err != nil || got.Outcome == nil || got.Outcome.Status != "done" {
		t.Fatalf("turn that did not ask: %+v %v", got.Outcome, err)
	}
	later, namesake := asking, quiet
	later.Turn, namesake.Turn = "later", asking.Turn
	for _, scope := range []coreadapter.Scope{later, namesake} {
		if got, err := turns.Run(ctx, coreadapter.PreparedTurn{Scope: scope}); err != nil || got.Outcome == nil || got.Outcome.Status != "done" {
			t.Fatalf("turn %s of %s: %+v %v", scope.Turn, scope.Thread, got.Outcome, err)
		}
	}
	inner.result.Outcome = nil
	if got, err := turns.Run(ctx, coreadapter.PreparedTurn{Scope: quiet}); err != nil || got.Outcome != nil {
		t.Fatalf("turn without an outcome: %+v %v", got.Outcome, err)
	}
	if _, err := (&questions.Turns{}).Run(ctx, coreadapter.PreparedTurn{Scope: quiet}); err == nil {
		t.Fatal("unconfigured turns ran")
	}

	if err := turns.CheckResume(ctx, coreadapter.Profile{}, coreadapter.Profile{}, coreadapter.BackendSession{}); !errors.Is(err, coreadapter.ErrResumeUnavailable) {
		t.Fatalf("resume check without a checker: %v", err)
	}
	resumable := &resumableTurns{}
	if err := (&questions.Turns{Turns: resumable, Repository: f.repo}).CheckResume(ctx, coreadapter.Profile{}, coreadapter.Profile{}, coreadapter.BackendSession{}); err != nil || resumable.checked != 1 {
		t.Fatalf("resume check: %v, %d calls", err, resumable.checked)
	}
}

func TestRelayRulingDeliversToEachAsker(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	manager := tools(t, f, "manager", f.turn(t, "manager", trace.Manager, "manager1"), start.Add(time.Hour))
	for agent, question := range map[string]string{"mason1": "Where does state live?", "reviewer1": "Is the log format fixed?"} {
		role := strings.TrimSuffix(agent, "1")
		if _, err := f.repo.Ask(ctx, agent, f.turn(t, agent, role, "turn_"+agent), question, start); err != nil {
			t.Fatal(err)
		}
	}
	list, err := f.repo.Questions(stream)
	if err != nil || len(list) != 2 {
		t.Fatalf("questions: %+v %v", list, err)
	}
	ids := map[string]string{}
	for _, q := range list {
		ids[q.Asked.AskedBy.ID] = q.Asked.ID
	}
	call(t, manager["escalate"], `{"questions":["1","2"],"rephrasing":"Are state and logs part of the contract?","blocked":"Both units.","options":[],"recommendation":"Yes."}`)
	d := &questions.Deliverer{Repository: f.repo, Now: func() time.Time { return start.Add(3 * time.Hour) },
		Profile: func(string, string) (coreadapter.Profile, error) {
			return coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, nil
		}}
	turns := func(agent string) []trace.QueuedTurn {
		t.Helper()
		th, err := f.repo.Thread(stream, agent)
		if err != nil {
			t.Fatal(err)
		}
		return th.Turns
	}

	if got := call(t, manager["relay_ruling"], `{"question":"1","text":"Both are fixed.","scope":"local"}`); got != `{"recorded":false,"reason":"question 1 has no ruling from the owner to relay"}` {
		t.Fatalf("relay before the ruling: %s", got)
	}
	if _, err := f.repo.Rule(ctx, 1, "Both are part of the contract.", owner, start.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := d.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(turns("mason1")) != 1 || len(turns("reviewer1")) != 1 {
		t.Fatal("an unrelayed ruling was delivered")
	}
	before := f.head(t)
	for input, want := range map[string]string{
		`{"question":"1","text":"Both are fixed.","scope":"project"}`: `{"recorded":false,"reason":"scope must be local, for the askers only, or notify, for a notice to the whole project"}`,
		`{"question":"1","text":"","scope":"local"}`:                  `{"recorded":false,"reason":"text is required: the owner's ruling as the askers should read it"}`,
	} {
		if got := call(t, manager["relay_ruling"], input); got != want {
			t.Fatalf("relay %s:\n%s\nwant\n%s", input, got, want)
		}
	}
	if _, err := manager["relay_ruling"].Handle(ctx, json.RawMessage(`{"question":"1","text":"x","scope":"local","to":"mason1"}`)); err == nil {
		t.Fatal("relay_ruling accepted an unknown field")
	}
	if got := f.head(t); got != before {
		t.Fatalf("a refused relay committed: %s, was %s", got, before)
	}
	if got := call(t, manager["relay_ruling"], `{"question":"2","text":"State and the log format are both fixed.","scope":"notify"}`); got != `{"recorded":true,"questions":["1","2"],"scope":"notify","next":"The ruling is delivered to each asker as its next turn."}` {
		t.Fatalf("relay: %s", got)
	}
	if got := call(t, manager["relay_ruling"], `{"question":"1","text":"Again.","scope":"local"}`); got != `{"recorded":false,"reason":"question 1 is already answered"}` {
		t.Fatalf("second relay: %s", got)
	}
	for range 2 {
		if err := d.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for agent, question := range map[string]string{"mason1": "Where does state live?", "reviewer1": "Is the log format fixed?"} {
		got := turns(agent)
		id := ids[agent]
		want := "The owner ruled on your question " + id + ". The manager relays the ruling.\n\n<<< osmia:question | asker (copied by Osmia) | bytes=" + fmt.Sprint(len(question)) + " >>>\n| " + question + "\n<<< /osmia:question >>>\n<<< osmia:owner_response | owner (copied by Osmia) | bytes=30 >>>\n| Both are part of the contract.\n<<< /osmia:owner_response >>>\n<<< osmia:returned_answer | manager relay | bytes=40 >>>\n| State and the log format are both fixed.\n<<< /osmia:returned_answer >>>\n"
		if len(got) != 2 || got[1].Request.TurnID != "answer_"+id || got[1].Request.ThreadID != agent+"_thread" || got[1].Request.Prompt != want || got[1].Request.Cause != "question_"+id+"_answered" {
			t.Fatalf("%s turns: %+v", agent, got)
		}
	}
}

func TestProposeCharterFromAnOwnerRuling(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	mason := f.turn(t, "mason1", "mason", "build1")
	if _, err := f.repo.Ask(ctx, "mason1", mason, "Must uploads resume?", start); err != nil {
		t.Fatal(err)
	}
	reviewer := f.turn(t, "reviewer1", "reviewer", "review1")
	if _, err := f.repo.Ask(ctx, "reviewer1", reviewer, "Is every change tested?", start); err != nil {
		t.Fatal(err)
	}
	manager := tools(t, f, "manager", f.turn(t, "manager", trace.Manager, "manager1"), start)
	if got := call(t, manager["answer"], `{"question":"2","text":"Yes.","citations":["charter#1"]}`); !strings.Contains(got, `"recorded":true`) {
		t.Fatal(got)
	}
	if got := call(t, manager["escalate"], `{"questions":["1"],"rephrasing":"Must uploads resume?","blocked":"The resume unit.","options":[],"recommendation":"Yes."}`); !strings.Contains(got, `"recorded":true`) {
		t.Fatal(got)
	}
	if _, err := f.repo.Rule(ctx, 1, "Uploads must always resume.", owner, start); err != nil {
		t.Fatal(err)
	}
	before := f.head(t)
	for _, c := range [][2]string{
		{`{"question":"9","rule":"Uploads resume."}`, "there is no question 9 in this workstream"},
		{`{"question":"2","rule":"Uploads resume."}`, "question 2 has no ruling from the owner; only a ruling the owner gave can become a charter rule"},
		{`{"question":"1","rule":" "}`, "rule is required: the standing rule as the charter should state it"},
		{`{"question":"1","rule":"Uploads\nresume."}`, "rule must be one line: a charter rule is one numbered item"},
		{`{"question":"1","rule":"Uploads resume. <!-- always"}`, "rule must not contain an HTML comment marker"},
	} {
		if got, want := call(t, manager["propose_charter"], c[0]), `{"recorded":false,"reason":"`+c[1]+`"}`; got != want {
			t.Fatalf("propose_charter %s:\n%s\nwant\n%s", c[0], got, want)
		}
	}
	if got := f.head(t); got != before {
		t.Fatalf("a refused proposal committed: %s, was %s", got, before)
	}
	if got := call(t, manager["propose_charter"], `{"question":"1","rule":" Uploads resume. "}`); got != `{"recorded":true,"question":"1","number":4,"next":"The owner ratifies or declines the proposal; make it the attention of your status until they do."}` {
		t.Fatalf("propose_charter: %s", got)
	}
	recorded := f.head(t)
	if got := call(t, manager["propose_charter"], `{"question":"1","rule":"Uploads always resume."}`); got != `{"recorded":false,"reason":"the owner's ruling on question 1 already has a charter proposal, which is proposed"}` {
		t.Fatalf("second proposal: %s", got)
	}
	if got := f.head(t); got != recorded {
		t.Fatal("a second proposal committed")
	}
	statuses, err := f.repo.Statuses()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statuses {
		want := []trace.OwnerGate{}
		if s.Workstream == stream {
			want = []trace.OwnerGate{{Kind: "charter", Reference: "1"}}
		}
		if !reflect.DeepEqual(s.Gates, want) {
			t.Fatalf("gates of %s: %+v", s.Workstream, s.Gates)
		}
	}

	if err := f.repo.Close(); err != nil {
		t.Fatal(err)
	}
	f.repo, err = trace.Open(f.root, f.project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.repo.Close() })
	proposals, err := f.repo.CharterProposals()
	if err != nil || len(proposals) != 1 {
		t.Fatalf("proposals %+v: %v", proposals, err)
	}
	p := proposals[0]
	want := trace.CharterProposal{Question: "1", Ruling: "workstreams/" + string(stream) + "/questions/1/rulings.jsonl", RulingRevision: 1, OwnerResponse: "Uploads must always resume.", Rule: "Uploads resume.", Number: 4}
	if p.Workstream != stream || p.Proposal != want || p.State.Value != trace.CharterProposed || p.Proposed.Path != "questions/1/charter.json" || p.Proposed.Actor != (trace.Actor{Kind: "agent", ID: "manager"}) || p.Latest.Revision != 1 {
		t.Fatalf("proposal %+v", p)
	}
}

func (f fixture) unitlessTurn(t *testing.T, agent, role, turn string) coreadapter.Scope {
	t.Helper()
	ctx := context.Background()
	header := func(kind, id string) trace.Header {
		return trace.Header{Schema: "osmia.trace." + kind, Version: trace.Version, ID: id, Revision: 1, Project: project, Workstream: stream, At: start, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "test", Depth: 1}
	}
	if err := f.repo.CreateThread(ctx, trace.Agent{Header: header("agent", agent), Role: role, ThreadID: agent}); err != nil {
		t.Fatal(err)
	}
	f.claim(t, agent, turn)
	return coreadapter.Scope{Project: string(project), Workstream: string(stream), Thread: agent, Turn: turn, Role: role}
}

func (f fixture) claim(t *testing.T, agent, turn string) {
	t.Helper()
	ctx := context.Background()
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "request_" + turn, Revision: 1, Project: project, Workstream: stream, At: start, Actor: trace.Actor{Kind: "service", ID: "controller"}, Cause: "test", Depth: 1},
		AgentID: agent, ThreadID: agent, TurnID: turn, Profile: coreadapter.Profile{Name: "default", Backend: "fake", Model: "test"}, SystemPrompt: "You resolve conflicts.", Prompt: "Resolve"}
	if _, err := f.repo.EnqueueTurn(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ClaimTurn(ctx, stream, agent, "token_"+turn, "/owned/"+turn, start); err != nil {
		t.Fatal(err)
	}
}

func upstreamMoved(t *testing.T, f fixture) []trace.OutboxEntry {
	t.Helper()
	outbox, err := f.repo.Outbox(stream)
	if err != nil {
		t.Fatal(err)
	}
	var out []trace.OutboxEntry
	for _, e := range outbox {
		if e.Event.Kind == trace.UpstreamMovedKind {
			out = append(out, e)
		}
	}
	return out
}

const driftAmendInput = `{"citations":["spec#1"],"change":"Resume from the upstream checkpoint","reason":"Upstream now checkpoints uploads itself"}`

var driftMove = trace.UpstreamMove{Drift: 2, From: "1111111111111111111111111111111111111111", To: "2222222222222222222222222222222222222222"}

type driftFixture struct {
	fixture
	unit  string
	mason coreadapter.Scope
}

func newDriftFixture(t *testing.T) *driftFixture {
	t.Helper()
	f := setup(t)
	ctx := context.Background()
	if _, err := f.repo.SetFeatureState(ctx, trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "building", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "test"}, "building", "test"); err != nil {
		t.Fatal(err)
	}
	unit := trace.UnitSubject("resume")
	if _, err := f.repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "reviewing", Revision: 1, Project: project, Workstream: stream, Unit: "resume", At: start, Actor: owner, Cause: "test"}, Subject: unit, To: "reviewing", Reason: "test"}}); err != nil {
		t.Fatal(err)
	}
	sealed := trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: "seal", Revision: 1, Project: project, Workstream: stream, At: start, Actor: owner, Cause: "test"}, Path: "seal.json", Content: `{"seal":1,"spec_hash":"sha256:test"}`}
	if err := f.repo.RecordDocuments(ctx, []trace.Document{sealed}); err != nil {
		t.Fatal(err)
	}
	return &driftFixture{fixture: f, unit: unit, mason: f.unitlessTurn(t, "drift-mason", "mason", "resolve-1")}
}

func (d *driftFixture) tools(t *testing.T) map[string]coreadapter.Tool {
	t.Helper()
	list, err := questions.DriftTools(d.repo, "drift-mason", d.mason, func() time.Time { return start }, driftMove)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]coreadapter.Tool{}
	for _, tool := range list {
		out[tool.Name] = tool
	}
	return out
}

func (d *driftFixture) amend(t *testing.T) {
	t.Helper()
	if got := call(t, d.tools(t)[questions.AmendTool], driftAmendInput); !strings.Contains(got, `"amendment":"1"`) || !strings.Contains(got, "Finish the resolution") {
		t.Fatal(got)
	}
}

func TestDriftMasonGetsAskAndAmendNamingTheUpstreamTip(t *testing.T) {
	d := newDriftFixture(t)
	tools := d.tools(t)
	if len(tools) != 2 || !strings.Contains(tools[questions.AmendTool].Description, driftMove.To) {
		t.Fatalf("the drift mason's tools %v", tools)
	}
	if _, ok := tools[questions.AskTool]; !ok {
		t.Fatalf("the drift mason's tools lack ask: %v", tools)
	}
}

func TestDriftMasonsAmendmentRecordsTheUpstreamMoveWithoutMovingTheUnit(t *testing.T) {
	d := newDriftFixture(t)
	d.amend(t)
	requests, err := trace.Read[trace.Amendment](d.repo, stream)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests %+v: %v", requests, err)
	}
	if a := requests[0]; a.Upstream == nil || *a.Upstream != driftMove || a.Unit != "" || a.Requester.ID != "drift-mason" || a.Role != "mason" {
		t.Fatalf("the drift mason's request %+v", a)
	}
	if state, err := d.repo.Workflow(stream, d.unit); err != nil || state.Value != "reviewing" {
		t.Fatalf("a drift mason's request moved unit resume to %+v: %v", state, err)
	}
}

func TestDriftAmendmentTellsTheManagerOnce(t *testing.T) {
	d := newDriftFixture(t)
	d.amend(t)
	moved := upstreamMoved(t, d.fixture)
	if len(moved) != 1 || moved[0].Event.ID != trace.EventID("amendment_1_filed", trace.UpstreamMovedKey(2)) {
		t.Fatalf("upstream moved events %+v", moved)
	}
	for _, want := range []string{string(stream), "drift rebase 2", driftMove.From, driftMove.To, "amendment 1 was filed by the mason"} {
		if !strings.Contains(moved[0].Event.Body, want) {
			t.Fatalf("the upstream moved event lacks %q: %s", want, moved[0].Event.Body)
		}
	}
}

func TestDriftMasonsTurnEndsDoneAfterItsAmendment(t *testing.T) {
	d := newDriftFixture(t)
	d.amend(t)
	inner := &fakeTurns{result: coreadapter.SessionResult{Outcome: &coreadapter.Outcome{Status: "done", Report: "Resolved"}}}
	if got, err := (&questions.Turns{Turns: inner, Repository: d.repo}).Run(context.Background(), coreadapter.PreparedTurn{Scope: d.mason}); err != nil || got.Outcome == nil || got.Outcome.Status != "done" {
		t.Fatalf("the drift mason's turn ended %+v: %v", got.Outcome, err)
	}
}

func TestDriftAmendmentIsNotFiledTwiceWhenTheTurnIsRecoveredAfterARestart(t *testing.T) {
	d := newDriftFixture(t)
	ctx := context.Background()
	d.amend(t)
	if err := d.repo.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	if d.repo, err = trace.Open(d.root, d.project); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.repo.Close() })
	if err := d.repo.AbandonTurn(ctx, stream, "drift-mason", "resolve-1", start); err != nil {
		t.Fatal(err)
	}
	d.claim(t, "drift-mason", "resolve-1-recover")
	d.mason.Turn = "resolve-1-recover"
	if got := call(t, d.tools(t)[questions.AmendTool], driftAmendInput); !strings.Contains(got, `"amendment":"1"`) {
		t.Fatal(got)
	}
	if requests, err := trace.Read[trace.Amendment](d.repo, stream); err != nil || len(requests) != 1 {
		t.Fatalf("requests after recovery %+v: %v", requests, err)
	}
	if moved := upstreamMoved(t, d.fixture); len(moved) != 1 {
		t.Fatalf("upstream moved events after recovery %+v", moved)
	}
}

func TestOnlyADriftMasonGetsDriftTools(t *testing.T) {
	f := setup(t)
	for name, scope := range map[string]struct {
		agent string
		scope coreadapter.Scope
	}{
		"a unit reviewer": {"reviewer1", f.turn(t, "reviewer1", "reviewer", "review1")},
		"a unit mason":    {"mason1", f.turn(t, "mason1", "mason", "build1")},
		"the manager":     {"manager", f.turn(t, "manager", trace.Manager, "manager1")},
	} {
		if _, err := questions.DriftTools(f.repo, scope.agent, scope.scope, time.Now, driftMove); err == nil {
			t.Fatalf("%s got drift tools", name)
		}
	}
}

func TestAnswerAdmissionDefersOnlyTheIneligibleQuestion(t *testing.T) {
	a := askedQuestions(t)
	ctx := context.Background()
	call(t, a.manager["answer"], `{"question":"1","text":"Use files.","citations":["spec#1"]}`)
	call(t, a.manager["answer"], `{"question":"2","text":"Use the existing format.","citations":["spec#1"]}`)
	d := a.deliverer(map[string]int{})
	d.Enqueue = func(ctx context.Context, req trace.TurnRequest) (trace.QueuedTurn, error) {
		if req.TurnID == "answer_1" {
			return trace.QueuedTurn{}, &admission.Blocked{Assessment: admission.Assessment{Disposition: admission.Unknown, Explanation: "original task authority is unavailable"}}
		}
		return a.repo.EnqueueTurn(ctx, req)
	}
	for range 2 {
		var blocked *admission.Blocked
		if err := d.Pass(ctx); !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Unknown {
			t.Fatalf("missing recoverable diagnostic: %v", err)
		}
	}
	first, err := a.repo.Thread(stream, "mason1")
	if err != nil {
		t.Fatal(err)
	}
	later, err := a.repo.Thread(stream, "reviewer1")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Turns) != 1 || len(later.Turns) != 2 || later.Turns[1].Request.TurnID != "answer_2" {
		t.Fatalf("unknown question obstructed later valid delivery: first %+v later %+v", first, later)
	}
	d.Enqueue = nil
	if err := d.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	first, err = a.repo.Thread(stream, "mason1")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Turns) != 2 || first.Turns[1].Request.TurnID != "answer_1" {
		t.Fatalf("eligible answer did not recover: %+v", first)
	}
}
