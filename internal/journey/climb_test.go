package journey

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/turns"
)

const climbSpec = `{"version":2,"goal":"Make uploads faster.","evaluator":"./measure.sh","metric":{"name":"latency","direction":"lower","min_improvement":5},"protected":{"evaluator":["measure.sh"],"fixtures":["fixtures"]},"stop":{"max_attempts":4}}`

func TestAHillClimbKeepsOnlyAttemptsThatImproveTheMeasuredNumber(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan())
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"climb-spec.json": climbSpec}})
		return "Drafted.", nil
	})
	write := func(req turns.Request, name, content string) error {
		path := filepath.Join(req.View, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(content), 0600)
	}
	f.agents.on("climb-evaluator", func(t *testing.T, req turns.Request) (string, error) {
		if err := write(req, "score.txt", "100\n"); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "The evaluator reads score.txt."})
		return "Built.", nil
	})
	var attempts atomic.Int32
	f.agents.on("climb-attempt", func(t *testing.T, req turns.Request) (string, error) {
		var err error
		switch attempts.Add(1) {
		case 1:
			err = write(req, "score.txt", "90\n")
		case 2:
			if !strings.Contains(req.Prompt, "Best so far 90") {
				t.Errorf("the second attempt was not told the best score:\n%s", req.Prompt)
			}
			err = write(req, "score.txt", "88\n")
		case 3:
			err = write(req, "score.txt", "fast but wrong\n")
		default:
			if err = write(req, "score.txt", "10\n"); err == nil {
				err = write(req, "fixtures/input.txt", "smaller input\n")
			}
		}
		if err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Changed how chunks are batched."})
		return "Attempted.", nil
	})
	handed := f.post("/handin", flow.HandIn{Key: "uploads-climb", Projects: []string{f.project}, Brief: "# Faster uploads\n\nLower upload latency.", Kind: "hill-climb"}, http.StatusAccepted)
	_ = handed
	f.answer(f.card("ratify"), "ratify", "")
	approval := f.card("climb-approval")
	if !strings.Contains(approval.Detail, "Baseline 100") {
		t.Fatalf("approval card %+v", approval)
	}
	if attempts.Load() != 0 {
		t.Fatal("an attempt ran before the owner approved the evaluator")
	}
	f.answer(approval, "approve", "")

	f.card("deliver")
	pr := f.host.pull(1)
	if score := git(t, "-C", f.upstream, "show", pr.Head+":score.txt"); score != "90" {
		t.Fatalf("the pushed branch holds score %q, not the one kept attempt's", score)
	}
	if out, err := gitTry("-C", f.upstream, "show", pr.Head+":fixtures/input.txt"); err == nil {
		t.Fatalf("an attempt that changed a protected path reached the branch: %s", out)
	}
	for _, want := range []string{"Baseline 100, best 90 after 4 attempts", "Attempt 1 kept", "Attempt 2 discarded", "short of the 5 it needs", "Attempt 3 discarded", "not valid: the output does not match the oracle", "Attempt 4 discarded", "protected path fixtures/input.txt"} {
		if !strings.Contains(pr.Body, want) {
			t.Fatalf("the pull request does not say %q:\n%s", want, pr.Body)
		}
	}
	f.evaluator.mu.Lock()
	runs := append([]string{}, f.evaluator.runs...)
	f.evaluator.mu.Unlock()
	seen := map[string]bool{}
	for _, run := range runs {
		if run == "" || seen[run] {
			t.Fatalf("the evaluator was called with the run value %q twice or with none: %v", run, runs)
		}
		seen[run] = true
	}
	if len(runs) != 6 {
		t.Fatalf("%d evaluator runs: three to calibrate and one for each of three measured attempts make 6", len(runs))
	}
	refused := string(f.request(http.MethodPost, "/handin", flow.HandIn{Key: "climb-two", Projects: []string{f.project, f.project}, Brief: "x", Kind: "hill-climb"}, http.StatusConflict))
	if !strings.Contains(refused, "exactly one project") {
		t.Fatalf("a Hill Climb over two projects: %s", refused)
	}
}
