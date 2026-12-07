package service

import (
	"context"
	"encoding/json"
	"github.com/kpenfound/osmia/internal/bundle"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/projectstore"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

// The manager's view holds the latest revision of each workstream
// document, never the tool-call or inspection records, and each staging
// replaces the one before it.
func TestManagerViewStagesLatestDocuments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	home := t.TempDir()
	opts := fixtureAt(t, home)
	cfg, err := projectstore.LoadConfig(opts.Config)
	fixturekit.Must(t, err)
	owner := trace.Actor{Kind: "owner", ID: "local"}
	repo, err := trace.Create(ctx, cfg.Root, cfg.Project, fixturekit.DemoStart, owner)
	fixturekit.Must(t, err)
	defer repo.Close()
	fixturekit.Must(t, repo.CreateWorkstream(ctx, fixturekit.Stream, fixturekit.DemoStart, owner))
	document := func(id string, revision int, path, content string) trace.Document {
		return trace.Document{Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision, Project: fixturekit.Project, Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: architectActor, Cause: "fixture", Depth: 1},
			Path: path, Content: content}
	}
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{
		document(plan.SpecDocument, 1, plan.SpecPath, "# First draft\n"),
		document(plan.PlanDocument, 1, plan.PlanPath, `{"version":2}`),
		document("tool-call", 1, "tools/tool-call.json", `{"secret":"call"}`),
		document("inspection-1", 1, "inspections/inspection-1.json", `{"secret":"inspection"}`),
	}))
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{document(plan.SpecDocument, 2, plan.SpecPath, "# Second draft\n")}))

	workspace := filepath.Join(home, "staged")
	fixturekit.Must(t, os.MkdirAll(filepath.Join(workspace, "stale"), 0700))
	paths, err := StageManagerDocuments(repo, fixturekit.Stream, workspace)
	fixturekit.Must(t, err)
	if !slices.Equal(paths, []string{plan.PlanPath, plan.SpecPath}) {
		t.Fatalf("paths: %v", paths)
	}
	for name, want := range map[string]string{plan.SpecPath: "# Second draft\n", plan.PlanPath: `{"version":2}`} {
		if data, err := os.ReadFile(filepath.Join(workspace, name)); err != nil || string(data) != want {
			t.Fatalf("%s: %q %v", name, data, err)
		}
	}
	for _, name := range []string{"stale", "tools", "inspections"} {
		if _, err := os.Stat(filepath.Join(workspace, name)); !os.IsNotExist(err) {
			t.Fatalf("%s is staged: %v", name, err)
		}
	}
	ruling := trace.Ruling{Header: trace.Header{Schema: "osmia.trace.ruling", Version: trace.Version, ID: "answer-1", Revision: 1, Project: fixturekit.Project, Workstream: fixturekit.Stream, At: fixturekit.DemoStart, Actor: trace.Actor{Kind: "agent", ID: trace.Manager}, Cause: "fixture"}, QuestionID: "1", QuestionRevision: 1, Decision: trace.DecisionAnswer, ReturnedAnswer: strings.Repeat("Recorded engineering evidence. ", 40000)}
	fixturekit.Must(t, repo.Append(ctx, ruling))
	paths, err = StageManagerDocuments(repo, fixturekit.Stream, workspace)
	fixturekit.Must(t, err)
	if !slices.Contains(paths, "questions") {
		t.Fatal("manager cannot access recorded answers")
	}
	body, err := os.ReadFile(filepath.Join(workspace, "questions/1/rulings.jsonl"))
	fixturekit.Must(t, err)
	var saved trace.Ruling
	fixturekit.Must(t, json.Unmarshal(body, &saved))
	if saved.ReturnedAnswer != ruling.ReturnedAnswer {
		t.Fatal("staged answer lost evidence")
	}
	b := bundle.Bundle{Decisions: []bundle.Decision{{Record: ruling.ID, QuestionID: ruling.QuestionID, Decision: ruling.Decision, ReturnedAnswer: ruling.ReturnedAnswer}, {Record: "owner-1", Decision: trace.DecisionRuling, OwnerResponse: "Do not publish", ReturnedAnswer: "Wait for owner approval"}}}
	brief := managerBrief(b)
	if len(brief) > 10000 || !strings.Contains(brief, "questions/1/rulings.jsonl") || !strings.Contains(brief, "Do not publish") || !strings.Contains(brief, "Wait for owner approval") {
		t.Fatal("manager briefing must reference evidence and preserve owner rulings")
	}
	if b.Decisions[0].ReturnedAnswer != ruling.ReturnedAnswer {
		t.Fatal("briefing changed the original answer")
	}

}
