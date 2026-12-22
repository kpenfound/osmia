package journey

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestAnUnansweredConsultationSurvivesRestart(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := filepath.Base(req.Turn.Thread)
		if name == "resume" {
			f.request(http.MethodPut, "/pause", nil, http.StatusOK)
			call(t, req, "team_send", map[string]any{"key": "confirm", "to": "architect", "consult": true, "text": "Can both paths use bytes?"})
		}
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("bytes"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Bytes."})
		return "Done.", nil
	})
	answered := make(chan struct{}, 1)
	f.agents.on("consult", func(t *testing.T, req turns.Request) (string, error) {
		var mail []store.Message
		if err := json.Unmarshal([]byte(call(t, req, "team_inbox", map[string]any{"pending": true})), &mail); err != nil || len(mail) != 1 || mail[0].Text != "Can both paths use bytes?" {
			t.Errorf("mail after restart: %+v %v", mail, err)
			return "", nil
		}
		reply := map[string]any{"key": "confirmed", "to": mail[0].From, "reply": mail[0].Seq, "text": "Yes."}
		a := call(t, req, "team_send", reply)
		if b := call(t, req, "team_send", reply); a != b || !strings.HasPrefix(a, "Message ") {
			t.Errorf("retry: %s then %s", a, b)
		}
		if got := call(t, req, "team_inbox", map[string]any{"pending": true}); got != "[]" {
			t.Errorf("left pending: %s", got)
		}
		answered <- struct{}{}
		return "Answered.", nil
	})
	f.handIn("pending")
	f.answer(f.card("ratify"), "ratify", "")
	f.eventually("consultation queued while paused", func(b server.Board) bool {
		queued := false
		for _, t := range b.Turns {
			if t.State == store.TurnRunning {
				return false
			}
			queued = queued || t.Type == "consult" && t.State == store.TurnQueued
		}
		return queued
	})
	f.stop()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("no answer after restart")
	}
}

func TestBlockingEngineeringQuestionYieldsAndResumesWithSavedWork(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.on("consult", func(t *testing.T, req turns.Request) (string, error) {
		for _, d := range f.board().Decisions {
			if d.Answerer == "architect" && strings.Contains(req.Prompt, d.ID) {
				call(t, req, "answer_technical", map[string]string{"decision": d.ID, "text": "Use byte offsets."})
				return "Answered.", nil
			}
		}
		t.Error("no engineering decision")
		return "", nil
	})
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := filepath.Base(req.Turn.Thread)
		path := filepath.Join(req.View, name+".txt")
		if name == "resume" {
			if !strings.Contains(req.Prompt, "The architect answered: Use byte offsets.") {
				if err := os.WriteFile(path, []byte("partial"), 0600); err != nil {
					return "", err
				}
				call(t, req, "ask", map[string]any{"question": "Which offset?", "technical": true})
				return "Asked.", nil
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "partial" {
				t.Errorf("saved work %s: %v", data, err)
			}
		}
		if err := os.WriteFile(path, []byte("bytes"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Bytes."})
		return "Done.", nil
	})
	f.handIn("engineering-question")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	if n := len(f.agents.turnsOf("implement")); n != 3 {
		t.Errorf("implementation sessions: %d", n)
	}
}

func TestAChangedDesignReconcilesBeforeLanding(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	published := make(chan struct{})
	f.agents.on("consult", func(t *testing.T, req turns.Request) (string, error) {
		defer close(published)
		call(t, req, "publish_design", map[string]any{"revision": 0, "reason": "Align offsets", "text": "Count bytes.", "affected": []string{req.Turn.Workstream}})
		var mail []store.Message
		if err := json.Unmarshal([]byte(call(t, req, "team_inbox", map[string]any{})), &mail); err != nil || len(mail) != 1 {
			return "", os.ErrInvalid
		}
		call(t, req, "team_send", map[string]any{"key": "answer", "reply": mail[0].Seq, "to": mail[0].From, "text": "Use bytes."})
		return "Changed.", nil
	})
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := filepath.Base(req.Turn.Thread)
		path := filepath.Join(req.View, name+".txt")
		if name == "resume" && !strings.Contains(req.Prompt, "Count bytes.") {
			call(t, req, "team_send", map[string]any{"key": "offset", "to": "architect", "consult": true, "text": "Which offset?"})
			select {
			case <-published:
			case <-time.After(8 * time.Second):
				return "", os.ErrDeadlineExceeded
			}
			if err := os.WriteFile(path, []byte("chunks"), 0600); err != nil {
				return "", err
			}
			call(t, req, "done", map[string]string{"summary": "Chunks."})
			return "Done.", nil
		}
		if name == "resume" {
			if data, err := os.ReadFile(path); err != nil || string(data) != "chunks" {
				t.Errorf("lost work %s: %v", data, err)
			}
		}
		if err := os.WriteFile(path, []byte("bytes"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Verified bytes."})
		return "Done.", nil
	})
	f.handIn("stale")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", f.host.pull(1).Head+":resume.txt"); got != "bytes" {
		t.Fatalf("stale result: %s", got)
	}
}

