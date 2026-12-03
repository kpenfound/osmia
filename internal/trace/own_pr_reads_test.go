package trace

import (
	"testing"

	"github.com/kpenfound/osmia/internal/config"
)

func TestOwnPullRequestDocumentsClassifyWithoutLoadingAudits(t *testing.T) {
	t.Parallel()
	r, _, _ := create(t)
	defer r.Close()
	add := func(id, path, content, cause string, actor Actor, revision int) {
		t.Helper()
		h := header("document", id)
		h.Revision, h.Cause, h.Actor = revision, cause, actor
		if err := r.RecordDocuments(t.Context(), []Document{{Header: h, Path: path, Content: content}}); err != nil {
			t.Fatal(err)
		}
	}
	agent := Actor{Kind: "agent", ID: "mason"}
	add("final-publication", "final/publication.json", `{"status":"opened","pull_request":7}`, "fixture", owner, 1)
	add("final-report", "final/report.json", `{"commit":"one"}`, "fixture", owner, 1)
	add("drift-rebase", "drift/rebase.json", `{"outcome":"rebased"}`, "fixture", owner, 1)
	add("tool-one", "tools/tool-one.json", "audit body", "turn", agent, 1)
	all, err := Read[Document](r, streamID)
	if err != nil {
		t.Fatal(err)
	}
	_, work, err := OwnPullRequestEvidenceKeys(all)
	if err != nil {
		t.Fatal(err)
	}
	add(ownPullRequestOutcomeID, "own-pull-request-outcome.json", `{"pull_request":7,"outcome":"merged"}`, work+"-covered", owner, 1)
	add("tool-two", "tools/tool-two.json", "audit body", "turn", agent, 1)
	if _, err := OwnPullRequestDocuments(r, streamID); err != nil {
		t.Fatal(err)
	}
	check := func(wantCovered bool) {
		t.Helper()
		scoped := mustScoped(t, r, streamID)
		before := scoped.decoded.Load()
		docs, err := OwnPullRequestDocuments(r, streamID)
		if err != nil {
			t.Fatal(err)
		}
		if n := scoped.decoded.Load() - before; n != 0 {
			t.Fatalf("decoded %d records", n)
		}
		finished, classified, covered, err := OwnPullRequestClassification(docs)
		if err != nil || !finished || !classified || covered != wantCovered {
			t.Fatalf("finished=%v classified=%v covered=%v err=%v", finished, classified, covered, err)
		}
	}
	check(true)
	add("final-report", "final/report.json", `{"commit":"two"}`, "fixture", owner, 2)
	if _, err := Documents(r, streamID, false); err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err := OwnPullRequestDocuments(r, config.WorkstreamID("w_00000000000000000000000000000009")); err == nil {
		t.Fatal("unknown workstream accepted")
	}
}
