package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/trace"
)

const discoveryDecision = "assign necessary discovered work"

func openDiscovery(source trace.Transition) bool {
	return strings.HasPrefix(source.Subject, "discovery-") && source.To == "open"
}

func discoveryOccurrence(repo *trace.Repository, stream config.WorkstreamID, transitions []trace.Transition, source trace.Transition) (string, error) {
	var revisions map[int]workDiscovery
	content := func(revision int) (workDiscovery, error) {
		if revisions == nil {
			docs, err := trace.DocumentRevisions(repo, stream, "discoveries/"+source.Subject+".json")
			if err != nil {
				return workDiscovery{}, err
			}
			revisions = map[int]workDiscovery{}
			for _, d := range docs {
				var x workDiscovery
				if err := json.Unmarshal([]byte(d.Content), &x); err != nil {
					return workDiscovery{}, err
				}
				revisions[d.Revision] = x
			}
		}
		x, ok := revisions[revision]
		if !ok {
			return workDiscovery{}, fmt.Errorf("discovery %s revision %d is unavailable", source.Subject, revision)
		}
		return x, nil
	}
	opened, sourced, version := "", "", 0
	for _, tr := range transitions {
		if tr.Subject != source.Subject {
			continue
		}
		version++
		switch {
		case tr.To != "open":
			opened = ""
		case tr.From != "open" || opened == "":
			opened = tr.ID
		default:
			before, err := content(version - 1)
			if err != nil {
				return "", err
			}
			after, err := content(version)
			if err != nil {
				return "", err
			}
			if before.Description != after.Description || before.Criterion != after.Criterion {
				opened = tr.ID
			}
		}
		if tr.ID == source.ID {
			sourced = opened
		}
	}
	if sourced != opened {
		return "", nil
	}
	return opened, nil
}
