package journey

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) flakePage(path string) store.FlakePage {
	f.t.Helper()
	var page store.FlakePage
	body := f.request(http.MethodGet, path, nil, http.StatusOK)
	if err := json.Unmarshal(body, &page); err != nil || page.Flakes == nil {
		f.t.Fatalf("expected a page with a flakes array, got %s (%v)", body, err)
	}
	return page
}

func (f *factory) deleteFlakes(path string, want int) {
	f.t.Helper()
	body := f.request(http.MethodDelete, path, nil, http.StatusOK)
	var result map[string]int
	if err := json.Unmarshal(body, &result); err != nil || len(result) != 1 || result["deleted"] != want {
		f.t.Fatalf("delete %s returned %s (%v), want %d deleted", path, body, err, want)
	}
}

func (f *factory) recordFlake(ws store.Subject, at time.Time, unit, output string) string {
	f.t.Helper()
	var ref string
	if output != "" {
		var err error
		ref, err = f.server.Store.PutBlob(ws.ID, []byte(output))
		if err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.server.Store.Update(f.t.Context(), func(tx *store.Tx) error {
		return tx.RecordFlake(ws, unit, "check uploads", ref, at)
	}); err != nil {
		f.t.Fatal(err)
	}
	return ref
}

func TestProjectFlakePagesReachEveryTiedRunAndIncludeFullOutput(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, work := f.handIn("uploads")
	f.card("ratify")
	ws, _ := byID(f.board(), work)
	const path = "/projects/widgets/flakes"
	f.request(http.MethodGet, "/projects/unknown/flakes", nil, http.StatusNotFound)
	for _, query := range []string{"since=", "since=bad", "since=2025-01-01T00:00:00Z&since=", "after=bad", "limit=0", "limit=201"} {
		f.request(http.MethodGet, path+"?"+query, nil, http.StatusBadRequest)
	}
	at := time.Unix(0, 0).UTC()
	historical := strings.Repeat("failed check\n", 600) + "--- rerun ---\npass"
	f.recordFlake(ws, at.Add(time.Nanosecond), "later", "")
	f.recordFlake(ws, at.Add(-time.Nanosecond), "first", historical)
	if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
		for i := range 201 {
			if err := tx.RecordFlake(ws, fmt.Sprint(i), "tied", "", at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	page := f.flakePage(path)
	first := store.Flake{At: at.Add(-time.Nanosecond), Workstream: ws.Name, Unit: "first", Selection: "check uploads", Output: historical}
	if len(page.Flakes) != 200 || page.Next == "" || page.Flakes[0] != first {
		t.Fatalf("first page has %d runs, cursor %q, expected historical first run", len(page.Flakes), page.Next)
	}
	last := f.flakePage("/projects/" + f.project + "/flakes?after=" + url.QueryEscape(page.Next))
	if len(last.Flakes) != 3 || last.Next != "" || last.Flakes[2].Unit != "later" {
		t.Fatalf("last page: %+v", last)
	}
	for i, run := range append(page.Flakes[1:], last.Flakes[:2]...) {
		if run.At != at || run.Unit != fmt.Sprint(i) || run.Output != "" {
			t.Fatalf("tie %d: %+v", i, run)
		}
	}
	recent := f.flakePage(path + "?since=1970-01-01T01:00:00%2B01:00&limit=1")
	if len(recent.Flakes) != 1 || recent.Flakes[0].Unit != "0" || recent.Next == "" {
		t.Fatalf("inclusive offset cutoff: %+v", recent)
	}
	if after := f.flakePage(path + "?since=1970-01-01T00:00:00.0000000001Z"); len(after.Flakes) != 1 || after.Flakes[0].Unit != "later" {
		t.Fatalf("between nanoseconds: %+v", after)
	}
	if future := f.flakePage(path + "?since=9999-12-31T23:59:59Z"); len(future.Flakes) != 0 || future.Next != "" {
		t.Fatalf("future cutoff: %+v", future)
	}
}

func TestDeletingProjectFlakesKeepsSharedAndLiveEvidenceAcrossRestart(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, first, second := f.sibling("uploads")
	f.card("ratify")
	ws, _ := byID(f.board(), first)
	other, _ := byID(f.board(), second)
	boundary := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	old := boundary.Add(-time.Nanosecond)
	ref := f.recordFlake(ws, old, "old", "shared")
	f.recordFlake(ws, old, "silent", "")
	retired := f.recordFlake(ws, old, "duplicate", "old output")
	f.recordFlake(ws, old, "duplicate", "old output")
	f.recordFlake(ws, boundary, "keep", "shared")
	f.recordFlake(ws, boundary.Add(time.Nanosecond), "later", "")
	f.recordFlake(other, old, "other", "shared")
	unrelated, err := f.server.Store.PutBlob(f.project, []byte("unrelated"))
	if err != nil {
		t.Fatal(err)
	}
	projectRef := strings.Replace(ref, first, f.project, 1)
	retiredRef := strings.Replace(retired, first, f.project, 1)
	const path = "/projects/widgets/flakes"
	const cutoff = "2025-01-02T04:04:05.123456789%2B01:00"
	const query = "?before=" + cutoff
	f.request(http.MethodDelete, "/projects/unknown/flakes"+query, nil, http.StatusNotFound)
	for _, bad := range []string{"", "?before", "?before=", "?before=bad", "?before=2025-02-30T00:00:00Z", "?before=2025-02-01T00:00:00-24:00", query + "&before=", query + "&before=" + cutoff, query + "&before=%zz"} {
		f.request(http.MethodDelete, path+bad, nil, http.StatusBadRequest)
	}
	f.deleteFlakes(path+"?before=0001-01-01T00:00:00Z", 0)
	before := f.flakePage(path).Flakes
	if len(before) != 6 {
		t.Fatalf("runs before deletion: %+v", before)
	}
	f.deleteFlakes("/projects/"+f.project+"/flakes"+query, 4)
	f.deleteFlakes(path+query, 0)
	f.request(http.MethodGet, "/blobs/"+retiredRef, nil, http.StatusNotFound)
	if _, err := os.Stat(filepath.Join(f.root, "blobs", retiredRef)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("last project link for %s: %v", retiredRef, err)
	}
	if kept := f.flakePage(path).Flakes; !slices.Equal(kept, before[4:]) {
		t.Fatalf("runs after deletion: %+v", kept)
	}
	f.stop()
	f.start(journeyConfig(nil))
	if kept := f.flakePage(path).Flakes; !slices.Equal(kept, before[4:]) {
		t.Fatalf("runs after restart: %+v", kept)
	}
	f.agents.on("initiative", func(t *testing.T, req turns.Request) (string, error) {
		raw := call(t, req, "flakes", map[string]time.Time{"since": old})
		var rows []struct{ Data store.Flake }
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 2 || rows[0].Data != before[4] || rows[1].Data != before[5] {
			t.Errorf("initiative observations: %s (%v)", raw, err)
		}
		call(t, req, "finish", map[string]string{"outcome": "nothing-actionable", "reason": "No recurring failure", "findings": "Two runs"})
		return "", nil
	})
	f.activated(f.initiative("Reliability", "flakes"), "nothing-actionable")
	f.deleteFlakes(path+"?before=9999-12-31T23:59:59Z", 2)
	if got := f.flakePage(path); len(got.Flakes) != 0 || got.Next != "" {
		t.Fatalf("deleted project history: %+v", got)
	}
	f.request(http.MethodGet, "/blobs/"+projectRef, nil, http.StatusNotFound)
	for blob, want := range map[string]string{ref: "shared", retired: "old output", unrelated: "unrelated"} {
		if got := string(f.request(http.MethodGet, "/blobs/"+blob, nil, http.StatusOK)); got != want {
			t.Errorf("blob %s contains %q", blob, got)
		}
	}
	if got := f.flakePage("/projects/gadgets/flakes").Flakes; len(got) != 1 || got[0].Output != "shared" || got[0].Unit != "other" {
		t.Fatalf("other project's runs: %+v", got)
	}
}

func TestFailedFlakeDeletionRetainsEvidenceAndRestartFinishesCommittedCleanup(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, work := f.handIn("uploads")
	f.card("ratify")
	ws, _ := byID(f.board(), work)
	at := time.Unix(1, 0).UTC()
	ref := f.recordFlake(ws, at, "first", "retired")
	f.recordFlake(ws, at, "second", "reused")
	projectRef := strings.Replace(ref, work, f.project, 1)
	const path = "/projects/widgets/flakes"
	before := f.flakePage(path)
	f.stop()
	db, err := sql.Open("sqlite", filepath.Join(f.root, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_delete AFTER DELETE ON flakes WHEN OLD.unit = 'second'
		BEGIN SELECT RAISE(ABORT, 'cannot delete'); END`); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, path+"?before=2000-01-01T00:00:00Z", nil, http.StatusInternalServerError)
	if got := f.flakePage(path).Flakes; !slices.Equal(got, before.Flakes) {
		t.Fatalf("runs after failed deletion: %+v", got)
	}
	f.stop()
	if _, err := db.Exec("DROP TRIGGER fail_delete"); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(nil))
	if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
		_, err := tx.DeleteFlakes(f.project, at.Add(time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.request(http.MethodGet, "/blobs/"+projectRef, nil, http.StatusNotFound)
	f.recordFlake(ws, at.Add(time.Second), "new", "reused")
	f.stop()
	f.start(journeyConfig(nil))
	if _, err := os.Stat(filepath.Join(f.root, "blobs", projectRef)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired output after restart: %v", err)
	}
	if got := f.flakePage(path).Flakes; len(got) != 1 || got[0].Unit != "new" || got[0].Output != "reused" {
		t.Fatalf("reused output after restart: %+v", got)
	}
}

func TestConcurrentFlakeReadsAndDeletionKeepNewRunsWithTheSameOutput(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, work := f.handIn("uploads")
	f.card("ratify")
	ws, _ := byID(f.board(), work)
	at := time.Unix(0, 0).UTC()
	const output = "intermittent failure"
	ref := f.recordFlake(ws, at, "initial", output)
	const path = "/projects/widgets/flakes"
	for range 20 {
		at = at.Add(time.Nanosecond)
		done := make(chan error, 1)
		go func(start time.Time) {
			done <- f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
				return tx.RecordFlake(ws, "next", "", ref, start)
			})
		}(at)
		read := make(chan error, 1)
		go func() {
			read <- f.server.Store.View(t.Context(), func(rd *store.Reader) error {
				runs, err := rd.Flakes(ws.Project, time.Time{})
				for _, run := range runs {
					if run.Output != output {
						return fmt.Errorf("concurrent read got %q", run.Output)
					}
				}
				return err
			})
		}()
		f.deleteFlakes(path+"?before="+at.Format(time.RFC3339Nano), 1)
		if err := errors.Join(<-done, <-read); err != nil {
			t.Fatal(err)
		}
		if got := f.flakePage(path).Flakes; len(got) != 1 || got[0].At != at || got[0].Output != output {
			t.Fatalf("retained runs at %s: %+v", at, got)
		}
	}
}
