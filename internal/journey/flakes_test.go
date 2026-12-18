package journey

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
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

type selectTwoChecks struct{}

func (selectTwoChecks) Evaluate(context.Context, systemone.Request) (systemone.Response, error) {
	return systemone.Response{Answers: map[string]systemone.Answer{
		"check-0": {Kind: systemone.KindNoul, Noul: 1},
		"check-1": {Kind: systemone.KindNoul, Noul: 1},
		"check-2": {Kind: systemone.KindNoul, Noul: 0},
	}}, nil
}

func TestHistoricalFlakesStayWithTheProjectAfterWorkstreamDeletion(t *testing.T) {
	f := newFactory(t, nil)
	other := f.gadgets()
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	_, workstream := f.handIn("uploads")
	ratify := f.card("ratify")
	ws, _ := byID(f.board(), workstream)
	before := f.now().Add(-time.Hour)
	after := before.Add(time.Minute)
	const output = "✘ uploads\nTestResume: offset mismatch"
	f.recordFlake(ws, before, "resume", output)
	f.recordFlake(ws, after, "dedupe", "")
	f.answer(ratify, "ratify", "")
	deliver := f.card("deliver")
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
	if len(runs) != 2 || runs[0].Unit != "resume" || runs[1].Unit != "dedupe" || runs[0].Output != output || runs[1].Output != "" {
		t.Fatalf("flaky runs after deletion: %+v", runs)
	}
	for _, run := range runs {
		if run.At.Before(before) || run.At.After(after) || run.Workstream != "Resumable uploads" || run.Selection != "check uploads" {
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

func TestAnInitiativeReadsAndCitesCompactAndHistoricalFlakesTogether(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	_, workstream := f.handIn("uploads")
	ratify := f.card("ratify")
	ws, _ := byID(f.board(), workstream)
	since := f.now().Add(-time.Hour).UTC()
	historical := "FAIL: TestUpload\n\n--- rerun ---\n\n" + strings.Repeat("passing log\n", 500) + "PASS: TestUpload"
	f.recordFlake(ws, f.now(), "resume", "FAIL: TestResume")
	ref, err := f.server.Store.PutBlob(workstream, []byte(historical))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
		return tx.RecordFlake(ws, "upload", "", ref, since)
	}); err != nil {
		t.Fatal(err)
	}
	f.answer(ratify, "ratify", "")
	f.card("deliver")
	f.stop()
	f.start(journeyConfig(nil))
	runs := f.flakes(f.project, since)
	if len(runs) != 2 || runs[0].Output != historical || runs[1].Output != "FAIL: TestResume" || runs[1].Selection != "check uploads" {
		t.Fatalf("stored flakes: %+v", runs)
	}
	f.agents.on("initiative", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "list_work", nil)
		call(t, req, "read_suggestions", nil)
		raw := call(t, req, "flakes", map[string]time.Time{"since": since})
		var rows []struct {
			ID   string
			Data store.Flake
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 2 || rows[0].Data != runs[0] || rows[1].Data != runs[1] {
			t.Errorf("unexpected flake observations: %s, %v", raw, err)
			return "", errors.New("missing flake evidence")
		}
		call(t, req, "propose", map[string]any{"title": "Investigate upload flakes", "problem": "Intermittent upload failures", "work": "Check retry timing", "why_now": "Two failed checks", "goal": "Reliable uploads", "observations": []string{rows[0].ID, rows[1].ID}})
		return "", nil
	})
	events := f.activated(f.initiative("Reliability", "flakes"), "proposed")
	brief := f.document(events[len(events)-1].Body.Design, "brief.md")
	for _, run := range runs {
		output, _ := json.Marshal(run.Output)
		if !strings.Contains(brief, `"output": `+string(output)) {
			t.Errorf("proposal lost the output for %s: %s", run.Unit, brief)
		}
	}
}

func TestGuardrailFlakesAreReportedOnTheAttempt(t *testing.T) {
	collector := newOutside(t)
	f := newFactory(t, func(cfg *config.Config) { cfg.Telemetry.Endpoint = collector.server.URL + "/otel" })
	f.checks.flakySelections = []string{"check uploads"}
	f.startClimb(guardrailSpec, climbScore("90"))
	f.card("deliver")
	f.eventually("the flaky guardrail pass exported with its attempt", func(server.Board) bool {
		for _, span := range collector.spans() {
			if span.name == "osmia.check" && span.attrs["osmia.state"] == "passed" && span.attrs["osmia.flaky"] == "1" && span.attrs["osmia.attempt"] == "1" && span.attrs["osmia.selection"] == "check uploads" {
				return true
			}
		}
		return false
	})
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
