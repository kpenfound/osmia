package journey

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestAUnitWhoseBuilderLeftAConflictIsGivenTheConflictAgain(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var mu sync.Mutex
	conflicted := map[string]int{}
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		notes := filepath.Join(req.View, "notes.txt")
		if strings.Contains(req.Prompt, "Conflicts to resolve first") {
			mu.Lock()
			conflicted[name]++
			seen := conflicted[name]
			mu.Unlock()
			held, _ := os.ReadFile(notes)
			if !strings.Contains(string(held), "<<<<<<<") {
				t.Errorf("turn %d of %s was told of a conflict but notes.txt holds no markers: %q", seen, name, held)
			}
			if seen > 1 {
				if err := os.WriteFile(notes, []byte("notes of both units\n"), 0600); err != nil {
					return "", err
				}
			}
			call(t, req, "done", map[string]string{"summary": "Looked at notes.txt."})
			return "Done.", nil
		}
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("built by "+name+"\n"), 0600); err != nil {
			return "", err
		}
		if err := os.WriteFile(notes, []byte("notes of "+name+"\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + ".txt and notes.txt."})
		return "Done.", nil
	})
	f.handIn("uploads-notes")
	f.answer(f.card("ratify"), "ratify", "")

	f.card("deliver")
	mu.Lock()
	defer mu.Unlock()
	turnsInConflict := 0
	for _, n := range conflicted {
		turnsInConflict += n
	}
	if len(conflicted) != 1 || turnsInConflict != 2 {
		t.Fatalf("conflict turns per unit %v, want one unit given its conflict twice", conflicted)
	}
	if out := git(t, "-C", f.upstream, "show", f.host.pull(1).Head+":notes.txt"); out != "notes of both units" {
		t.Fatalf("notes.txt on the pushed branch is %q", out)
	}
}

func TestARevisionThatDropsAUnitThatCannotBeBuiltRemovesItAndItsCard(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 0 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.mu.Lock()
	implement := f.agents.scripts["implement"]
	f.agents.mu.Unlock()
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if strings.HasSuffix(req.Turn.Thread, "/dedupe") {
			return "", errors.New("the workspace cannot be prepared")
		}
		return implement(t, req)
	})
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		revised := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe-again", 2, "dedupe-again.txt"))
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": revised}, "reply": "Replaced the unit that cannot be built."})
		return "Revised.", nil
	})
	var revised atomic.Bool
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "work-stuck":
				if revised.CompareAndSwap(false, true) {
					status, _ := os.ReadFile(filepath.Join(req.View, "status.md"))
					call(t, req, "revise", map[string]string{"workstream": regexpWorkstream.FindStringSubmatch(string(status))[1], "reason": "The dedupe unit cannot be built; replace it."})
				}
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "No option can work.", "recommendation": "Leave this open; a revision replaces the unit."}})
			case "revision":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve", "text": "It replaces one unit."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume and duplicates are dropped."})
			}
		}
		return "Handled.", nil
	})
	_, ws := f.handIn("uploads-dropped")
	f.answer(f.card("ratify"), "ratify", "")

	f.card("deliver")
	b := f.board()
	if dropped, _ := unitOf(b, ws, "dedupe"); dropped.State != "removed" {
		t.Fatalf("the unit the revision dropped is %s, want removed", dropped.State)
	}
	if built, _ := unitOf(b, ws, "dedupe-again"); built.State != "merged" {
		t.Fatalf("the unit that replaced it is %s, want merged", built.State)
	}
	for _, d := range f.inbox() {
		if d.Kind != "deliver" {
			t.Fatalf("a %s card is still open for the owner after the unit it was about was removed: %s", d.Kind, d.Question)
		}
	}
}
