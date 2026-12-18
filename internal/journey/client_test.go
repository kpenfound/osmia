package journey

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestSessionsRunOnAConnectedClientAndTheirWorkComesBack(t *testing.T) {
	none := 0
	f := newFactory(t, func(c *config.Config) { c.Capacity.LocalSlots = &none })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.handIn("uploads-remote")
	f.eventually("the draft waiting for a client", func(b server.Board) bool { return len(b.Turns) == 1 && b.Turns[0].State == "queued" })
	if ran := f.agents.turnsOf("draft"); len(ran) != 0 {
		t.Fatal("a session ran on the service's machine although it has no slots")
	}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	worker := &fleet.Worker{Server: f.url, Name: "workshop", Slots: 2, Sandbox: "none", Root: t.TempDir(), Sessions: f.agents, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })

	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	pr := f.host.pull(1)
	for _, file := range []string{"resume.txt", "dedupe.txt"} {
		if out := git(t, "-C", f.upstream, "show", pr.Head+":"+file); !strings.Contains(out, "built by") {
			t.Fatalf("%s, written on the client, is not on the pushed branch: %q", file, out)
		}
	}
	clients := string(f.request(http.MethodGet, "/clients", nil, http.StatusOK))
	if !strings.Contains(clients, `"name":"local","sandbox":"confined"`) || !strings.Contains(clients, `"name":"workshop","sandbox":"none","slots":2`) || !strings.Contains(clients, `"limit":2`) {
		t.Fatalf("the client list: %s", clients)
	}
	for _, req := range f.agents.turnsOf("implement") {
		if strings.HasPrefix(req.View, f.root) {
			t.Fatalf("a builder's session ran in the service's own directory %s", req.View)
		}
	}
}

func TestRemoteCandidatePreservesTrackedLinksAndDeliberateLinkChanges(t *testing.T) {
	none := 0
	f := newFactory(t, func(c *config.Config) { c.Capacity.LocalSlots = &none })
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{Checks: flow.AgentChecks, CI: flow.NoCI}, http.StatusOK)
	for name, target := range map[string]string{
		".claude/skills": "../skills/",
		".codex/skills":  "../skills",
		"diff.patch":     "README",
		"obsolete":       "README",
		"retarget":       "README",
		"tools":          "skills",
	} {
		path := filepath.Join(f.scratch, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(f.scratch, "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.scratch, "add", ".")
	f.upstreamCommit("skills/SKILL.md", "resume")
	checkLink := func(req turns.Request, name, want string) {
		t.Helper()
		got, err := os.Readlink(filepath.Join(req.View, name))
		if err != nil || got != want {
			t.Errorf("%s: %s points to %q, want %q: %v", req.Turn.Type, name, got, want, err)
		}
	}
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		checkLink(req, ".claude/skills", "../skills/")
		checkLink(req, "retarget", "README")
		if !req.Type.Git || git(t, "-C", req.View, "rev-parse", "osmia-base") != git(t, "-C", f.upstream, "rev-parse", "main") {
			t.Error("remote builder lacks the recorded replay base")
		}
		for _, name := range []string{"retarget", "obsolete", "tools"} {
			if err := os.Remove(filepath.Join(req.View, name)); err != nil {
				return "", err
			}
		}
		if err := os.Symlink("skills/SKILL.md", filepath.Join(req.View, "retarget")); err != nil {
			return "", err
		}
		if err := os.Mkdir(filepath.Join(req.View, "tools"), 0700); err != nil {
			return "", err
		}
		if err := os.Symlink("../generated", filepath.Join(req.View, "tools", "output")); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Updated the skill links."})
		return "Done.", nil
	})
	checkCandidate := func(req turns.Request) {
		t.Helper()
		checkLink(req, ".claude/skills", "../skills/")
		checkLink(req, ".codex/skills", "../skills")
		checkLink(req, "retarget", "skills/SKILL.md")
		checkLink(req, "tools/output", "../generated")
		if _, err := os.Lstat(filepath.Join(req.View, "obsolete")); !os.IsNotExist(err) {
			t.Errorf("%s: obsolete link remains: %v", req.Turn.Type, err)
		}
		if data, err := os.ReadFile(filepath.Join(req.View, "README")); err != nil || string(data) != "widgets\n" {
			t.Errorf("%s: diff overlay changed README: %q, %v", req.Turn.Type, data, err)
		}
	}
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		checkCandidate(req)
		checkLink(req, "diff.patch", "README")
		if !req.Type.Commands || req.Type.Writable || !strings.Contains(git(t, "-C", req.View, "diff", "--name-only", "osmia-base", "osmia-reviewed"), "retarget") {
			t.Errorf("remote review lacks the link change or has the wrong permissions: %+v", req.Type)
		}
		call(t, req, "verdict", map[string]string{"decision": "satisfactory", "summary": "Links verified.", "title": "Update skill links", "body": "Point at the skill."})
		return "Approved.", nil
	})
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	worker := fleet.Worker{Server: f.url, Name: "workshop", Slots: 1, Sandbox: "none", Root: t.TempDir(), Sessions: f.agents, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	f.agents.on("manage", manager(map[string][2]string{"final-outcome": {"deliver", "The skill links were checked."}}))
	f.handInDirect("remote-links")
	f.card("deliver")
	head := f.host.pull(1).Head
	if diff := git(t, "-C", f.upstream, "diff", "--name-status", "--no-renames", "main", head); diff != "D\tobsolete\nM\tretarget\nD\ttools\nA\ttools/output" {
		t.Errorf("pushed changes: %s", diff)
	}
	if target := git(t, "-C", f.upstream, "show", head+":retarget"); target != "skills/SKILL.md" {
		t.Errorf("pushed link points to %q", target)
	}
}