func TestInvestigationReturnsCandidateEvidenceAndDistinguishesAnOfflineWorker(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.BuilderHosts = map[string]config.BuilderHost{"simulator": {Worker: "mac", Environment: "darwin/ios"}}
	})
	host := f.board().BuilderHosts["simulator"]
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{BuilderHosts: []config.BuilderHost{host}}, http.StatusOK)
	units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume"))
	f.builders(units)
	base := git(t, "-C", f.upstream, "rev-parse", "HEAD")
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		tip := call(t, req, "inspect_git", map[string]string{"project": "widgets", "commit": base})
		if !strings.Contains(tip, "is an ancestor of "+base) {
			t.Errorf("ancestry: %s", tip)
		}
		for _, name := range []string{"", "simulator"} {
			ask := map[string]string{"key": "runtime-" + name, "workstream": req.Turn.Workstream, "question": "Which runtime works?", "placement": name}
			for range 2 {
				if got := call(t, req, "investigate", ask); !strings.Contains(got, "Investigation t_") {
					t.Errorf("assignment: %s", got)
				}
			}
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": units}})
		return "Drafted.", nil
	})
	f.agents.on("investigate", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, base) || req.BuilderHost != "" {
			t.Errorf("wrong assignment: %s", req.Prompt)
		}
		if err := os.WriteFile(filepath.Join(req.View, "probe.txt"), []byte("disposable"), 0600); err != nil {
			return "", err
		}
		call(t, req, "report_evidence", map[string]string{"report": "Runtime 12 exercised."})
		return "Measured.", nil
	})
	done := make(chan struct{}, 2)
	f.agents.on("consult", func(t *testing.T, req turns.Request) (string, error) {
		inbox := call(t, req, "team_inbox", map[string]any{})
		if strings.Contains(inbox, "temporarily unavailable") && strings.Contains(inbox, "Runtime 12 exercised.") && strings.Contains(inbox, base) {
			done <- struct{}{}
		}
		return "Read evidence.", nil
	})
	f.handIn("investigation")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("missing investigation response")
	}
	if n := len(f.agents.turnsOf("investigate")); n != 1 {
		t.Errorf("ran %d investigations", n)
	}
	if files := git(t, "-C", f.upstream, "ls-tree", "-r", "--name-only", f.host.pull(1).Head); strings.Contains(files, "probe.txt") {
		t.Error("experiment leaked into delivery")
	}
}

