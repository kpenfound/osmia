package journey

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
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
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: flow.NoCI}, http.StatusOK)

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

	if len(f.agents.turnsOf("implement")) != 2 || len(f.agents.turnsOf("review-unit")) != 0 {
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
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"ci":"off"`) {
		t.Fatalf("the health of a factory whose one project has agent checks and no CI: %s", health)
	}
}

func (f *factory) advertiseMac(id string) store.BuilderHost {
	f.t.Helper()
	in := fleet.ConnectRequest{Name: "simulator", Sandbox: "sbx", Slots: 2, Identity: fleet.Identity{Platform: "darwin/arm64", BuilderID: id}, BuilderHost: "darwin/ios"}
	f.post("/clients/connect", in, http.StatusOK)
	got := f.board().BuilderHosts[in.Name]
	if got.BuilderID != id || got.Environment != in.BuilderHost || got.Worker != in.Name || got.Platform != in.Identity.Platform {
		f.t.Fatalf("advertisement: %+v", got)
	}
	return got
}

func TestNativeDiscoveryRequiresApprovalForEachInstallation(t *testing.T) {
	f := newFactory(t, nil)
	original := f.advertiseMac("first")
	patch := func(h store.BuilderHost, status int) {
		f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{BuilderHosts: []store.BuilderHost{h}}, status)
	}
	patch(original, http.StatusOK)
	replacement := f.advertiseMac("second")
	patch(original, http.StatusConflict)
	f.stop()
	f.start(journeyConfig(nil))
	if f.board().BuilderHosts[original.Worker] != replacement {
		t.Fatal("lost replacement while offline")
	}
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		ask := map[string]string{"key": "native", "workstream": req.Turn.Workstream, "question": "Check the runtime.", "placement": replacement.Worker}
		if got := call(t, req, "investigate", ask); !strings.Contains(got, "not authorized") {
			t.Errorf("replacement inherited permission: %s", got)
		}
		patch(replacement, http.StatusOK)
		if got := call(t, req, "investigate", ask); !strings.Contains(got, "Investigation t_") {
			t.Errorf("explicit authorization: %s", got)
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume"))}})
		return "Drafted.", nil
	})
	evidence := make(chan string, 1)
	f.agents.on("consult", func(t *testing.T, req turns.Request) (string, error) {
		evidence <- call(t, req, "team_inbox", map[string]any{})
		return "Read evidence.", nil
	})
	f.handIn("replacement")
	f.card("ratify")
	select {
	case inbox := <-evidence:
		if !strings.Contains(inbox, "temporarily unavailable") || !strings.Contains(inbox, replacement.Environment) {
			t.Errorf("expected offline replacement evidence: %s", inbox)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing investigation response")
	}
	f.post("/clients/connect", fleet.ConnectRequest{Name: original.Worker, Sandbox: "sbx", Slots: 2}, http.StatusOK)
	if _, ok := f.board().BuilderHosts[original.Worker]; ok {
		t.Fatal("worker withdrew native support but is still offered")
	}
}

func TestProjectSettingsBindAnEnvironmentAndPreserveUneditedFields(t *testing.T) {
	f := newFactory(t, nil)
	host := f.advertiseMac("first")
	id := f.post("/projects", server.ProjectRequest{Name: "tools", ProjectData: flow.ProjectData{Upstream: "acme/tools", BaseBranch: "main", BuilderHosts: []store.BuilderHost{host}, Delivery: "jev"}}, http.StatusCreated)["id"].(string)
	before, _ := byID(f.board(), id)
	patch := func(values map[string]any, status int) { f.request(http.MethodPatch, "/projects/"+id, values, status) }
	patch(map[string]any{"base_branch": "-unsafe"}, http.StatusBadRequest)
	patch(map[string]any{"fork": "bad"}, http.StatusBadRequest)
	patch(map[string]any{"delivery": "unknown"}, http.StatusConflict)
	patch(map[string]any{"builder_hosts": []store.BuilderHost{{Worker: "other", Environment: host.Environment}}}, http.StatusConflict)
	patch(map[string]any{"if_updated": before.Updated, "base_branch": "stable/v1", "delivery": "", "fork": "owner/tools", "telemetry_services": []string{"queue, batch"}}, http.StatusOK)
	patch(map[string]any{"if_updated": before.Updated, "delivery": "jev"}, http.StatusConflict)
	saved, _ := byID(f.board(), id)
	p := projectData(t, saved)
	if p.BaseBranch != "stable/v1" || p.Delivery != "" || p.Fork != "owner/tools" || len(p.BuilderHosts) != 1 || p.BuilderHosts[0] != host {
		t.Fatalf("saved: %+v", p)
	}
	patch(map[string]any{"fork": "", "builder_hosts": []string{}}, http.StatusOK)
	cleared, _ := byID(f.board(), id)
	p = projectData(t, cleared)
	if p.Fork != "" || len(p.BuilderHosts) != 0 || len(p.TelemetryServices) != 1 || p.TelemetryServices[0] != "queue, batch" {
		t.Fatalf("cleared: %+v", p)
	}
}

func TestAProjectChoosesItsCIWhenRegisteredAndAfterwards(t *testing.T) {
	f := newFactory(t, nil)
	created := f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", BaseBranch: "main"}}, http.StatusCreated)
	var gadgets store.Subject
	if err := json.Unmarshal(created, &gadgets); err != nil {
		t.Fatal(err)
	}
	if data := projectData(t, gadgets); data.CI != flow.NoCI {
		t.Fatalf("default CI = %q, want none", data.CI)
	}
	if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"ci":"scripted"`) {
		t.Fatalf("the health of a factory with one project of each choice: %s", health)
	}

	var changed store.Subject
	if err := json.Unmarshal(f.request(http.MethodPatch, "/projects/"+gadgets.ID, server.ProjectSettings{CI: provider}, http.StatusOK), &changed); err != nil {
		t.Fatal(err)
	}
	if data := projectData(t, changed); data.CI != provider || data.Upstream != "acme/gadgets" {
		t.Fatalf("changing a project's CI left it as %+v", data)
	}
	if refused := string(f.request(http.MethodPatch, "/projects/gadgets", server.ProjectSettings{CI: "jenkins"}, http.StatusConflict)); !strings.Contains(refused, "ci is none or scripted") {
		t.Fatalf("a CI the service does not read: %s", refused)
	}
	f.request(http.MethodPatch, "/projects/gadgets", map[string]bool{"flake_fixes": true}, http.StatusBadRequest)
	f.request(http.MethodPatch, "/projects/nothing", server.ProjectSettings{CI: provider}, http.StatusNotFound)
}

