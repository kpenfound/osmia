package intakejourney

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDesignTurnReadsPreparedUpstreamThroughProductionTools(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := servicetest.PrepareDesignEnforcement(t, "", "")
	clone := d.Clone
	home := filepath.Dir(clone)
	source := filepath.Join(home, "source")
	upstream := strings.TrimSpace(fixturekit.DemoGit(t, home, "-C", clone, "remote", "get-url", "upstream"))
	fixturekit.DemoGit(t, home, "clone", "--quiet", upstream, source)
	advance := func(name string) string {
		fixturekit.Must(t, os.MkdirAll(filepath.Join(source, "internal", name), 0700))
		fixturekit.Must(t, os.WriteFile(filepath.Join(source, "internal", name, "code.go"), []byte("package "+name+"\n"), 0600))
		fixturekit.Must(t, os.WriteFile(filepath.Join(source, "README.md"), []byte(name+" upstream\n"), 0600))
		fixturekit.DemoGit(t, home, "-C", source, "add", ".")
		fixturekit.DemoGit(t, home, "-C", source, "-c", "user.name=Owner", "-c", "user.email=owner@example.invalid", "commit", "-qm", name)
		fixturekit.DemoGit(t, home, "-C", source, "push", "--quiet", "origin", "main")
		return strings.TrimSpace(fixturekit.DemoGit(t, home, "-C", source, "rev-parse", "HEAD"))
	}
	first := advance("first")
	fork := filepath.Join(home, "fork.git")
	fixturekit.DemoGit(t, home, "clone", "--quiet", "--bare", clone, fork)
	fixturekit.DemoGit(t, home, "-C", clone, "remote", "add", "origin", fork)
	fixturekit.DemoGit(t, home, "-C", clone, "checkout", "-qb", "local-work")
	worktree := filepath.Join(home, "existing-worktree")
	fixturekit.DemoGit(t, home, "-C", clone, "worktree", "add", "--detach", worktree, "HEAD")
	fixturekit.Must(t, os.WriteFile(filepath.Join(clone, "README.md"), []byte("dirty local content"), 0600))
	state := func() string {
		return fixturekit.DemoGit(t, home, "-C", clone, "show-ref", "--heads") +
			fixturekit.DemoGit(t, home, "-C", clone, "status", "--porcelain") +
			fixturekit.DemoGit(t, home, "-C", clone, "worktree", "list", "--porcelain")
	}
	before := state()
	s, c := journey.StartT(t, journey.Enforce(journey.Options{Options: d.Options}, d.Enforcement))
	project := servicetest.AddDesignProject(t, c.Client, clone)
	lazyClone := filepath.Join(t.TempDir(), "lazy")
	fixturekit.DemoGit(t, filepath.Dir(lazyClone), "clone", "--quiet", clone, lazyClone)
	lazyCommit := intakefixture.Upstream(t, lazyClone)
	added, err := c.AddProject(ctx, api.ProjectAddRequest{Name: "lazy", Upstream: "dagger/dagger", Clone: lazyClone})
	fixturekit.Must(t, err)
	lazy := added.Project.ID
	intakefixture.WriteCharter(t, c, lazy, "1. Lazy reference.\n")
	opened, err := c.OpenDesign(ctx, project)
	fixturekit.Must(t, err)
	second := ""
	calls := 0
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	d.Engine.Turns["*"] = func(ctx context.Context, req agent.Request, _ *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		calls++
		want, name := first, "first"
		if calls == 2 {
			want, name = second, "second"
		}
		if !strings.Contains(req.Prompt, "internal."+name) || !strings.Contains(req.Prompt, "one commit for this turn") {
			fail("context lacks upstream map or current read guidance: %s", req.Prompt)
		}
		read := func(repo config.ProjectID, path, commit, content string) {
			out, err := fixturekit.CallTool(ctx, tools, intake.DesignReadRepoToolName, map[string]any{"repo": repo, "path": path})
			var got struct {
				Repo                              config.ProjectID
				Upstream, Branch, Commit, Content string
				Files                             []string
			}
			if err != nil {
				fail("read %s %s: %v", repo, path, err)
				return
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				fail("decode: %v", err)
				return
			}
			if got.Repo != repo || got.Upstream != "dagger/dagger" || got.Branch != "main" || got.Commit != commit {
				fail("provenance: %s", out)
			}
			if content != "" && got.Content != content {
				fail("content: %s", out)
			}
			if path == "internal" && (len(got.Files) == 0 || got.Files[0] != "first") {
				fail("directory: %s", out)
			}
		}
		read(project, "README.md", want, name+" upstream\n")
		if calls == 1 {
			second = advance("second")
			fixturekit.Must(t, os.Rename(upstream, upstream+"-away"))
			defer func() { fixturekit.Must(t, os.Rename(upstream+"-away", upstream)) }()
			read(project, "README.md", first, "first upstream\n")
			read(project, "internal", first, "")
			fixturekit.Must(t, os.Rename(filepath.Join(filepath.Dir(lazyClone), "remotes", "dagger", "dagger.git"), filepath.Join(filepath.Dir(lazyClone), "remotes", "dagger", "away.git")))
			out, err := fixturekit.CallTool(ctx, tools, intake.DesignReadRepoToolName, map[string]any{"repo": lazy, "path": "README.md"})
			if err == nil || out != "" {
				fail("lazy fetch failure returned code: %q %v", out, err)
			}
			for _, detail := range []string{string(lazy), "dagger/dagger", "main"} {
				if err != nil && !strings.Contains(err.Error(), detail) {
					fail("fetch error lacks %s: %v", detail, err)
				}
			}
			fixturekit.Must(t, os.Rename(filepath.Join(filepath.Dir(lazyClone), "remotes", "dagger", "away.git"), filepath.Join(filepath.Dir(lazyClone), "remotes", "dagger", "dagger.git")))
			read(lazy, "README.md", lazyCommit, "hi\n")
			lazyUpstream := filepath.Join(filepath.Dir(lazyClone), "remotes", "dagger", "dagger.git")
			fixturekit.Must(t, os.Rename(lazyUpstream, lazyUpstream+"-away"))
			read(lazy, "README.md", lazyCommit, "hi\n")
			fixturekit.Must(t, os.Rename(lazyUpstream+"-away", lazyUpstream))
		}
		return &agent.Result{ClaudeID: "upstream-design", ResultText: "inspected"}, nil
	}
	for turn := 1; turn <= 2; turn++ {
		_, err := c.DesignMessage(ctx, opened.Design.Workstream, "Inspect upstream")
		fixturekit.Must(t, err)
		settled(t, c, opened.Design.Workstream, turn)
	}
	if calls != 2 || len(problems) > 0 {
		t.Fatalf("calls %d: %s", calls, strings.Join(problems, "\n"))
	}
	if after := state(); after != before {
		t.Fatalf("checkout changed:\n%s\n%s", before, after)
	}
	dirty, err := os.ReadFile(filepath.Join(clone, "README.md"))
	fixturekit.Must(t, err)
	if string(dirty) != "dirty local content" {
		t.Fatalf("working file: %s", dirty)
	}
	_ = s
}
