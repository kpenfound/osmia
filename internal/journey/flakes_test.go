package journey

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
)

func (f *factory) flakes(project string, since time.Time) []store.Flake {
	f.t.Helper()
	var runs []store.Flake
	err := f.server.Store.View(f.t.Context(), func(reader *store.Reader) (err error) {
		runs, err = reader.Flakes(project, since)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return runs
}

func TestFlakyChecksPassReviewAndStayWithTheProjectAfterDeletion(t *testing.T) {
	f := newFactory(t, nil)
	other := f.gadgets()
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	const selection = "The service ran the 1 of 3 checks this change can affect."
	f.checks.flakySelections = []string{selection, ""}
	_, workstream := f.handIn("uploads")
	before := time.Now()
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")
	after := time.Now()
	if board := f.board(); len(board.Decisions) != 1 || board.Decisions[0].ID != deliver.ID || len(workgroups(board)) != 1 {
		t.Fatalf("only delivery should need attention:\n%s", f.describe())
	}
	reviews := f.agents.turnsOf("review-unit")
	if len(reviews) != 2 {
		t.Fatalf("got %d reviews for two flaky passes", len(reviews))
	}
	for _, review := range reviews {
		if !strings.Contains(review.Prompt, "on this exact candidate: passed.") || !strings.Contains(review.Prompt, "failed once and passed their rerun: dagger check") {
			t.Fatalf("reviewer did not see a flaky pass:\n%s", review.Prompt)
		}
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.host.merge(1)
	f.eventually("the workstream and its output deleted", func(board server.Board) bool {
		_, exists := byID(board, workstream)
		_, err := os.Stat(filepath.Join(f.root, "blobs", workstream))
		return !exists && errors.Is(err, os.ErrNotExist)
	})
	f.stop()
	f.start(journeyConfig(nil))
	runs := f.flakes(f.project, before)
	if len(runs) != 2 || runs[0].Unit != "resume" || runs[0].Selection != selection || runs[1].Unit != "dedupe" || runs[1].Selection != "" {
		t.Fatalf("flaky runs after deletion: %+v", runs)
	}
	for _, run := range runs {
		if run.At.Before(before) || run.At.After(after) || run.Workstream != "Resumable uploads" || run.Output != "FAIL: TestResume\n\n--- rerun ---\n\nPASS: TestResume" {
			t.Fatalf("recorded run: %+v", run)
		}
	}
	if recent := f.flakes(f.project, runs[1].At); len(recent) != 1 || recent[0] != runs[1] {
		t.Fatalf("runs since the second check: %+v", recent)
	}
	if leaked := f.flakes(other, time.Time{}); len(leaked) != 0 {
		t.Fatalf("another project's flakes: %+v", leaked)
	}
}

func TestFlakesAreDatedWhenChecksStartRunning(t *testing.T) {
	f := newFactory(t, func(cfg *config.Config) { cfg.Capacity.Checks = 1 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.checks.flakySelections = []string{"first selection", "second selection"}
	held, release := context.WithCancel(t.Context())
	defer release()
	var running atomic.Bool
	f.checks.onRun = func() {
		running.Store(true)
		<-held.Done()
	}
	f.handIn("uploads")
	f.answer(f.card("ratify"), "ratify", "")
	f.eventually("one unit running checks and the other waiting for capacity", func(board server.Board) bool {
		resume, _ := subject(board, "unit", "resume")
		dedupe, _ := subject(board, "unit", "dedupe")
		return running.Load() && resume.State == "checking" && dedupe.State == "checking"
	})
	cutoff := f.now()
	release()
	f.card("deliver")
	if recent := f.flakes(f.project, cutoff); len(recent) != 1 || recent[0].Selection != "second selection" {
		t.Fatalf("expected only the second run since %s, got %+v", cutoff, recent)
	}
}

func TestStartingWithAnOpenFlakeDecisionReleasesTheWorkstreamWithoutHandingInWork(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	queued := f.propose(flow.Proposal{Title: "Thumbnails", Brief: "# Thumbnails", Projects: []string{f.project}})
	group, workstream := f.handIn("uploads")
	ratify := f.card("ratify")
	f.stop()
	db, err := sql.Open("sqlite", filepath.Join(f.root, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TABLE flakes`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE subjects SET data = json_set(data, '$.flake_fixes', json('true')) WHERE id = ?`, f.project); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO decisions (id, kind, subject, project, workgroup, workstream, state, answerer, body, opened_at, held_since)
		VALUES ('d_flake', 'flake', ?, ?, ?, ?, 'open', 'owner', '{"question":"Open a workstream?"}', 1, 1)`, workstream, f.project, group, workstream); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(nil))
	board := f.board()
	if len(board.Decisions) != 1 || board.Decisions[0].ID != ratify.ID || len(workgroups(board)) != 1 || len(board.Queue) != 1 || board.Queue[0].ID != queued {
		t.Fatalf("expected only the queued proposal and work awaiting ratification: %+v", board)
	}
	if void := string(f.request(http.MethodGet, "/history/"+workstream+"?kind=decision-void", nil, http.StatusOK)); !strings.Contains(void, "d_flake") {
		t.Fatalf("the workstream did not record the decision's withdrawal: %s", void)
	}
	project, ok := byID(board, f.project)
	if !ok || projectData(t, project).Checks != provider || strings.Contains(string(project.Data), "flake_fixes") {
		t.Fatalf("project after restart: %s", project.Data)
	}
	f.request(http.MethodPatch, "/projects/widgets", server.ProjectSettings{CI: flow.NoCI}, http.StatusOK)
	f.answer(ratify, "ratify", "")
	if deliver := f.card("deliver"); deliver.Subject != workstream {
		t.Fatalf("delivery for a different workstream: %+v", deliver)
	}
	if runs := f.flakes(f.project, time.Time{}); len(runs) != 0 {
		t.Fatalf("ordinary passes recorded as flakes: %+v", runs)
	}
}
