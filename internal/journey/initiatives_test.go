package journey

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type activityEntry struct {
	At      time.Time
	Summary string
	Body    struct {
		Activation, Initiative, Event, Input, Design, Outcome string
		Started                                               time.Time
	}
}

func (factory *factory) activity(id string) []activityEntry {
	factory.t.Helper()
	var out struct{ Events []activityEntry }
	if err := json.Unmarshal(factory.request(http.MethodGet, "/initiatives/"+id+"/activity", nil, http.StatusOK), &out); err != nil {
		factory.t.Fatal(err)
	}
	return out.Events
}

func (factory *factory) activated(id string, outcomes ...string) []activityEntry {
	factory.t.Helper()
	var events []activityEntry
	factory.eventually("activation of "+id, func(server.Board) bool {
		events = factory.activity(id)
		var got []string
		for _, entry := range events {
			if entry.Body.Event == "ended" {
				got = append(got, entry.Body.Outcome)
			}
		}
		if len(got) < len(outcomes) {
			return false
		}
		if !slices.Equal(got, outcomes) {
			factory.t.Fatalf("outcomes %v, want %v: %+v", got, outcomes, events)
		}
		return true
	})
	return events
}

func (factory *factory) initiative(name string, inputs ...string) string {
	factory.t.Helper()
	return factory.post("/initiatives", map[string]any{"project": factory.project, "name": name, "concern": "Protect uploads", "interval": "1h", "inputs": inputs}, http.StatusCreated)["id"].(string)
}

func (factory *factory) initiatives() []store.Initiative {
	factory.t.Helper()
	var list server.Initiatives
	if err := json.Unmarshal(factory.request(http.MethodGet, "/initiatives", nil, http.StatusOK), &list); err != nil {
		factory.t.Fatal(err)
	}
	return list.Initiatives
}

func TestInitiativesKeepTheirScheduleAcrossPauseAndRestart(test *testing.T) {
	factory := newFactory(test, nil)
	factory.request(http.MethodPut, "/pause", nil, http.StatusOK)
	id := factory.initiative("Reliability")
	valid := map[string]any{"project": factory.project, "name": "Speed", "interval": "1h", "concern": "Latency"}
	for field, bad := range map[string][]any{"project": {"absent"}, "name": {"Reliability", " ", "many\nlines"}, "concern": {"\t"}, "interval": {"59m", "721h"}, "inputs": {[]string{"mail"}}} {
		for _, value := range bad {
			request := maps.Clone(valid)
			request[field] = value
			if !strings.Contains(string(factory.request(http.MethodPost, "/initiatives", request, http.StatusConflict)), "message") {
				test.Errorf("no reason for %v", request)
			}
		}
	}
	path := "/initiatives/" + id
	factory.request(http.MethodPatch, path, map[string]string{"interval": "2h", "name": "Retries"}, http.StatusOK)
	factory.request(http.MethodPatch, path, map[string]string{"concern": " "}, http.StatusConflict)
	factory.stop()
	factory.ahead.Store(int64(9 * time.Hour))
	factory.start(journeyConfig(nil))
	defs := factory.initiatives()
	if len(defs) != 1 || defs[0].Name != "Retries" || defs[0].Concern != "Protect uploads" || defs[0].Interval != "2h" || !defs[0].Last.IsZero() || !defs[0].Next.Before(factory.now()) || len(factory.activity(id)) != 0 {
		test.Fatalf("paused definitions: %+v", defs)
	}
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		call(test, request, "finish", map[string]string{"outcome": "nothing-actionable", "reason": "No timeouts", "findings": "All uploads completed"})
		return "", nil
	})
	factory.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	events := factory.activated(id, "nothing-actionable")
	def := factory.initiatives()[0]
	if !def.Last.Equal(events[0].At) || def.Next.Sub(def.Last) != 2*time.Hour {
		test.Fatalf("start and schedule: %+v, %+v", events, def)
	}
	factory.ahead.Add(int64(time.Hour))
	other := factory.initiative("Speed")
	factory.activated(other, "nothing-actionable")
	if len(factory.agents.turnsOf("initiative")) != 2 {
		test.Error("ran before the next interval")
	}
	factory.request(http.MethodDelete, "/initiatives/"+other, nil, http.StatusNoContent)
	factory.ahead.Add(int64(time.Hour))
	factory.activated(id, "nothing-actionable", "nothing-actionable")
	if len(factory.agents.turnsOf("initiative")) != 3 {
		test.Error("unexpected activation after deletion")
	}
}

