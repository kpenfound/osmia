package fixturekit

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

func ResolutionDocument(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, id, path string, value any, at time.Time, actor trace.Actor) {
	t.Helper()
	data, err := json.Marshal(value)
	Must(t, err)
	docs, err := trace.Read[trace.Document](repo, stream)
	Must(t, err)
	revision := 1
	for _, d := range docs {
		if d.ID == id && d.Revision >= revision {
			revision = d.Revision + 1
		}
	}
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: revision, Project: repo.Project(), Workstream: stream, At: at, Actor: actor, Cause: "fixture"}
	var txs []trace.Transaction
	if id == "own-pull-request-outcome" {
		var outcome struct {
			Outcome string `json:"outcome"`
		}
		Must(t, json.Unmarshal(data, &outcome))
		if outcome.Outcome == "merged" {
			_, work, err := trace.OwnPullRequestEvidenceKeys(docs)
			Must(t, err)
			h.Cause = work + "-covered"
			state, err := repo.Workflow(stream, "own-pr-evidence")
			Must(t, err)
			th := h
			th.Schema, th.ID, th.Revision, th.Cause = "osmia.trace.transition", h.Cause, 1, "fixture"
			if state.Value != h.Cause {
				txs = []trace.Transaction{{ExpectedVersion: state.Version, Transition: trace.Transition{Header: th, Subject: "own-pr-evidence", From: state.Value, To: th.ID, Reason: "Verified merge coverage fixture"}}}
			}
		}
	}
	documents := []trace.Document{{Header: h, Path: path, Content: string(data)}}
	if len(txs) == 0 {
		Must(t, repo.RecordDocuments(context.Background(), documents))
		return
	}
	_, err = repo.RecordDocumentsWith(context.Background(), documents, txs...)
	Must(t, err)
}

// OwnerResolutionDocument records value as the owner's document at its demo
// start, the way ResolutionDocument does for any author.
func OwnerResolutionDocument(t *testing.T, repo *trace.Repository, stream config.WorkstreamID, id, path string, value any) {
	t.Helper()
	ResolutionDocument(t, repo, stream, id, path, value, DemoStart, OwnerActor)
}