func TestBuilderConsultsTheArchitectWithoutLeavingItsSession(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	replied := make(chan struct{})
	f.agents.on("consult", func(t *testing.T, req turns.Request) (string, error) {
		defer close(replied)
		var mail []store.Message
		inbox := call(t, req, "team_inbox", map[string]bool{"pending": true})
		if err := json.Unmarshal([]byte(inbox), &mail); err != nil || len(mail) != 1 || mail[0].Text != "What is the offset?" {
			t.Errorf("consultations: %s (%v)", inbox, err)
			return "", nil
		}
		publish := map[string]any{"revision": 0, "reason": "Use the same offset on both paths", "text": "Offsets are byte counts.", "affected": []string{req.Turn.Workstream}}
		call(t, req, "publish_design", publish)
		publish["text"] = "Offsets count chunks."
		if out := call(t, req, "publish_design", publish); !strings.HasPrefix(out, "Refused:") {
			t.Errorf("stale design accepted: %s", out)
		}
		call(t, req, "team_send", map[string]any{"key": "offset-rule", "to": mail[0].From, "reply": mail[0].Seq, "text": "Use bytes."})
		return "Updated offset contract.", nil
	})
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := filepath.Base(req.Turn.Thread)
		if name == "resume" {
			ask := map[string]any{"to": "architect", "text": "What is the offset?", "key": "offset", "consult": true}
			call(t, req, "team_send", ask)
			call(t, req, "team_send", ask)
			if err := os.WriteFile(filepath.Join(req.View, "resume.txt"), []byte("saved while waiting"), 0600); err != nil {
				return "", err
			}
			select {
			case <-replied:
			case <-time.After(8 * time.Second):
				return "", os.ErrDeadlineExceeded
			}
			if messages := call(t, req, "team_inbox", map[string]any{}); !strings.Contains(messages, "Use bytes.") {
				t.Errorf("missing answer: %s", messages)
			}
			if doc := call(t, req, "team_read", map[string]string{"path": "engineering.md"}); !strings.Contains(doc, "Offsets are byte counts.") {
				t.Errorf("design: %s", doc)
			}
			call(t, req, "reconcile_design", map[string]any{"revision": 1, "account": "Both operations count bytes."})
		} else {
			if !strings.Contains(req.Prompt, "Offsets are byte counts.") {
				t.Error("later unit lacks the shared contract")
			}
			if err := os.WriteFile(filepath.Join(req.View, "dedupe.txt"), []byte("bytes"), 0600); err != nil {
				return "", err
			}
		}
		call(t, req, "done", map[string]string{"summary": "Verified byte offsets."})
		return "Done.", nil
	})
	group, _ := f.handIn("collaboration")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	if n := len(f.agents.turnsOf("implement")); n != 2 {
		t.Errorf("got %d implementation sessions for two units", n)
	}
	if got := git(t, "-C", f.upstream, "show", f.host.pull(1).Head+":resume.txt"); got != "saved while waiting" {
		t.Errorf("work lost: %q", got)
	}
	f.stop()
	f.start(journeyConfig(nil))
	if got := f.document(group, "engineering.md"); got != "Offsets are byte counts." {
		t.Errorf("design after restart: %s", got)
	}
}