func TestAnAdvocateCanOnlyProposeOneSupportedDesign(test *testing.T) {
	factory := newFactory(test, nil)
	factory.reviseCharter("Keep uploads reliable")
	other := factory.gadgets()
	existing := factory.propose(flow.Proposal{Title: "Shared storage", Brief: "Store chunks on disk", Projects: []string{other, factory.project}})
	proposal := map[string]any{"title": "Recover lost uploads", "problem": "No checkpoint", "work": "Keep offsets", "why_now": "Growing payloads", "goal": "Reliable uploads", "documents": []string{"README", "charter.md"}, "links": []string{"https://example.org/report"}, "monitor": "Retry counts"}
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		if request.Type.Writable || request.Type.Execute || request.Type.Web || request.Type.Role != "advocate" || request.Role.Profile != "default" {
			test.Errorf("unexpected advocate permissions or profile: %+v", request.Type)
		}
		if body, err := os.ReadFile(filepath.Join(request.View, "README")); err != nil || string(body) != "widgets\n" {
			test.Errorf("view: %s, %v", body, err)
		}
		for _, text := range []string{"Keep uploads reliable", "Protect uploads", "Reliability", "telemetry_read"} {
			if !strings.Contains(request.Prompt, text) {
				test.Errorf("prompt lacks %s", text)
			}
		}
		for _, tool := range request.Tools {
			if tool.Name == "issues" || tool.Name == "reviews" {
				test.Errorf("unselected input %s", tool.Name)
			}
		}
		if got := call(test, request, "telemetry", map[string]string{"mode": "errors"}); !strings.Contains(got, "telemetry_read") {
			test.Errorf("telemetry: %s", got)
		}
		reject := func(reason string, in map[string]any) {
			if got := call(test, request, "propose", in); !strings.HasPrefix(got, "Refused: ") || !strings.Contains(got, reason) {
				test.Errorf("expected refusal about %s, got %s", reason, got)
			}
		}
		reject("list_work", proposal)
		if got := call(test, request, "list_work", nil); !strings.Contains(got, existing) || !strings.Contains(got, `"position":1`) {
			test.Errorf("work: %s", got)
		}
		if got := call(test, request, "read_brief", map[string]string{"id": existing}); got != "Store chunks on disk" {
			test.Errorf("brief: %s", got)
		}
		reject("read_suggestions", proposal)
		call(test, request, "read_suggestions", nil)
		for _, bad := range []struct {
			field  string
			value  any
			reason string
		}{{"documents", nil, "cite"}, {"observations", []string{"guessed"}, "observation"}, {"documents", []string{"../README"}, "project view"}, {"goal", " ", "goal"}} {
			in := maps.Clone(proposal)
			in[bad.field] = bad.value
			reject(bad.reason, in)
		}
		call(test, request, "propose", proposal)
		reject("already", proposal)
		return "", errors.New("session disconnected after submission")
	})
	id := factory.initiative("Reliability", "telemetry")
	events := factory.activated(id, "proposed")
	design := events[len(events)-1].Body.Design
	if events[1].Body.Event != "unavailable" || events[1].Body.Input != "telemetry" || !strings.Contains(events[1].Summary, "telemetry_read") {
		test.Fatalf("availability at start: %+v", events)
	}
	factory.request(http.MethodDelete, "/initiatives/"+id, nil, http.StatusNoContent)
	factory.request(http.MethodGet, "/initiatives/"+id+"/activity", nil, http.StatusNotFound)
	queue := factory.queue()
	if !slices.Equal(order(queue), []string{existing, design}) || queue[1].Status != "proposed" || !queue[1].Plan || !slices.Equal(queue[1].Projects, []string{factory.project}) {
		test.Fatalf("queue: %+v", queue)
	}
	brief := factory.document(design, "brief.md")
	for _, part := range []string{"Recover lost uploads", "Reliability", "No checkpoint", "README", "charter.md", "Keep offsets", "Growing payloads", "Reliable uploads", "https://example.org/report", "Retry counts"} {
		if !strings.Contains(brief, part) {
			test.Errorf("brief lacks %s: %s", part, brief)
		}
	}
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		if work := call(test, request, "list_work", nil); !strings.Contains(work, "Reliability") {
			test.Errorf("lost initiative in work: %s", work)
		}
		var memory []store.Suggestion
		if err := json.Unmarshal([]byte(call(test, request, "read_suggestions", nil)), &memory); err != nil || len(memory) != 1 || memory[0].Brief != brief || memory[0].ID != design {
			test.Errorf("memory: %+v, %v", memory, err)
		}
		proposal["repeat"] = design
		if got := call(test, request, "propose", proposal); !strings.Contains(got, "covered") {
			test.Errorf("repeat of queued suggestion: %s", got)
		}
		call(test, request, "finish", map[string]string{"outcome": "repeat-suppressed", "suggestion": design, "reason": "Still queued", "findings": "No change"})
		return "", nil
	})
	factory.activated(factory.initiative("Durability"), "repeat-suppressed")
}

