package journey

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) handIn(key string) (workgroup, workstream string) {
	f.t.Helper()
	handed := f.post("/handin", flow.HandIn{Key: key, Projects: []string{f.project}, Brief: "# Resumable uploads\n\nUploads should survive a dropped connection.", Plan: true}, http.StatusAccepted)
	return handed["workgroup"].(string), handed["workstreams"].([]any)[0].(string)
}

func TestAQuestionBlocksItsUnitUntilTheOwnerAnswersItAndTheAnswerIsRemembered(t *testing.T) {
	memory := newOutside(t)
	f := newFactory(t, func(c *config.Config) { c.Hearsay = memory.hearsay() })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var asked atomic.Bool
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if name == "resume" && asked.CompareAndSwap(false, true) {
			call(t, req, "ask", map[string]string{"question": "Should a resumed upload keep its original chunk size?"})
			return "Asked.", nil
		}
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("built\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + ".txt."})
		return "Done.", nil
	})
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "question":
				call(t, req, "search", map[string]string{"query": "chunk size"})
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The brief does not say.", "recommendation": "Keep the original chunk size.", "option": "answer"}})
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-question")
	f.answer(f.card("ratify"), "ratify", "")

	question := f.card("question")
	if question.Question != "Should a resumed upload keep its original chunk size?" || question.Recommendation != "Keep the original chunk size." || question.Recommended != "answer" {
		t.Fatalf("question card %+v", question)
	}
	board := f.eventually("the other unit merged while the question is open", func(b server.Board) bool {
		other, _ := subject(b, "unit", "dedupe")
		return other.State == "merged"
	})
	blocked, _ := subject(board, "unit", "resume")
	if blocked.ID != question.Subject || blocked.State != "implementing" {
		t.Fatalf("the asking unit is %+v and the card names %s", blocked, question.Subject)
	}
	for _, turn := range board.Turns {
		if turn.Subject == blocked.ID {
			t.Fatalf("a %s turn is %s on a unit that waits on the owner", turn.Type, turn.State)
		}
	}

	f.answer(question, "answer", "Keep the original chunk size.")
	f.card("deliver")
	builders := f.agents.turnsOf("implement")
	last := builders[len(builders)-1]
	if !strings.Contains(last.Prompt, "The owner answered: Keep the original chunk size.") {
		t.Fatalf("the builder's turn after the answer was told:\n%s", last.Prompt)
	}
	if !memory.seen("/v1/search", "scope", "work:osmia-work:"+blocked.Project) || !memory.seen("/v1/search", "caller", "Bearer journey-token") ||
		!memory.seen("/v1/search", "trace", "00-") {
		t.Fatal("the manager's search did not read the project's memory as the factory's agent, in a trace of the factory's")
	}
	f.eventually("the owner's answer posted to Hearsay as a decision the owner made", func(server.Board) bool {
		return memory.seen("/hooks/osmia-work", "context", "Should a resumed upload keep its original chunk size?") &&
			memory.seen("/hooks/osmia-work", "rationale", "Keep the original chunk size.") && memory.seen("/hooks/osmia-work", "decider", "owner")
	})
}

func TestAUnitThatKeepsBeingSentBackBecomesTheManagersDecision(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.SendBacks = 1 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.checks.fail = 1
	var reviews atomic.Int32
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		if reviews.Add(1) == 1 {
			call(t, req, "verdict", map[string]any{"decision": "findings", "summary": "Read the file.", "findings": []map[string]string{{"what": "The file does not say which upload it resumes.", "where": "resume.txt", "action": "Name the upload."}}})
			return "Findings.", nil
		}
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The file exists in the candidate."})
		return "Approved.", nil
	})
	var stuck atomic.Int32
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "unit-stuck":
				stuck.Add(1)
				if !strings.Contains(req.Prompt, "`move:implementing`") || !strings.Contains(req.Prompt, "The file does not say which upload it resumes.") {
					t.Errorf("the stuck unit's decision does not offer its moves or show why it was sent back:\n%s", req.Prompt)
				}
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "move:implementing", "text": "Name the upload in the first line."})
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-sendback")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")

	if stuck.Load() != 1 {
		t.Fatalf("the manager was asked about a stuck unit %d times", stuck.Load())
	}
	var told []string
	for _, req := range f.agents.turnsOf("implement") {
		if strings.HasSuffix(req.Turn.Thread, "/resume") {
			told = append(told, req.Turn.Note)
			if shown := strings.Contains(req.Prompt, "FAIL: TestResume"); shown != (len(told) == 2) {
				t.Errorf("build %d of the unit: shown the failed checks' output = %v, want it only on the build after the checks failed:\n%s", len(told), shown, req.Prompt)
			}
		}
	}
	if len(told) != 3 || !strings.Contains(told[1], "checks failed on your candidate: go:test") || told[2] != "Name the upload in the first line." {
		t.Fatalf("the builder of the sent-back unit was told %q", told)
	}
	for _, d := range f.inbox() {
		if d.Kind != "deliver" {
			t.Fatalf("a %s decision reached the owner although the manager could decide it", d.Kind)
		}
	}
}