const (
	githubChoices = "ci is none or scripted for a project on github"
	gitlabChoices = "ci is none or scripted-gitlab for a project on gitlab"
)

func factoryOnBothHosts(t *testing.T) *factory {
	t.Helper()
	f := emptyFactory(t)
	f.gitlab = &gitlab{git: workspace.Host{BaseURL: f.remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: statuses{flow.GitLabHost}}
	f.start(journeyConfig(nil))
	return f
}

func TestAProjectChoosesOnlyACIThatReadsItsHost(t *testing.T) {
	f := factoryOnBothHosts(t)
	register := func(name, host, ci string, status int) []byte {
		t.Helper()
		return f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: name, ProjectData: flow.ProjectData{Host: host, Upstream: "acme/widgets", BaseBranch: "main", CI: ci}}, status)
	}
	for _, tc := range []struct{ host, own, other, choices string }{
		{"", provider, gitlabCI, githubChoices},
		{flow.GitHubHost, provider, gitlabCI, githubChoices},
		{flow.GitLabHost, gitlabCI, provider, gitlabChoices},
	} {
		t.Run("host "+tc.host, func(t *testing.T) {
			name := "widgets" + tc.host
			for _, ci := range []string{tc.other, "jenkins"} {
				if reply := string(register(name, tc.host, ci, http.StatusConflict)); !strings.Contains(reply, tc.choices) {
					t.Errorf("registering with %s: %s", ci, reply)
				}
			}
			if _, ok := subject(f.board(), "project", name); ok {
				t.Fatal("a refused registration created the project")
			}
			if data := projectData(t, mustSubject(t, register(name, tc.host, tc.own, http.StatusCreated))); data.CI != tc.own {
				t.Fatalf("registered with CI %q, want %q", data.CI, tc.own)
			}
			for _, ci := range []string{tc.other, "jenkins"} {
				if reply := string(f.request(http.MethodPatch, "/projects/"+name, server.ProjectSettings{CI: ci}, http.StatusConflict)); !strings.Contains(reply, tc.choices) {
					t.Errorf("changing to %s: %s", ci, reply)
				}
			}
			for _, ci := range []string{flow.NoCI, tc.own} {
				if data := projectData(t, mustSubject(t, f.request(http.MethodPatch, "/projects/"+name, server.ProjectSettings{CI: ci}, http.StatusOK))); data.CI != ci {
					t.Errorf("changed to CI %q, want %q", data.CI, ci)
				}
			}
			if data := projectData(t, mustSubject(t, register(name+"-plain", tc.host, "", http.StatusCreated))); data.CI != flow.NoCI {
				t.Errorf("registered without a CI and got %q", data.CI)
			}
		})
	}
	if reply := string(register("cogs", "bitbucket", gitlabCI, http.StatusConflict)); !strings.Contains(reply, "host is github or gitlab") {
		t.Errorf("an unknown host with a CI of another host: %s", reply)
	}
}