func TestFailedActivationsLeaveTheNextIntervalFree(test *testing.T) {
	factory := newFactory(test, func(cfg *config.Config) { cfg.Budget.Retries = 1 })
	factory.agents.on("initiative", func(*testing.T, turns.Request) (string, error) { return "", errors.New("provider offline") })
	id := factory.initiative("Speed")
	events := factory.activated(id, "failed")
	if len(events) != 4 || events[1].Body.Event != "attempt-failed" || events[2].Body.Event != "attempt-failed" || !strings.Contains(events[2].Summary, "provider offline") {
		test.Fatalf("attempts: %+v", events)
	}
	factory.agents.on("initiative", func(*testing.T, turns.Request) (string, error) { return "", nil })
	factory.ahead.Add(int64(time.Hour))
	events = factory.activated(id, "failed", "failed")
	if len(events) != 7 || !strings.Contains(events[6].Summary, "without recording") || len(factory.board().Decisions) != 0 {
		test.Fatalf("missing outcome: %+v, %s", events, factory.describe())
	}
}

func TestAdvocateWaitsForCapacityWithoutSpendingARetry(test *testing.T) {
	factory := newFactory(test, func(cfg *config.Config) {
		cfg.Budget.Retries = 0
		cfg.Profiles["default"] = config.Profile{Agent: "claude", Model: "primary", Fallback: "backup"}
		cfg.Profiles["backup"] = config.Profile{Agent: "claude", Model: "backup"}
	})
	reset := factory.now().Add(30 * time.Minute)
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		if !factory.now().Before(reset) {
			call(test, request, "finish", map[string]string{"outcome": "nothing-actionable", "reason": "No timeouts", "findings": "Uploads completed"})
		}
		return "", &turns.Limited{Profile: request.Profile.Model, Until: reset, Why: "usage limit"}
	})
	id := factory.initiative("Reliability")
	factory.eventually("the advocate waiting for capacity", func(board server.Board) bool {
		for _, event := range factory.activity(id) {
			if event.Body.Event == "ended" {
				test.Fatalf("activation ended before reset: %+v", event)
			}
		}
		return len(board.Turns) == 1 && board.Turns[0].State == "queued" && board.Turns[0].NotBefore.Equal(reset)
	})
	factory.ahead.Add(int64(31 * time.Minute))
	events := factory.activated(id, "nothing-actionable")
	sessions := factory.agents.turnsOf("initiative")
	if len(sessions) != 3 || sessions[1].Profile.Model != "backup" || sessions[2].Turn.Attempt != 1 || len(factory.board().Decisions) != 0 {
		test.Fatalf("expected one fallback and one resumed session without a retry or decision: %d sessions, %s", len(sessions), factory.describe())
	}
	for index, entry := range events {
		if entry.Body.Activation != sessions[0].Turn.ID || (index > 0 && entry.Body.Event == "started") {
			test.Fatalf("expected a single activation: %+v", events)
		}
	}
}

