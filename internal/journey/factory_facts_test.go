package journey

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

const (
	widgetsFacts = "upstream `acme/widgets`, repository host github, CI setting scripted"
	gadgetsFacts = "upstream `acme/gadgets`, repository host github, CI setting scripted"
	uploadsFacts = "upstream `labs/uploads`, repository host gitlab, CI setting scripted-gitlab, fork `owner/uploads`"
	hostWaits    = "; the running service has no configuration for gitlab, so this project's work waits"
)

func factoryWithTokens(t *testing.T) (f *factory, uploads string, private []string) {
	t.Helper()
	f = newFactory(t, nil)
	f.gadgets()
	f.stop()
	gitlabRemotes := filepath.Join(filepath.Dir(f.root), "gitlab")
	for _, path := range []string{"labs/uploads", "owner/uploads"} {
		repository := filepath.Join(gitlabRemotes, path+".git")
		if err := os.MkdirAll(filepath.Dir(repository), 0700); err != nil {
			t.Fatal(err)
		}
		git(t, "clone", "--quiet", "--bare", f.upstream, repository)
	}
	const githubToken, gitlabToken = "github-journey-token", "gitlab-journey-token"
	onGitHub := serveGit(t, f.remotes, workspace.GitHubUser, githubToken)
	onGitLab := serveGit(t, gitlabRemotes, workspace.GitLabUser, gitlabToken)
	f.gitHost = workspace.Host{BaseURL: onGitHub.URL, Token: githubToken}
	f.gitlab = &gitlab{git: workspace.Host{BaseURL: onGitLab.URL, Token: gitlabToken, User: workspace.GitLabUser}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: statuses{flow.GitLabHost}}
	f.start(journeyConfig(nil))
	project := flow.ProjectData{Host: flow.GitLabHost, Upstream: "labs/uploads", Fork: "owner/uploads", BaseBranch: "main", CI: gitlabCI}
	uploads = f.post("/projects", server.ProjectRequest{Name: "uploads", ProjectData: project}, http.StatusCreated)["id"].(string)
	f.storeSettings(f.project, func(stored map[string]any) { delete(stored, "host") })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.agents.on("initiative", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "finish", map[string]string{"outcome": "nothing-actionable", "reason": "No faults", "findings": "Uploads completed"})
		return "", nil
	})
	return f, uploads, []string{githubToken, gitlabToken, onGitHub.URL, onGitLab.URL}
}

func (f *factory) design(session, message string) string {
	f.t.Helper()
	before := len(f.agents.turnsOf("design"))
	f.post("/design/"+session+"/message", map[string]string{"text": message}, http.StatusAccepted)
	f.eventually("the designer's reply to "+message, func(b server.Board) bool {
		return len(f.agents.turnsOf("design")) > before && len(b.Turns) == 0
	})
	return f.agents.turnsOf("design")[before].Prompt
}

func (f *factory) told(turnType string, wants ...string) {
	f.t.Helper()
	ran := f.agents.turnsOf(turnType)
	if len(ran) == 0 {
		f.t.Errorf("no %s turn ran", turnType)
	}
	for _, req := range ran {
		checkFacts(f.t, turnType, req.Prompt, wants...)
	}
}

func checkFacts(t *testing.T, who, prompt string, wants ...string) {
	t.Helper()
	if n := strings.Count(prompt, "## The running factory\n"); n != 1 {
		t.Errorf("the %s prompt describes the running factory %d times:\n%s", who, n, prompt)
	}
	for _, want := range append(wants,
		"- Version: an unstamped build, which is not a known release.",
		"- Osmia supports two repository hosts, github and gitlab",
		"- github: supported, and this service can deliver to it.",
		"even when the project is Osmia itself or a fork of it",
		"code or documentation missing there does not show that the running service lacks a capability") {
		if !strings.Contains(prompt, want) {
			t.Errorf("the %s prompt lacks %q:\n%s", who, want, prompt)
		}
	}
}

