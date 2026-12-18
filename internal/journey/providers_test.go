package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/feature"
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

func TestBuilderVerificationGapsAllowLandingWithoutCI(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{Checks: flow.AgentChecks, CI: flow.NoCI}, http.StatusOK)

	const report = "make test failed with exit 2 for a missing dependency. Integration checks unavailable. Skipped self-review."
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if !req.Type.Writable || !req.Type.Execute || !req.Type.Git {
			t.Errorf("builder cannot run checks and Git: %+v", req.Type)
		}
		if reply := call(t, req, "done", map[string]string{"summary": " "}); !strings.HasPrefix(reply, "Refused: ") {
			t.Errorf("empty summary was accepted: %s", reply)
		}
		name := filepath.Base(req.Turn.Thread)
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte(name), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": report})
		return "Done.", nil
	})
	f.handIn("uploads-agent-checks")
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")

	if f.checks.runs != 0 || len(f.agents.turnsOf("implement")) != 2 || len(f.agents.turnsOf("review-unit")) != 0 {
		t.Fatalf("unexpected work for two planned candidates: %s", f.describe())
	}
	final := f.agents.turnsOf("review-final")
	if len(final) != 1 || !strings.Contains(final[0].Prompt, "This project names no CI, so nothing checked the pushed commit.") {
		t.Fatalf("the final review did not run once, told that no CI checked the push: %+v", final)
	}
	body := f.host.pull(1).Body
	if body != "An interrupted upload resumes from its last acknowledged chunk."+builderNotice {
		t.Fatalf("missing verification disclosure:\n%s", body)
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
		var data feature.UnitData
		if err := s.Decode(&data); err != nil || data.Report != report || data.Merged == "" || data.Checks != nil || data.Verdict != nil || data.SendBacks != 0 || data.Reviewed != 0 {
			t.Fatalf("unit %s: %s (%v)", s.Name, s.Data, err)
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