func TestAdvocatesSeeTheWholeGroupWhileOneMemberRemains(test *testing.T) {
	test.Run("primary finished", func(test *testing.T) { checkRemainingMember(test, true) })
	test.Run("secondary finished", func(test *testing.T) { checkRemainingMember(test, false) })
}

func checkRemainingMember(test *testing.T, primaryFinished bool) {
	factory := newFactory(test, nil)
	factory.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	group, first, second := factory.sibling("shared-uploads")
	factory.card("ratify")
	projects := []string{factory.project, findSubject(factory.board(), second).Project}
	finished, live := first, second
	if !primaryFinished {
		finished, live = second, first
	}
	factory.post("/transition", server.TransitionRequest{Subject: finished, To: "gone"}, http.StatusOK)
	factory.stop()
	factory.start(journeyConfig(nil))
	remaining := findSubject(factory.board(), live)
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		var entries []struct {
			ID, Status string
			Projects   []string
			States     map[string]string
		}
		result := call(test, request, "list_work", nil)
		if err := json.Unmarshal([]byte(result), &entries); err != nil || len(entries) != 1 || entries[0].ID != group || !slices.Equal(entries[0].Projects, projects) {
			test.Errorf("work for %s: %s", request.Turn.Project, result)
		} else if entries[0].Status != remaining.State || !maps.Equal(entries[0].States, map[string]string{remaining.Project: remaining.State}) {
			test.Errorf("expected the state of the remaining member %s: %s", live, result)
		}
		if brief := call(test, request, "read_brief", map[string]string{"id": group}); !strings.Contains(brief, "dropped connection") {
			test.Errorf("shared brief: %s", brief)
		}
		call(test, request, "finish", map[string]string{"outcome": "nothing-actionable", "reason": "No new problems", "findings": "Uploads covered"})
		return "", nil
	})
	for _, project := range projects {
		id := factory.post("/initiatives", map[string]string{"project": project, "name": "Reliability", "concern": "Uploads", "interval": "1h"}, http.StatusCreated)["id"].(string)
		factory.activated(id, "nothing-actionable")
	}
}

func TestStalledIssueCommentsLeaveTimeToFinish(test *testing.T) {
	factory := newFactory(test, nil)
	factory.stop()
	endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasSuffix(request.URL.Path, "/comments") {
			select {
			case <-request.Context().Done():
			case <-time.After(3 * time.Second):
				http.Error(writer, "still waiting", http.StatusGatewayTimeout)
			}
			return
		}
		fmt.Fprint(writer, `{"number":42,"title":"Slow upload","body":"Lost chunks"}`)
	}))
	defer endpoint.Close()
	factory.issues = issues.GitHub{BaseURL: endpoint.URL, Token: "fixture"}
	factory.start(journeyConfig(func(cfg *config.Config) {
		cfg.Profiles["default"] = config.Profile{Agent: "claude", Timeout: config.Duration(2 * time.Second)}
		cfg.Budget.Retries = 0
	}))
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		out := call(test, request, "issues", map[string]int{"number": 42})
		if !strings.Contains(out, "issues unavailable") || !strings.Contains(out, "timed out") {
			test.Errorf("issue read: %q", out)
		}
		call(test, request, "list_work", nil)
		call(test, request, "finish", map[string]string{"outcome": "insufficient-evidence", "reason": "Missing discussion", "findings": "No other reports"})
		return "", nil
	})
	events := factory.activated(factory.initiative("Reliability", "issues"), "insufficient-evidence")
	if !slices.ContainsFunc(events, func(entry activityEntry) bool {
		return entry.Body.Event == "unavailable" && entry.Body.Input == "issues" && strings.Contains(entry.Summary, "timed out")
	}) {
		test.Fatalf("missing timeout from activity: %+v", events)
	}
}

