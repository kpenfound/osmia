package journey

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

const suggestedBrief = "# Resumable uploads\n\nResume from the last acknowledged chunk.\n"

func (factory *factory) suggestUploads() string {
	factory.t.Helper()
	var item flow.QueueItem
	err := factory.server.Store.Update(factory.t.Context(), func(tx *store.Tx) (err error) {
		item, err = factory.server.Flow.Propose(tx, flow.Proposal{
			Title: "Resumable uploads", Brief: suggestedBrief, Projects: []string{factory.project},
		})
		if err != nil {
			return err
		}
		return flow.RememberSuggestion(tx, "Upload reliability", item, suggestedBrief)
	})
	if err != nil {
		factory.t.Fatal(err)
	}
	return item.ID
}

func (factory *factory) suggestion(id string, statuses ...string) store.Suggestion {
	factory.t.Helper()
	var proposal store.Suggestion
	err := factory.server.Store.View(factory.t.Context(), func(reader *store.Reader) (err error) {
		proposal, err = flow.ReadSuggestion(reader, factory.project, id)
		return err
	})
	if err != nil {
		factory.t.Fatal(err)
	}
	if proposal.ID != id || proposal.Project != factory.project || proposal.Initiative != "Upload reliability" || proposal.Title != "Resumable uploads" || proposal.Brief != suggestedBrief {
		factory.t.Fatalf("remembered proposal: %+v", proposal)
	}
	var previous time.Time
	var got []string
	for _, change := range proposal.History {
		if !change.At.After(previous) || change.At.After(factory.now()) {
			factory.t.Fatalf("unexpected times: %+v", proposal.History)
		}
		previous = change.At
		got = append(got, change.Status)
	}
	if !slices.Equal(got, statuses) || proposal.History[0].Design != id {
		factory.t.Fatalf("history of %s: %+v, want %v", id, proposal.History, statuses)
	}
	return proposal
}

func TestTheProjectKeepsDiscardedSuggestionsAfterRestart(test *testing.T) {
	factory := newFactory(test, nil)
	other := factory.gadgets()
	ready := factory.suggestUploads()
	factory.post("/queue/"+ready+"/ready", nil, http.StatusOK)
	proposed := factory.suggestUploads()
	redesigned := factory.suggestUploads()
	open := factory.post("/queue/"+redesigned+"/redesign", nil, http.StatusCreated)["id"].(string)
	for _, design := range []string{proposed, ready, open} {
		factory.post("/transition", server.TransitionRequest{Subject: design, To: "gone"}, http.StatusOK)
		if _, exists := byID(factory.board(), design); exists {
			test.Fatalf("discarded design %s still on the board", design)
		}
	}
	want := []store.Suggestion{
		factory.suggestion(ready, "proposed", "ready", "discarded"),
		factory.suggestion(proposed, "proposed", "discarded"),
		factory.suggestion(redesigned, "proposed", "redesigned", "discarded"),
	}
	factory.stop()
	factory.start(journeyConfig(nil))
	err := factory.server.Store.View(test.Context(), func(reader *store.Reader) error {
		got, err := flow.Suggestions(reader, factory.project)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			test.Errorf("suggestions after restart: %+v, want %+v", got, want)
		}
		if leaked, err := flow.Suggestions(reader, other); err != nil || len(leaked) != 0 {
			test.Errorf("another project's suggestions: %+v, %v", leaked, err)
		}
		if _, err := flow.ReadSuggestion(reader, other, ready); !errors.Is(err, store.ErrNotFound) {
			test.Errorf("lookup in another project: %v", err)
		}
		return nil
	})
	if err != nil {
		test.Fatal(err)
	}
}

func TestARedesignedSuggestionFollowsItsWorkstreamThroughDeletion(test *testing.T) {
	for _, outcome := range []string{"merged", "closed"} {
		test.Run(outcome, func(test *testing.T) {
			factory := newFactory(test, nil)
			factory.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
			proposal := factory.suggestUploads()
			session := factory.post("/queue/"+proposal+"/redesign", nil, http.StatusCreated)["id"].(string)
			factory.request(http.MethodPut, "/documents/"+session+"/brief.md", server.DocumentRequest{Content: suggestedBrief + "Keep the chunk size too.", Revision: 1}, http.StatusOK)
			factory.post("/design/"+session+"/queue", map[string]any{"revision": 2, "plan": true}, http.StatusOK)
			group := factory.post("/queue/"+session+"/start", map[string]int{"revision": 2}, http.StatusAccepted)["workgroup"].(string)
			factory.answer(factory.card("ratify"), "ratify", "")
			deliver := factory.card("deliver")
			factory.answer(deliver, "ready", "")
			factory.eventually("pull request marked ready", func(server.Board) bool { return !factory.host.pull(1).Draft })
			endedAfter := factory.now()
			factory.host.mu.Lock()
			factory.host.pulls[1].State = "closed"
			factory.host.pulls[1].Merged = outcome == "merged"
			factory.host.mu.Unlock()
			factory.eventually("design, workgroup and workstream deleted", func(board server.Board) bool {
				return state(board, session) == "" && state(board, group) == "" && state(board, deliver.Subject) == ""
			})
			factory.stop()
			factory.start(journeyConfig(nil))
			history := factory.suggestion(proposal, "proposed", "redesigned", "ready", "started", outcome).History
			if history[1].Design != session || history[3].Workgroup != group || history[4].At.Before(endedAfter) {
				test.Fatalf("expected session %s, workgroup %s and %s after %s, got %+v", session, group, outcome, endedAfter, history)
			}
		})
	}
}

func TestOnlyTheInitiativeProjectsWorkstreamEndsTheSuggestion(test *testing.T) {
	factory := newFactory(test, nil)
	other := factory.gadgets()
	factory.agents.on("design", func(test *testing.T, request turns.Request) (string, error) {
		call(test, request, "open_project", map[string]string{"project": "gadgets"})
		call(test, request, "draft_brief", map[string]any{"title": "Shared uploads", "brief": "Both projects store chunks.", "projects": []string{"widgets", "gadgets"}, "plan": true})
		return "I included gadgets.", nil
	})
	proposal := factory.suggestUploads()
	session := factory.post("/queue/"+proposal+"/redesign", nil, http.StatusCreated)["id"].(string)
	factory.post("/design/"+session+"/message", map[string]string{"text": "Include gadgets."}, http.StatusAccepted)
	factory.eventually("the revised brief", func(server.Board) bool {
		return strings.Contains(string(factory.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I included gadgets.")
	})
	factory.request(http.MethodPut, "/pause", nil, http.StatusOK)
	factory.post("/design/"+session+"/start", map[string]int{"revision": 2}, http.StatusAccepted)
	members := map[string]string{}
	for _, member := range factory.board().Subjects {
		if member.Kind == "workstream" {
			members[member.Project] = member.ID
		}
	}
	factory.post("/transition", server.TransitionRequest{Subject: members[other], To: "gone"}, http.StatusOK)
	factory.suggestion(proposal, "proposed", "redesigned", "started")
	factory.post("/transition", server.TransitionRequest{Subject: members[factory.project], To: "gone"}, http.StatusOK)
	factory.stop()
	factory.start(journeyConfig(nil))
	factory.suggestion(proposal, "proposed", "redesigned", "started", "abandoned")
}
