package trace

import (
	"reflect"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/readview"
)

func TestIndexedDocumentReadsPreserveOrderRefreshAndIsolation(t *testing.T) {
	r, _, _ := create(t)
	defer r.Close()
	add := func(id, path, content string, rev int) {
		t.Helper()
		h := header("document", id)
		h.Revision = rev
		if err := r.RecordDocuments(t.Context(), []Document{{Header: h, Path: path, Content: content}}); err != nil {
			t.Fatal(err)
		}
	}
	add("one", "tools/one.json", "first", 1)
	add("two", "tools/two.json", "second", 1)
	add("one", "tools/one.json", "third", 2)
	docs, err := Documents(r, streamID, false, "tools/")
	if err != nil || len(docs) != 3 || docs[0].Content != "first" || docs[1].Content != "second" || docs[2].Content != "third" {
		t.Fatalf("documents %v: %v", docs, err)
	}
	revisions, err := DocumentRevisions(r, streamID, "tools/one.json")
	if err != nil || len(revisions) != 2 {
		t.Fatalf("revisions %v: %v", revisions, err)
	}
	docs[2].Content = "caller mutation"
	latest, found, err := LatestDocument(r, streamID, "tools/one.json")
	if err != nil || !found || latest.Content != "third" {
		t.Fatalf("latest %v: %v", latest, err)
	}
	add("two", "tools/two.json", "fourth", 2)
	scoped := mustScoped(t, r, streamID)
	scoped.cache.mu.Lock()
	scoped.resetCache()
	scoped.cache.mu.Unlock()
	all, err := Read[Document](r, streamID)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := DocumentsByID(r, streamID, "one", "two")
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 4 || selected[3].Content != "fourth" {
		t.Fatalf("selected %v", selected)
	}
	var filtered []Document
	for _, d := range all {
		if d.ID == "one" || d.ID == "two" {
			filtered = append(filtered, d)
		}
	}
	if !reflect.DeepEqual(selected, filtered) {
		t.Fatalf("index order: %v, records: %v", selected, filtered)
	}
}

func TestAuditBodiesAreLoadedOnlyWhenRequested(t *testing.T) {
	r, _, _ := create(t)
	defer r.Close()
	h := header("document", "tool-audit")
	h.Actor = Actor{Kind: "agent", ID: "mason"}
	h.Cause = "turn-request"
	body := strings.Repeat("body", 10000)
	if err := r.RecordDocuments(t.Context(), []Document{{Header: h, Path: "tools/tool-audit.json", Content: body}}); err != nil {
		t.Fatal(err)
	}
	other := header("document", "workgroup-approval")
	if err := r.RecordDocuments(t.Context(), []Document{{Header: other, Path: "tools/workgroup-approval.json", Content: "decision"}}); err != nil {
		t.Fatal(err)
	}
	docs, err := Documents(r, streamID, false, "tools/")
	if err != nil || len(docs) != 1 || docs[0].Content != "decision" {
		t.Fatalf("documents %v: %v", docs, err)
	}
	scoped := mustScoped(t, r, streamID)
	for _, record := range scoped.cache.records {
		if d, ok := record.(Document); ok && d.ID == h.ID && d.Content != "" {
			t.Fatal("audit body retained in cache")
		}
	}
	audits, err := ToolAudits(r, streamID, []string{h.Cause})
	if err != nil || len(audits) != 1 || audits[0].Content != body {
		t.Fatalf("audit count %d: %v", len(audits), err)
	}
	all, err := Read[Record](r, streamID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range all {
		if d, ok := v.(Document); ok && d.ID == h.ID {
			found = d.Content == body
		}
	}
	if !found {
		t.Fatal("full read lost audit body")
	}
}

func TestScopedConsistentReadsIgnoreUnrelatedCommits(t *testing.T) {
	r, _, _ := create(t)
	defer r.Close()
	second := config.WorkstreamID("w_00000000000000000000000000000002")
	if err := r.CreateWorkstream(t.Context(), second, at, owner); err != nil {
		t.Fatal(err)
	}
	for _, related := range []bool{false, true} {
		reads := 0
		_, err := readview.Consistent(func() (bool, error) {
			reads++
			if reads == 1 {
				h := header("document", "scope-probe")
				h.Workstream = second
				path := "tools/scope-probe.json"
				if related {
					h.Workstream = streamID
				}
				return true, r.RecordDocuments(t.Context(), []Document{{Header: h, Path: path, Content: "{}"}})
			}
			return true, nil
		}, func() uint64 { return r.GenerationFor(streamID) })
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if related {
			want = 2
		}
		if reads != want {
			t.Fatalf("related %v: %d reads, want %d", related, reads, want)
		}
	}
}