func TestAProjectRunsOneAdvocateAtATime(test *testing.T) {
	factory := newFactory(test, nil)
	other := factory.gadgets()
	hold := make(chan struct{})
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		if request.Turn.Project == factory.project {
			select {
			case <-hold:
			case <-test.Context().Done():
				return "", test.Context().Err()
			}
		}
		call(test, request, "finish", map[string]string{"outcome": "nothing-actionable", "reason": "Quiet", "findings": "No reports"})
		return "", nil
	})
	first := factory.initiative("Speed")
	factory.eventually("the first advocate reading", func(server.Board) bool { return len(factory.agents.turnsOf("initiative")) == 1 })
	factory.ahead.Add(int64(4 * time.Hour))
	second := factory.initiative("Quality")
	parallel := factory.post("/initiatives", map[string]string{"project": other, "name": "Speed", "concern": "Latency", "interval": "720h"}, http.StatusCreated)["id"].(string)
	factory.activated(parallel, "nothing-actionable")
	board := factory.board()
	if len(factory.activity(second)) != 0 || len(factory.agents.turnsOf("initiative")) != 2 {
		test.Fatalf("concurrent advocates in one project: %s", factory.describe())
	}
	var active int
	for _, turn := range board.Turns {
		if turn.Subject == first {
			active++
		}
	}
	if active != 1 {
		test.Fatalf("%d queued or running turns for %s", active, first)
	}
	close(hold)
	factory.activated(second, "nothing-actionable")
	factory.activated(first, "nothing-actionable", "nothing-actionable")
}

func TestAnAdvocateMustExplainWhyADiscardedSuggestionIsWorthRaising(test *testing.T) {
	path := filepath.Join(test.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[profiles.researcher]\nagent='codex'\n[roles.advocate]\nprofile='researcher'\n"), 0600); err != nil {
		test.Fatal(err)
	}
	cfg, err := config.LoadFile(path)
	if err != nil {
		test.Fatal(err)
	}
	factory := newFactory(test, func(settings *config.Config) { *settings = *cfg })
	earlier := factory.suggestUploads()
	factory.post("/transition", server.TransitionRequest{Subject: earlier, To: "gone"}, http.StatusOK)
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		if request.Role.Profile != "researcher" || request.Profile.Agent != "codex" {
			test.Errorf("profile: %+v %+v", request.Role, request.Profile)
		}
		call(test, request, "list_work", nil)
		call(test, request, "read_suggestions", nil)
		in := map[string]any{"title": "Resume transfers", "problem": "Restarted uploads lose bytes", "work": "Remember offsets", "why_now": "New plan", "goal": "Support mobile uploads", "documents": []string{"README"}, "repeat": earlier}
		if got := call(test, request, "propose", in); !strings.Contains(got, "changed") {
			test.Errorf("missing change: %s", got)
		}
		in["changed"] = "The project now supports interrupted mobile connections."
		call(test, request, "propose", in)
		return "", nil
	})
	events := factory.activated(factory.initiative("Mobile"), "proposed")
	brief := factory.document(events[len(events)-1].Body.Design, "brief.md")
	for _, part := range []string{earlier, "discarded", "interrupted mobile connections"} {
		if !strings.Contains(brief, part) {
			test.Errorf("missing %q in %s", part, brief)
		}
	}
}

