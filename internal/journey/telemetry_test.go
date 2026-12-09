package journey

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
)

func (w *outside) exported(workstream string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, _ := json.Marshal(w.posts["/otel/v1/traces"])
	return strings.Contains(string(data), `{"key":"osmia.workstream","value":{"stringValue":"`+workstream+`"}}`)
}

func TestSpansKeepArrivingAfterAFinishedWorkstreamIsDeleted(t *testing.T) {
	collector := newOutside(t)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.server.URL + "/otel" })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))

	_, first := f.handIn("uploads-first")
	f.answer(f.card("ratify"), "ratify", "")
	f.answer(f.card("deliver"), "ready", "")
	f.eventually("the first pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.eventually("the first workstream's spans exported", func(server.Board) bool { return collector.exported(first) })
	f.host.merge(1)
	f.eventually("the first workstream deleted", func(b server.Board) bool { return state(b, first) == "" })

	_, second := f.handIn("uploads-second")
	f.card("ratify")
	f.eventually("the spans of a workstream that started after the deletion exported", func(server.Board) bool { return collector.exported(second) })
}

func TestAnExportPositionAheadOfEveryRowIsRepairedAndSpansArrive(t *testing.T) {
	collector := newOutside(t)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.server.URL + "/otel" })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	if err := f.server.Store.Update(context.Background(), func(tx *store.Tx) error { return tx.SetSetting("telemetry-cursor", "90000") }); err != nil {
		t.Fatal(err)
	}

	_, ws := f.handIn("uploads-ahead")
	f.card("ratify")
	f.eventually("the workstream's spans exported", func(server.Board) bool { return collector.exported(ws) })
	var last int64
	if err := f.server.Store.View(context.Background(), func(r *store.Reader) (err error) { last, err = r.LastSeq(); return }); err != nil {
		t.Fatal(err)
	}
	if last <= 90000 {
		t.Fatalf("the newest history row is numbered %d, want a number past the position the exporter once held", last)
	}
}