func (f *factory) storeSettings(project string, change func(stored map[string]any)) {
	f.t.Helper()
	if err := f.server.Store.Update(f.t.Context(), func(tx *store.Tx) error {
		s, err := tx.Reader().Subject(project)
		if err != nil {
			return err
		}
		var stored map[string]any
		if err := s.Decode(&stored); err != nil {
			return err
		}
		change(stored)
		_, err = tx.SetData(s, stored)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func TestAStoredProjectWithTheCIOfAnotherHostKeepsItUntilTheOwnerChangesIt(t *testing.T) {
	for _, tc := range []struct{ host, own, mismatch, choices string }{
		{flow.GitHubHost, provider, gitlabCI, githubChoices},
		{flow.GitLabHost, gitlabCI, provider, gitlabChoices},
	} {
		t.Run(tc.host, func(t *testing.T) {
			f := factoryOnBothHosts(t)
			created := mustSubject(t, f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "widgets", ProjectData: flow.ProjectData{Host: tc.host, Upstream: "acme/widgets", BaseBranch: "main"}}, http.StatusCreated))
			f.storeSettings(created.ID, func(stored map[string]any) { stored["ci"] = tc.mismatch })
			f.stop()
			f.start(journeyConfig(nil))
			if err := f.server.Flow.Adopt(t.Context(), provider); err != nil {
				t.Fatal(err)
			}
			stored, _ := byID(f.board(), created.ID)
			if data := projectData(t, stored); data.CI != tc.mismatch || data.Host != tc.host {
				t.Fatalf("after a restart the project is %+v", data)
			}
			if health := string(f.request(http.MethodGet, "/health", nil, http.StatusOK)); !strings.Contains(health, `"ci":"`+tc.mismatch+`"`) {
				t.Errorf("health after the restart: %s", health)
			}

			patch := func(settings server.ProjectSettings) flow.ProjectData {
				t.Helper()
				return projectData(t, mustSubject(t, f.request(http.MethodPatch, "/projects/widgets", settings, http.StatusOK)))
			}
			if data := patch(server.ProjectSettings{TelemetryServices: []string{"uploads"}}); data.CI != tc.mismatch || len(data.TelemetryServices) != 1 {
				t.Errorf("changing a setting with the CI left out: %+v", data)
			}
			release := "release"
			if data := patch(server.ProjectSettings{BaseBranch: &release, CI: tc.mismatch}); data.CI != tc.mismatch || data.BaseBranch != release {
				t.Errorf("changing a setting with the CI sent back: %+v", data)
			}
			if reply := string(f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: "jenkins"}, http.StatusConflict)); !strings.Contains(reply, tc.choices) {
				t.Errorf("changing to another unfit CI: %s", reply)
			}
			if data := patch(server.ProjectSettings{CI: tc.own}); data.CI != tc.own {
				t.Errorf("changing to a CI of its host: %+v", data)
			}
			if reply := string(f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: tc.mismatch}, http.StatusConflict)); !strings.Contains(reply, tc.choices) {
				t.Errorf("changing back to the CI of the other host: %s", reply)
			}
		})
	}
}