func TestActivitySpansCoverTheWholeActivation(test *testing.T) {
	type span struct {
		Name, StartTimeUnixNano, EndTimeUnixNano string
		Attributes                               []struct {
			Key   string
			Value struct{ StringValue string }
		}
	}
	exported := make(chan span, 16)
	collector := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			ResourceSpans []struct{ ScopeSpans []struct{ Spans []span } }
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			test.Error(err)
			return
		}
		for _, resource := range payload.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				for _, record := range scope.Spans {
					if record.Name == "osmia.initiative" {
						exported <- record
					}
				}
			}
		}
		writer.WriteHeader(http.StatusOK)
	}))
	test.Cleanup(collector.Close)
	factory := newFactory(test, func(cfg *config.Config) { cfg.Telemetry.Endpoint = collector.URL })
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		if request.Turn.Attempt == 1 {
			return "", errors.New("read interrupted")
		}
		call(test, request, "finish", map[string]string{"outcome": "insufficient-evidence", "reason": "No recent failures", "findings": "Only one old report"})
		return "", nil
	})
	id := factory.initiative("Speed")
	events := factory.activated(id, "insufficient-evidence")
	for _, entry := range events {
		select {
		case record := <-exported:
			attrs := map[string]string{}
			for _, attr := range record.Attributes {
				attrs[attr.Key] = attr.Value.StringValue
			}
			if attrs["osmia.project"] != factory.project || attrs["osmia.initiative"] != id || attrs["osmia.activation"] != events[0].Body.Activation || attrs["osmia.event"] != entry.Body.Event {
				test.Errorf("unexpected span: %v", attrs)
			}
			if entry.Body.Event == "ended" && (attrs["osmia.outcome"] != "insufficient-evidence" || record.StartTimeUnixNano != fmt.Sprint(events[0].At.UnixNano()) || record.EndTimeUnixNano != fmt.Sprint(entry.At.UnixNano())) {
				test.Errorf("ending span: %+v, events: %+v", record, events)
			}
		case <-time.After(5 * time.Second):
			test.Fatalf("no span for %s", entry.Body.Event)
		}
	}
}