func TestOneIntentDecisionCoversBothRepositories(t *testing.T) {
	f := newFactory(t, nil)
	units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume"))
	f.builders(units)
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Ready."})
			case "intent-revision":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Both change.", "recommendation": "Cover restarts in both.", "option": "approve"}})
			}
		}
		return "Handled.", nil
	})
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		var other string
		for _, s := range f.board().Subjects {
			if s.Kind == "workstream" && s.ID != req.Turn.Workstream {
				other = s.ID
			}
		}
		call(t, req, "publish_design", map[string]any{"revision": 0, "text": "Both projects use acknowledged byte offsets.", "reason": "One upload contract.", "affected": []string{req.Turn.Workstream, other}})
		docs := map[string]string{"spec.md": spec, "plan.json": units}
		if bad := call(t, req, "submit_draft", map[string]any{"documents": docs, "members": map[string]any{other: map[string]string{"plan.json": "{}"}}}); !strings.HasPrefix(bad, "Refused:") {
			t.Errorf("accepted incomplete workgroup: %s", bad)
		}
		call(t, req, "submit_draft", map[string]any{"documents": docs, "members": map[string]any{other: docs}})
		return "Drafted both members.", nil
	})
	group, first, second := f.sibling("joint")
	f.answer(f.card("ratify"), "ratify", "")
	f.eventually("both candidates reviewed", func(b server.Board) bool {
		n := 0
		for _, d := range b.Decisions {
			if d.Kind == "deliver" {
				n++
			}
		}
		return n == 2
	})
	if n := len(f.agents.turnsOf("draft")); n != 1 {
		t.Errorf("expected one joint draft, got %d", n)
	}
	for _, req := range f.agents.turnsOf("draft") {
		if req.Turn.Thread != group+"/architect" {
			t.Fatalf("independent architect %s", req.Turn.Thread)
		}
	}
	for _, req := range f.agents.turnsOf("review-final") {
		if !strings.Contains(req.Prompt, "Integration candidates") {
			t.Error("missing sibling candidate")
		}
	}
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		if doc := call(t, req, "team_read", map[string]string{"path": second + "/spec.md"}); !strings.Contains(doc, "An interrupted upload") {
			t.Errorf("sibling spec: %s", doc)
		}
		docs := map[string]string{"spec.md": restartSpec, "plan.json": units}
		call(t, req, "submit_draft", map[string]any{"documents": docs, "reply": "Both cover restarts.", "members": map[string]any{second: docs}, "changes": restartChanges, "title": "Cover restarts"})
		return "Drafted.", nil
	})
	f.agents.on("debate-revision", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, second+" / spec.md") {
			t.Error("committee did not see the other change")
		}
		call(t, req, "concede", map[string]string{"reason": "Both cover restarts."})
		return "Conceded.", nil
	})
	revise := func(ws, reason string) string {
		return f.post("/workstreams/"+ws+"/revise", server.ReviseRequest{Reason: reason}, http.StatusAccepted)["id"].(string)
	}
	id := revise(first, "Survive restarts across the workgroup.")
	old := f.card("intent-revision")
	if got := revise(second, "Keep existing chunks in both."); got != id {
		t.Fatalf("competing revisions %s and %s", id, got)
	}
	next := f.laterCardOfKind("intent-revision", old)
	if !strings.Contains(next.Detail, second) || !strings.Contains(next.Detail, "Keep existing chunks") {
		t.Fatal(next.Detail)
	}
	f.request(http.MethodPost, "/decisions/"+old.ID+"/answer", server.AnswerRequest{Option: "approve"}, http.StatusConflict)
	if f.document(first, "spec.md") != spec || f.document(second, "spec.md") != spec {
		t.Fatal("obsolete answer changed intent")
	}
	f.answer(next, "approve", "")
	for _, ws := range []string{first, second} {
		if got := f.document(ws, "spec.md"); got != restartSpec {
			t.Fatalf("%s: %s", ws, got)
		}
	}
}

func TestPlacementCannotBeGrantedByTheBuilderOrUsedOnAnotherProject(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.BuilderHosts = map[string]config.BuilderHost{"simulator": {Worker: "mac", Environment: "darwin/ios"}, "other": {Worker: "mac", Upstream: "acme/gadgets", Environment: "darwin/native"}}
	})
	hosts := f.board().BuilderHosts
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{BuilderHosts: []config.BuilderHost{hosts["other"]}}, http.StatusConflict)
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{BuilderHosts: []config.BuilderHost{hosts["simulator"]}}, http.StatusOK)
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{BuilderHosts: []config.BuilderHost{}}, http.StatusOK)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		for _, tool := range req.Tools {
			if tool.Name == "place_builder" {
				t.Error("builder can place itself")
			}
		}
		inventory := call(t, req, "workers", map[string]any{})
		if !strings.Contains(inventory, "local") || strings.Contains(inventory, "simulator") {
			t.Errorf("unexpected authorized hosts: %s", inventory)
		}
		call(t, req, "ask", map[string]string{"question": "Need native simulator."})
		return "Asked.", nil
	})
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			if m[2] == "shed-outcome" {
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
				continue
			}
			if m[2] == "question" {
				unit, _ := subject(f.board(), "unit", "resume")
				result := call(t, req, "place_builder", map[string]string{"unit": unit.ID, "name": "simulator", "reason": "iOS simulator"})
				if !strings.Contains(result, "not authorized") {
					t.Error(result)
				}
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Cannot grant access.", "recommendation": "Authorize an environment."}})
			}
		}
		return "Handled.", nil
	})
	f.handIn("placement")
	f.request(http.MethodPatch, "/projects/widgets", map[string]string{"fork": "owner/widgets"}, http.StatusConflict)
	f.answer(f.card("ratify"), "ratify", "")
	f.card("question")
}