func (f *factory) neverTold(private []string) {
	f.t.Helper()
	f.agents.mu.Lock()
	defer f.agents.mu.Unlock()
	for _, req := range f.agents.ran {
		for _, value := range private {
			if strings.Contains(req.System+req.Prompt, value) {
				f.t.Errorf("a %s turn was given %s:\n%s", req.Turn.Type, value, req.Prompt)
			}
		}
	}
}

func TestAgentsAreToldEachProjectsHostAndWhatTheRunningFactoryIs(t *testing.T) {
	f, uploads, private := factoryWithTokens(t)
	const configured = "- gitlab: supported, and this service can deliver to it."
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		if len(f.agents.turnsOf("design")) == 1 {
			call(t, req, "open_project", map[string]string{"project": "uploads"})
			call(t, req, "open_project", map[string]string{"project": "gadgets"})
		}
		return "Read them.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	checkFacts(t, "first design", f.design(session, "Does this factory support GitLab?"), configured,
		"at its upstream base commit. The running factory, described below, can be built from other code.",
		"- `widgets` ("+widgetsFacts+") is open at `widgets/`.",
		"- `gadgets` ("+gadgetsFacts+") is not open.",
		"- `uploads` ("+uploadsFacts+") is not open.")

	f.post("/handin", flow.HandIn{Key: "reads-uploads", Projects: []string{f.project}, References: []string{uploads}, Brief: "# Resumable uploads"}, http.StatusAccepted)
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	reads := "(not a live branch check). The project's settings now: " + uploadsFacts + "."
	opens := "- `gadgets` (" + gadgetsFacts + ")\n"
	member := "; project settings: " + widgetsFacts + "\n"
	for _, turnType := range []string{"draft", "implement"} {
		f.told(turnType, configured, member, reads, opens)
	}
	for _, turnType := range []string{"debate", "review-final"} {
		f.told(turnType, configured, member, reads)
	}
	f.told("manage", configured, member)

	advocate := f.post("/initiatives", map[string]any{"project": uploads, "name": "Reliability", "concern": "Protect uploads", "interval": "1h"}, http.StatusCreated)["id"].(string)
	f.activated(advocate, "nothing-actionable")
	f.told("initiative", configured, "Project: uploads ("+uploads+"), "+uploadsFacts+"\n")

	f.neverTold(private)

	if err := os.RemoveAll(filepath.Join(f.remotes, "acme", "gadgets.git")); err != nil {
		t.Fatal(err)
	}
	checkFacts(t, "second design", f.design(session, "And now?"), configured,
		"- `uploads` ("+uploadsFacts+") is open at `uploads/`.",
		"- `gadgets` ("+gadgetsFacts+") could not be read: ")
}

func TestAgentsAreToldThatAProjectWaitsForAHostTheRunningFactorySupports(t *testing.T) {
	f, _, private := factoryWithTokens(t)
	f.stop()
	f.gitlab = nil
	f.start(journeyConfig(nil))
	const unconfigured = "- gitlab: supported, but not configured on this service."
	f.agents.on("design", func(*testing.T, turns.Request) (string, error) { return "It waits.", nil })
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	checkFacts(t, "design", f.design(session, "Why does uploads wait?"), unconfigured,
		"- `widgets` ("+widgetsFacts+") is open at `widgets/`.",
		"- `uploads` ("+uploadsFacts+hostWaits+") is not open.")

	f.handIn("beside-a-waiting-project")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	for _, turnType := range []string{"draft", "implement"} {
		f.told(turnType, unconfigured, "; project settings: "+widgetsFacts+"\n", "- `uploads` ("+uploadsFacts+hostWaits+")\n")
	}
	f.told("manage", unconfigured, "; project settings: "+widgetsFacts+"\n")
	f.activated(f.initiative("Reliability"), "nothing-actionable")
	f.told("initiative", unconfigured, "Project: widgets ("+f.project+"), "+widgetsFacts+"\n")

	f.neverTold(private)
}