func TestTheManagerIsRefusedAnOwnerMoveAndToldWhatItMayDo(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var refusal atomic.Value
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			if m[2] != "shed-outcome" {
				continue
			}
			status, err := os.ReadFile(filepath.Join(req.View, "status.md"))
			if err != nil {
				return "", err
			}
			workstream := regexpWorkstream.FindStringSubmatch(string(status))
			if workstream == nil {
				t.Errorf("status.md names no workstream:\n%s", status)
				continue
			}
			refusal.Store(call(t, req, "transition", map[string]string{"subject": workstream[1], "to": "ratified", "note": "It is ready."}))
			call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
		}
		return "Handled.", nil
	})
	_, workstream := f.handIn("uploads-refused")
	f.card("ratify")
	got, _ := refusal.Load().(string)
	if !strings.HasPrefix(got, "Refused: ") || !strings.Contains(got, "not open to the manager") {
		t.Fatalf("the manager's ratification returned %q", got)
	}
	if s, _ := subject(f.board(), "workstream", ""); s.ID != workstream || s.State != "in-shed" {
		t.Fatalf("after the refused move the workstream is %+v", s)
	}
}

func TestAUnitStuckASecondTimeIsTheOwnersToLandOrSendBack(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.SendBacks, c.Budget.Reviews = 1, 9 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	var builds atomic.Int32
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name, text := "dedupe.txt", "the dedupe file\n"
		if strings.HasSuffix(req.Turn.Thread, "/resume") {
			name, text = "resume.txt", fmt.Sprintf("build %d of the resume file\n", builds.Add(1))
		}
		if err := os.WriteFile(filepath.Join(req.View, name), []byte(text), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + "."})
		return "Done.", nil
	})
	var reviews atomic.Int32
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.HasSuffix(req.Turn.Thread, "/resume") {
			call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The file exists."})
			return "Approved.", nil
		}
		finding := map[string]any{"what": "The file does not name the upload.", "where": "resume.txt", "action": "Name the upload."}
		if reviews.Add(1) > 1 {
			finding["earlier"] = 1
		}
		call(t, req, "verdict", map[string]any{"decision": "findings", "summary": "Read the file.", "findings": []map[string]any{finding}})
		return "Findings.", nil
	})
	var stuck atomic.Int32
	var answered, moved string
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "unit-stuck":
				if stuck.Add(1) == 1 {
					call(t, req, "answer", map[string]string{"decision": m[1], "option": "move:implementing", "text": "Name the upload."})
					continue
				}
				unit, _ := subject(f.board(), "unit", "resume")
				answered = call(t, req, "answer", map[string]string{"decision": m[1], "option": "move:implementing", "text": "Once more."})
				moved = call(t, req, "transition", map[string]string{"subject": unit.ID, "to": "implementing", "note": "Once more."})
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Naming the upload is outside the brief.", "recommendation": "Land it as it is.", "option": "move:approved"}})
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-stuck-twice")
	f.answer(f.card("ratify"), "ratify", "")

	card := f.card("unit-stuck")
	for _, refusal := range []string{answered, moved} {
		if !strings.HasPrefix(refusal, "Refused: ") || !strings.Contains(refusal, "owner") {
			t.Fatalf("the manager sending a unit back that was stuck a second time was answered %q", refusal)
		}
	}
	if card.Recommended != "move:approved" || !strings.Contains(card.Question, "stuck again") || reviews.Load() != 3 {
		t.Fatalf("after %d reviews the owner's card is %+v", reviews.Load(), card)
	}
	f.answer(card, "move:approved", "Land it.")
	f.card("deliver")
	if unit, _ := subject(f.board(), "unit", "resume"); unit.State != "merged" || builds.Load() != 3 {
		t.Fatalf("the unit the owner landed is %s after %d builds", unit.State, builds.Load())
	}
}