type codexBuilder struct {
	test   *testing.T
	runner *sessions.Runner
}

func (builder codexBuilder) Run(ctx context.Context, request turns.Request) (turns.Result, error) {
	result, err := builder.runner.Run(ctx, request)
	if err == nil {
		call(builder.test, request, "done", map[string]string{"summary": result.Reply})
	}
	return result, err
}

func TestCodexSpendOnAClientCountsEachAttemptOnceAgainstTheWorkstreamBudget(t *testing.T) {
	codex := agenttest.Session(t, "codex",
		agenttest.Turn{End: agenttest.TurnFailed, ResultText: "Interrupted.", Usage: &agenttest.Usage{Input: 100_000}},
		agenttest.Turn{ResultText: "Uploads resume.", Files: map[string]string{"resume.txt": "done"}, Usage: &agenttest.Usage{CacheRead: 500_000, Output: 50_000}},
	)
	t.Setenv("PATH", codex.Dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	collector := newOutside(t)
	none := 0
	factory := newFactory(t, func(cfg *config.Config) {
		cfg.Capacity.LocalSlots = &none
		cfg.Profiles["default"] = config.Profile{Agent: "codex", Model: "gpt-6.3-astra"}
		cfg.Budget.DirectUSD = 3
		cfg.Telemetry.Endpoint = collector.server.URL + "/otel"
	})
	root := t.TempDir()
	runner, err := sessions.New(root, config.Sandbox{Provider: config.SandboxNone}, nil)
	if err != nil {
		t.Fatal(err)
	}
	worker := fleet.Worker{Server: factory.url, Name: "workshop", Slots: 1, Sandbox: runner.Sandbox(), Root: root, Sessions: codexBuilder{t, runner}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })

	factory.handInDirect("uploads-codex")
	budget := factory.card("budget")
	workstream, _ := subject(factory.board(), "workstream", "")
	data, err := flow.Workstream(workstream)
	if err != nil || data.CostUSD != 3 || data.BudgetUSD != 3 || !strings.Contains(budget.Question, "cost 3.00 USD of its 3.00 USD") {
		t.Fatalf("workstream cost %g of %g USD (%v), budget card %q", data.CostUSD, data.BudgetUSD, err, budget.Question)
	}
	var spans []exportedSpan
	factory.eventually("the builder's retry and completion spans", func(server.Board) bool {
		spans = collector.turnSpansOf("implement")
		return len(spans) >= 2
	})
	if spanNames(spans) != "osmia.turn-retry, osmia.turn" {
		t.Fatalf("builder exported %s", spanNames(spans))
	}
	for index, usd := range []string{"0.8", "3"} {
		attrs := spans[index].attrs
		if attrs["osmia.client"] != "workshop" || attrs["osmia.cost_usd"] != usd || attrs["osmia.cost_known"] != "true" {
			t.Errorf("%s: want %s USD on workshop, got %v", spans[index].name, usd, attrs)
		}
	}
	wantTokens(t, spans[0], 1, 0, tokens(100_000, 0, 0, 0))
	wantTokens(t, spans[1], 1, 0, tokens(0, 500_000, 0, 50_000))
}