func TestAStoredProjectWithTheCIOfAnotherHostIsStillCheckedByIt(t *testing.T) {
	f := newFactory(t, nil)
	f.stop()
	ci := &askedCI{}
	f.gitlab = &gitlab{git: workspace.Host{BaseURL: f.remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: ci}
	f.start(journeyConfig(nil))
	f.storeSettings(f.project, func(stored map[string]any) { stored["ci"] = gitlabCI })
	f.stop()
	f.start(journeyConfig(nil))
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.handIn("stored-ci")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	want := flow.PushedCommit{Repository: "acme/widgets", Upstream: "acme/widgets", Commit: git(t, "-C", f.upstream, "rev-parse", f.host.pull(1).Head)}
	if asked := ci.last(); asked != want {
		t.Errorf("CI was asked about %+v, want %+v", asked, want)
	}
	f.stop()

	f.gitlab = nil
	f.start(journeyConfig(nil))
	changed := f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: gitlabCI, TelemetryServices: []string{"uploads"}}, http.StatusOK)
	if data := projectData(t, mustSubject(t, changed)); data.CI != gitlabCI || len(data.TelemetryServices) != 1 {
		t.Errorf("changing a setting while the other host is not configured: %+v", data)
	}
}

func TestAProjectThatNamesNoCIIsNeverGivenOneOfAnotherHost(t *testing.T) {
	f := factoryOnBothHosts(t)
	for _, tc := range []struct{ name, host, want string }{
		{"old", "", provider},
		{"widgets", flow.GitHubHost, provider},
		{"gadgets", flow.GitLabHost, flow.NoCI},
	} {
		created := mustSubject(t, f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: tc.name, ProjectData: flow.ProjectData{Host: tc.host, Upstream: "acme/widgets", BaseBranch: "main"}}, http.StatusCreated))
		f.storeSettings(created.ID, func(stored map[string]any) {
			delete(stored, "ci")
			if tc.host == "" {
				delete(stored, "host")
			}
		})
		if err := f.server.Flow.Adopt(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
		f.eventually(tc.name+" with its adopted CI", func(b server.Board) bool {
			s, _ := byID(b, created.ID)
			data := projectData(t, s)
			return data.CI == tc.want && data.Host == cmp.Or(tc.host, flow.GitHubHost)
		})
	}
}

func TestAProjectChoosesItsRepositoryHostWhenRegistered(t *testing.T) {
	f := newFactory(t, nil)
	created := f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", BaseBranch: "main"}}, http.StatusCreated)
	var gadgets store.Subject
	if err := json.Unmarshal(created, &gadgets); err != nil {
		t.Fatal(err)
	}
	if data := projectData(t, gadgets); data.Host != flow.GitHubHost {
		t.Fatalf("a project registered without a host got host %q, not github", data.Host)
	}
	explicit := f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "cogs", ProjectData: flow.ProjectData{Upstream: "acme/cogs", BaseBranch: "main", Host: flow.GitHubHost}}, http.StatusCreated)
	if data := projectData(t, mustSubject(t, explicit)); data.Host != flow.GitHubHost {
		t.Fatalf("an explicit github host did not survive registration: %q", data.Host)
	}
	refused := string(f.request(http.MethodPost, "/projects", server.ProjectRequest{Name: "sprockets", ProjectData: flow.ProjectData{Upstream: "acme/sprockets", BaseBranch: "main", Host: flow.GitLabHost}}, http.StatusConflict))
	if !strings.Contains(refused, "host is github") {
		t.Fatalf("an unrecognised host was not refused with the valid choices: %s", refused)
	}
}

func mustSubject(t *testing.T, body []byte) store.Subject {
	t.Helper()
	var s store.Subject
	if err := json.Unmarshal(body, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAProjectThatNamesNoCIIsGivenTheOneTheServiceAdopts(t *testing.T) {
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
	if err := f.server.Flow.Adopt(context.Background(), provider); err != nil {
		t.Fatal(err)
	}
	board := f.eventually("the project with the adopted CI", func(b server.Board) bool {
		s, _ := subject(b, "project", "widgets")
		data := projectData(t, s)
		return data.CI == provider && data.Upstream == "acme/widgets"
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
