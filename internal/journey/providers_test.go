package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func projectData(t *testing.T, s store.Subject) flow.ProjectData {
	t.Helper()
	var data flow.ProjectData
	if err := json.Unmarshal(s.Data, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAProjectWithAgentChecksAndNoCIIsBuiltOnAnAgentsReportAndReviewedWithoutWaiting(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{Checks: flow.AgentChecks, CI: flow.NoCI}, http.StatusOK)

	var runs atomic.Int32
	f.agents.on("check-unit", func(t *testing.T, req turns.Request) (string, error) {
		if req.Turn.Role != "builder" || !req.Type.Writable || !req.Type.Execute {
			t.Errorf("a check turn ran as %s with writable %v and execute %v, not in a builder's environment", req.Turn.Role, req.Type.Writable, req.Type.Execute)
		}
		unit := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if _, err := os.Stat(filepath.Join(req.View, unit+".txt")); err != nil {
			t.Errorf("the check turn's view is not the unit's candidate: %v", err)
		}
		if runs.Add(1) == 1 {
			if out := call(t, req, "check_result", map[string]any{"state": "passed", "commands": []map[string]any{{"command": "make test", "exit_code": 2}}}); !strings.HasPrefix(out, "Refused: ") {
				t.Errorf("a passed report that lists a failed command was accepted: %s", out)
			}
			call(t, req, "check_result", map[string]any{"state": "failed", "commands": []map[string]any{{"command": "make test", "exit_code": 2}}, "output": "FAIL: TestResume"})
			return "Reported a failure.", nil
		}
		call(t, req, "check_result", map[string]any{"state": "passed", "commands": []map[string]any{{"command": "make test", "exit_code": 0}}})
		return "Reported.", nil
	})
	f.handIn("uploads-agent-checks")
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")

	if f.checks.runs != 0 {
		t.Fatalf("the service's own check runner ran %d times on a project whose checks are an agent's", f.checks.runs)
	}
	if runs.Load() != 3 {
		t.Fatalf("%d check turns: one that failed, its rerun and the second unit's make 3", runs.Load())
	}
	sentBack := false
	for _, built := range f.agents.turnsOf("implement") {
		sentBack = sentBack || (strings.Contains(built.Prompt, "An agent session ran the project's tests on your last candidate") && strings.Contains(built.Prompt, "FAIL: TestResume") && strings.Contains(built.Prompt, "$ make test\nexit status 2"))
	}
	if !sentBack {
		t.Fatal("no builder was given the failed commands and the output the check turn reported")
	}
	for _, review := range f.agents.turnsOf("review-unit") {
		if !strings.Contains(review.Prompt, "An agent session ran the project's tests on this exact candidate and reported the result; the service ran nothing itself: passed.") {
			t.Fatalf("a reviewer was not told the check result is an agent's report:\n%s", review.Prompt)
		}
	}
	final := f.agents.turnsOf("review-final")
	if len(final) != 1 || !strings.Contains(final[0].Prompt, "This project names no CI, so nothing checked the pushed commit.") {
		t.Fatalf("the final review did not run once, told that no CI checked the push: %+v", final)
	}
	body := f.host.pull(1).Body
	if body != "An interrupted upload resumes from its last acknowledged chunk.\n\nAn agent session ran each unit's tests and reported the result. The service ran no check of its own." {
		t.Fatalf("pull request with agent checks:\n%s", body)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	if ready := f.host.pull(1); ready.Body != body {
		t.Fatalf("marking ready changed the disclosure:\n%s", ready.Body)
	}
	for _, s := range f.board().Subjects {
		if s.Kind != "unit" {
			continue
		}
		var data struct{ Checks flow.CheckResult }
		if err := json.Unmarshal(s.Data, &data); err != nil || !data.Checks.Reported || data.Checks.State != "passed" {
			t.Fatalf("unit %s holds the check result %+v (%v), not a passed one marked as reported", s.Name, data.Checks, err)
		}
	}
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"checks":"agent"`) || !strings.Contains(health, `"ci":"off"`) {
		t.Fatalf("the health of a factory whose one project has agent checks and no CI: %s", health)
	}
}

func TestAProjectChoosesItsChecksAndItsCIWhenRegisteredAndAfterwards(t *testing.T) {
	f := newFactory(t, nil)
	created := f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", BaseBranch: "main"}}, http.StatusCreated)
	var gadgets store.Subject
	if err := json.Unmarshal(created, &gadgets); err != nil {
		t.Fatal(err)
	}
	if data := projectData(t, gadgets); data.Checks != flow.AgentChecks || data.CI != flow.NoCI {
		t.Fatalf("a project registered without saying got checks %q and ci %q, not agent and none", data.Checks, data.CI)
	}
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"checks":"agent, scripted"`) || !strings.Contains(health, `"ci":"scripted"`) {
		t.Fatalf("the health of a factory with one project of each choice: %s", health)
	}

	var changed store.Subject
	if err := json.Unmarshal(f.request(http.MethodPatch, "/projects/"+gadgets.ID, server.ProjectSettings{Checks: provider}, http.StatusOK), &changed); err != nil {
		t.Fatal(err)
	}
	if data := projectData(t, changed); data.Checks != provider || data.CI != flow.NoCI || data.Upstream != "acme/gadgets" {
		t.Fatalf("changing a project's checks left it as %+v", data)
	}
	if refused := string(f.request(http.MethodPatch, "/projects/gadgets", server.ProjectSettings{Checks: "jenkins"}, http.StatusConflict)); !strings.Contains(refused, "checks is agent or scripted") {
		t.Fatalf("a check runner the service does not have: %s", refused)
	}
	if refused := string(f.request(http.MethodPatch, "/projects/gadgets", server.ProjectSettings{CI: "jenkins"}, http.StatusConflict)); !strings.Contains(refused, "ci is none or scripted") {
		t.Fatalf("a CI the service does not read: %s", refused)
	}
	f.request(http.MethodPatch, "/projects/gadgets", map[string]bool{"flake_fixes": true}, http.StatusBadRequest)
	f.request(http.MethodPatch, "/projects/nothing", server.ProjectSettings{CI: provider}, http.StatusNotFound)
}

func TestAProjectThatNamesNoChecksAndNoCIIsGivenTheOnesTheServiceAdopts(t *testing.T) {
	f := newFactory(t, nil)
	err := f.server.Store.Update(context.Background(), func(tx *store.Tx) error {
		s, err := tx.Reader().Subject(f.project)
		if err != nil {
			return err
		}
		_, err = tx.SetData(s, map[string]string{"upstream": "acme/widgets", "base_branch": "main", "clone": "/private/widgets"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.server.Flow.Adopt(context.Background(), provider, provider); err != nil {
		t.Fatal(err)
	}
	board := f.eventually("the project with the adopted checks and CI", func(b server.Board) bool {
		s, _ := subject(b, "project", "widgets")
		data := projectData(t, s)
		return data.Checks == provider && data.CI == provider && data.Upstream == "acme/widgets"
	})
	project, _ := byID(board, f.project)
	changed := f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: flow.NoCI}, http.StatusOK)
	for _, reply := range [][]byte{project.Data, changed} {
		if strings.Contains(string(reply), `"clone"`) || strings.Contains(string(reply), "/private/widgets") {
			t.Errorf("project data exposes a checkout: %s", reply)
		}
	}
	if err := f.server.Store.View(t.Context(), func(r *store.Reader) error {
		stored, err := r.Subject(f.project)
		if err != nil {
			return err
		}
		var data struct{ Clone, CI string }
		if err := stored.Decode(&data); err != nil {
			return err
		}
		if data.Clone != "/private/widgets" || data.CI != flow.NoCI {
			t.Errorf("stored project after changing CI: %s", stored.Data)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAServiceWhoseWebProviderHasNoKeyDoesNotStart(t *testing.T) {
	t.Setenv("JOURNEY_NO_KEY", "")
	cfg := config.Default()
	cfg.Research = config.Research{Provider: config.ResearchExa, APIKeyEnv: "JOURNEY_NO_KEY"}
	srv, err := server.New(context.Background(), server.Options{Root: t.TempDir(), Config: cfg})
	if err == nil {
		srv.Close()
		t.Fatal("a service configured for Exa with no key started, as if it had fallen back to the agent's web tools")
	}
	if !strings.Contains(err.Error(), "JOURNEY_NO_KEY") {
		t.Fatalf("the refusal does not name the missing variable: %v", err)
	}
}
