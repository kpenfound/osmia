package trace

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
)

const ownPullRequestOutcomeID = "own-pull-request-outcome"

var ownPullRequestWorkIDs = []string{"final-publication", "final-report", "drift-rebase", "spec", "plan"}

// OwnPullRequestDocuments returns, in commit order, every revision of the
// documents that OwnPullRequestEvidenceKeys and OwnPullRequestClassification
// read. It loads no tool-audit contents.
func OwnPullRequestDocuments(r *Repository, stream config.WorkstreamID) ([]Document, error) {
	target, err := r.questionRead(stream)
	if err != nil {
		return nil, err
	}
	if target.stream != stream {
		return nil, fmt.Errorf("unknown workstream %s", stream)
	}
	return DocumentsByID(r, stream, append([]string{ownPullRequestOutcomeID}, ownPullRequestWorkIDs...)...)
}

// OwnPullRequestEvidenceKeys binds reconciliation provenance to the current PR
// identity and the current publication, review and work records. The returned
// work key scopes the evidence transaction committed with the outcome document.
func OwnPullRequestEvidenceKeys(docs []Document) (identity, work string, err error) {
	latest := map[string]Document{}
	var publication Document
	for _, d := range docs {
		if d.ID != "final-publication" || d.Revision <= publication.Revision {
			continue
		}
		var p struct {
			Status      string `json:"status"`
			PullRequest int    `json:"pull_request"`
		}
		if err := json.Unmarshal([]byte(d.Content), &p); err != nil {
			return "", "", err
		}
		if p.Status == "opened" && p.PullRequest > 0 {
			publication = d
		}
	}
	for _, d := range docs {
		if d.Revision > latest[d.ID].Revision {
			latest[d.ID] = d
		}
	}
	var p struct {
		PullRequest int    `json:"pull_request"`
		Upstream    string `json:"upstream"`
		Fork        string `json:"fork"`
		Branch      string `json:"branch"`
	}
	if publication.Revision > 0 {
		if err := json.Unmarshal([]byte(publication.Content), &p); err != nil {
			return "", "", err
		}
	}
	data, err := json.Marshal(p)
	if err != nil {
		return "", "", err
	}
	digest := sha256.Sum256(data)
	identity = fmt.Sprintf("own-pr-evidence-%x", digest[:12])
	var records []string
	for _, id := range ownPullRequestWorkIDs {
		d := latest[id]
		records = append(records, fmt.Sprintf("%s:%d:%s", id, d.Revision, d.Content))
	}
	data, err = json.Marshal(records)
	if err != nil {
		return "", "", err
	}
	work = fmt.Sprintf("%s-%x", identity, sha256.Sum256(data))
	return identity, work, nil
}

// OwnPullRequestClassification reports the durable classification linked by an
// outcome's provenance. Classified terminal evidence stops host polling even
// when work has changed. Covered evidence proves only its exact work snapshot.
func OwnPullRequestClassification(docs []Document) (finished, classified, covered bool, err error) {
	identity, work, err := OwnPullRequestEvidenceKeys(docs)
	if err != nil {
		return false, false, false, err
	}
	var outcome Document
	for _, d := range docs {
		if d.ID == ownPullRequestOutcomeID && d.Revision > outcome.Revision {
			outcome = d
		}
	}
	if outcome.Revision == 0 {
		return false, false, false, nil
	}
	var o struct {
		PullRequest int    `json:"pull_request"`
		Outcome     string `json:"outcome"`
	}
	if err := json.Unmarshal([]byte(outcome.Content), &o); err != nil {
		return false, false, false, err
	}
	var number, revision int
	for _, d := range docs {
		if d.ID != "final-publication" || d.Revision <= revision {
			continue
		}
		var p struct {
			Status      string `json:"status"`
			PullRequest int    `json:"pull_request"`
		}
		if err := json.Unmarshal([]byte(d.Content), &p); err != nil {
			return false, false, false, err
		}
		if p.Status == "opened" && p.PullRequest > 0 {
			number, revision = p.PullRequest, d.Revision
		}
	}
	finished = number > 0 && number == o.PullRequest && (o.Outcome == "merged" || o.Outcome == "closed")
	if strings.HasPrefix(outcome.Cause, "own-pr-evidence-") && !strings.HasPrefix(outcome.Cause, identity+"-") {
		finished = false
	}
	if finished && !strings.HasPrefix(outcome.Cause, "own-pr-evidence-") {
		for _, d := range docs {
			if d.ID != "final-publication" {
				continue
			}
			var p struct {
				Status      string `json:"status"`
				PullRequest int    `json:"pull_request"`
			}
			if err := json.Unmarshal([]byte(d.Content), &p); err != nil {
				return false, false, false, err
			}
			if p.Status != "opened" || p.PullRequest != o.PullRequest {
				continue
			}
			priorIdentity, _, err := OwnPullRequestEvidenceKeys([]Document{d})
			if err != nil {
				return false, false, false, err
			}
			if priorIdentity != identity {
				finished = false
				break
			}
		}
	}
	classified = finished && strings.HasPrefix(outcome.Cause, identity+"-") && slices.Contains([]string{"covered", "uncovered", "closed"}, outcome.Cause[strings.LastIndex(outcome.Cause, "-")+1:])
	covered = classified && (outcome.Cause == work+"-covered" || outcome.Cause == work+"-closed")
	return finished, classified, covered, nil
}
