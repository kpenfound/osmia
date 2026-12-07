package intake

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

// WorkDiscovery is a revision of discoveries/<id>.json: work found that the
// plan did not cover, and its disposition. OwnerRuling is the inbox number of
// the owner's ruling a disposition carries out, with DecidedBy owner.
type WorkDiscovery struct {
	ID            string `json:"id"`
	Description   string `json:"description"`
	Criterion     string `json:"criterion"`
	Disposition   string `json:"disposition"`
	Unit          string `json:"unit,omitempty"`
	Reason        string `json:"reason,omitempty"`
	DecidedBy     string `json:"decided_by,omitempty"`
	Judgment      string `json:"judgment,omitempty"`
	HandedToOwner string `json:"handed_to_owner,omitempty"`
	OwnerRuling   int    `json:"owner_ruling,omitempty"`
}

// ReopenDiscoveries returns the documents and transactions that make every
// discovery assigned to one of the removed units open again, for the manager to
// assign elsewhere or decline. by names what removed the units.
func ReopenDiscoveries(repo *trace.Repository, stream config.WorkstreamID, removed []string, by string, actor trace.Actor, cause string, at time.Time) ([]trace.Document, []trace.Transaction, error) {
	if len(removed) == 0 {
		return nil, nil, nil
	}
	recorded, err := trace.Documents(repo, stream, false, "discoveries/")
	if err != nil {
		return nil, nil, err
	}
	latest := map[string]trace.Document{}
	for _, d := range recorded {
		if d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var docs []trace.Document
	var txs []trace.Transaction
	for _, id := range slices.Sorted(maps.Keys(latest)) {
		d := latest[id]
		var x WorkDiscovery
		if err := json.Unmarshal([]byte(d.Content), &x); err != nil {
			return nil, nil, fmt.Errorf("%s revision %d: %w", d.Path, d.Revision, err)
		}
		if x.Disposition != "assigned" || !slices.Contains(removed, x.Unit) {
			continue
		}
		unit := x.Unit
		x.Disposition, x.Unit, x.DecidedBy, x.Judgment = "open", "", "", ""
		x.Reason = fmt.Sprintf("%s removed unit %s, which it was assigned to, before the unit started", by, unit)
		content, err := json.MarshalIndent(x, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: d.ID, Revision: d.Revision + 1, Project: repo.Project(), Workstream: stream, At: at, Actor: actor, Cause: cause}
		docs = append(docs, trace.Document{Header: h, Path: d.Path, Content: string(content) + "\n"})
		h.Schema, h.ID, h.Revision = "osmia.trace.transition", fmt.Sprintf("%s-%d", d.ID, d.Revision+1), 1
		txs = append(txs, trace.Transaction{ExpectedVersion: uint64(d.Revision), Transition: trace.Transition{Header: h, Subject: d.ID, From: "assigned", To: "open", Reason: x.Description + "; " + x.Reason},
			Events: []trace.Event{trace.Notice(h.ID, "discovery", "Discovery "+x.ID+" is open again: "+x.Reason+". "+x.Description+". Assign it to another unit, decline it or retain it as a suggestion.")}})
	}
	return docs, txs, nil
}