func TestActivityRetentionIsPerInitiative(test *testing.T) {
	factory := newFactory(test, nil)
	factory.request(http.MethodPut, "/pause", nil, http.StatusOK)
	first, second := factory.initiative("Speed"), factory.initiative("Reliability")
	if err := factory.server.Store.Update(test.Context(), func(tx *store.Tx) error {
		for index := range 502 {
			id := first
			if index == 0 {
				id = second
			}
			if err := tx.AppendActivity(store.Event{Subject: id, Project: factory.project, Summary: fmt.Sprint(index), Body: json.RawMessage(`{"event":"finding"}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	if events := factory.activity(first); len(events) != 500 || events[0].Summary != "2" || events[499].Summary != "501" {
		test.Errorf("retained %d events with unexpected boundaries", len(events))
	}
	if events := factory.activity(second); len(events) != 1 || events[0].Summary != "0" {
		test.Errorf("other feed: %+v", events)
	}
}

func (factory *factory) mergeUploadSuggestion() (string, time.Time) {
	factory.t.Helper()
	factory.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	earlier := factory.suggestUploads()
	factory.post("/queue/"+earlier+"/ready", nil, http.StatusOK)
	factory.post("/queue/"+earlier+"/start", map[string]int{"revision": 1}, http.StatusAccepted)
	factory.answer(factory.card("ratify"), "ratify", "")
	delivery := factory.card("deliver")
	factory.answer(delivery, "ready", "")
	factory.eventually("the pull request ready", func(server.Board) bool { return !factory.host.pull(1).Draft })
	factory.host.merge(1)
	factory.eventually("the merged work deleted", func(board server.Board) bool { return state(board, delivery.Subject) == "" })
	merged := factory.suggestion(earlier, "proposed", "ready", "started", "merged").History[3].At
	return earlier, merged
}

func TestRevisitingAMergeRequiresAWhollyLaterObservation(test *testing.T) {
	factory := newFactory(test, nil)
	earlier, merged := factory.mergeUploadSuggestion()
	factory.stop()
	test.Setenv("TRACE_DB", "default")
	test.Setenv("TRACE_PASS", "secret")
	endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodGet {
			switch request.URL.Path {
			case "/repos/acme/widgets/issues/42":
				fmt.Fprintf(writer, `{"number":42,"title":"Slow upload","body":"Lost chunks","created_at":%q,"updated_at":%q}`, merged.Add(-time.Hour).Format(time.RFC3339Nano), merged.Add(time.Minute).Format(time.RFC3339Nano))
			case "/repos/acme/widgets/issues/42/comments":
				fmt.Fprint(writer, `[]`)
			default:
				test.Errorf("unexpected read %s", request.URL.Path)
			}
			return
		}
		fmt.Fprint(writer, `{"data":[{"service":"upload","operation":"put","count":2,"p50_ns":100,"p95_ns":300,"p99_ns":450}]}`)
	}))
	defer endpoint.Close()
	factory.issues = issues.GitHub{BaseURL: endpoint.URL, Token: "fixture"}
	factory.start(journeyConfig(func(cfg *config.Config) {
		cfg.TelemetryRead = &config.TelemetryRead{URL: endpoint.URL, User: "reader", DatabaseEnv: "TRACE_DB", PasswordEnv: "TRACE_PASS"}
	}))
	factory.request(http.MethodPatch, "/projects/"+factory.project, server.ProjectSettings{TelemetryServices: []string{"upload"}}, http.StatusOK)
	factory.ahead.Add(int64(time.Hour))
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		call(test, request, "list_work", nil)
		call(test, request, "read_suggestions", nil)
		proposal := map[string]any{"title": "Retry delays", "problem": "High latency", "work": "Check retries", "why_now": "More traffic", "goal": "Fast uploads", "repeat": earlier}
		cite := func(raw string) error {
			var rows []struct{ ID string }
			if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 {
				return fmt.Errorf("unexpected observations: %s", raw)
			}
			proposal["observations"] = []string{rows[0].ID}
			return nil
		}
		if err := cite(call(test, request, "issues", map[string]int{"number": 42})); err != nil {
			return "", err
		}
		for _, field := range []string{"changed", "running"} {
			if got := call(test, request, "propose", proposal); !strings.Contains(got, field) {
				test.Errorf("want %s refusal: %s", field, got)
			}
			proposal[field] = "Deployment v2"
		}
		if got := call(test, request, "propose", proposal); !strings.Contains(got, "after the merge") {
			test.Errorf("updated issue: %s", got)
		}
		for _, start := range []time.Time{merged.Add(-time.Hour), merged.Add(time.Second)} {
			if err := cite(call(test, request, "telemetry", map[string]any{"mode": "latency", "start": start, "end": merged.Add(time.Minute)})); err != nil {
				return "", err
			}
			if start.Before(merged) {
				if got := call(test, request, "propose", proposal); !strings.Contains(got, "after the merge") {
					test.Errorf("straddling window: %s", got)
				}
			} else {
				call(test, request, "propose", proposal)
			}
		}
		return "", nil
	})
	events := factory.activated(factory.initiative("Latency", "telemetry", "issues"), "proposed")
	brief := factory.document(events[len(events)-1].Body.Design, "brief.md")
	for _, part := range []string{earlier, "merged", "Deployment v2", "p99_ns", "450", merged.Add(time.Second).Format(time.RFC3339Nano)} {
		if !strings.Contains(brief, part) {
			test.Errorf("missing %s from brief: %s", part, brief)
		}
	}
}
