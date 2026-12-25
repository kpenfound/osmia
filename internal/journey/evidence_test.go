package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

type askedForEvidence struct {
	pushed      flow.PushedCommit
	check, test string
}

type evidenceCI struct {
	statuses
	mu    sync.Mutex
	asked []askedForEvidence
}

func (ci *evidenceCI) Evidence(_ context.Context, pushed flow.PushedCommit, check, test string) (string, error) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	ci.asked = append(ci.asked, askedForEvidence{pushed, check, test})
	return "unit: failed", nil
}

func (f *factory) checkEvidence(group, message string, queries ...map[string]string) []string {
	f.t.Helper()
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		var replies []string
		for _, query := range queries {
			replies = append(replies, call(t, req, "check_evidence", query))
		}
		data, err := json.Marshal(replies)
		return string(data), err
	})
	var replies []string
	if reply := f.say(group, message); json.Unmarshal([]byte(reply), &replies) != nil || len(replies) != len(queries) {
		f.t.Fatalf("the manager replied %q", reply)
	}
	return replies
}

func TestCheckEvidenceOfAForkedGitLabProjectIsReadFromBothItsProjects(t *testing.T) {
	f := newFactory(t, nil)
	f.stop()
	remotes := filepath.Join(filepath.Dir(f.root), "gitlab")
	const upstream, fork = "labs/tools/uploads", "owner/uploads"
	for _, repository := range []string{upstream, fork} {
		path := filepath.Join(remotes, repository+".git")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		git(t, "clone", "--quiet", "--bare", f.upstream, path)
	}
	ci := &evidenceCI{statuses: statuses{flow.GitLabHost}}
	f.gitlab = &gitlab{git: workspace.Host{BaseURL: remotes}, host: &host{pulls: map[int]*pulls.PullRequest{}}, ci: ci}
	f.start(journeyConfig(nil))
	project := flow.ProjectData{Host: flow.GitLabHost, Upstream: upstream, Fork: fork, BaseBranch: "main", CI: gitlabCI}
	uploads := f.post("/projects", server.ProjectRequest{Name: "uploads", ProjectData: project}, http.StatusCreated)["id"].(string)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	handed := f.post("/handin", flow.HandIn{Key: "evidence", Projects: []string{f.project, uploads}, Brief: "# Resumable uploads"}, http.StatusAccepted)
	group, members := handed["workgroup"].(string), handed["workstreams"].([]any)
	widgets, workstream := members[0].(string), members[1].(string)
	f.answer(f.card("ratify"), "ratify", "")
	f.eventually("both members ready to deliver and the manager idle", func(b server.Board) bool {
		delivering := map[string]bool{}
		for _, d := range b.Decisions {
			delivering[d.Workstream] = delivering[d.Workstream] || d.Kind == "deliver"
		}
		managing := slices.ContainsFunc(b.Turns, func(turn store.Turn) bool { return turn.Type == "manage" })
		return delivering[widgets] && delivering[workstream] && !managing
	})

	pushed := flow.PushedCommit{Repository: fork, Upstream: upstream, Commit: git(t, "-C", filepath.Join(remotes, fork+".git"), "rev-parse", f.gitlab.host.pull(1).Head)}
	base := git(t, "-C", f.upstream, "rev-parse", "main")
	const unrecorded = "Refused: no matching push recorded for this workstream"
	const unsupported = "Refused: the project's CI does not provide this evidence"
	replies := f.checkEvidence(group, "Why did CI fail?",
		map[string]string{"workstream": workstream},
		map[string]string{"workstream": workstream, "commit": pushed.Commit, "check": "unit", "test": "TestUpload"},
		map[string]string{"workstream": workstream, "commit": base},
		map[string]string{"workstream": workstream, "commit": base, "check": "unit"},
		map[string]string{"workstream": widgets, "commit": pushed.Commit},
		map[string]string{"workstream": widgets},
	)
	report := upstream + "@" + pushed.Commit + "\nunit: failed"
	if want := []string{report, report, unrecorded, unrecorded, unrecorded, unsupported}; !slices.Equal(replies, want) {
		t.Errorf("the tool answered %q, want %q", replies, want)
	}
	if want := []askedForEvidence{{pushed: pushed}, {pushed, "unit", "TestUpload"}}; !slices.Equal(ci.asked, want) {
		t.Errorf("the reader was asked for %+v, want %+v", ci.asked, want)
	}

	f.stop()
	f.gitlab = nil
	f.start(journeyConfig(nil))
	replies = f.checkEvidence(group, "Can you see CI now?", map[string]string{"workstream": workstream}, map[string]string{"workstream": widgets})
	if want := []string{"Refused: the repository host gitlab is not configured", unsupported}; !slices.Equal(replies, want) {
		t.Errorf("without the GitLab host the tool answered %q, want %q", replies, want)
	}
}
