package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
)

func TestAProposalLeavesItsKindAndPlanOutOrGivesThemAndNamesItsProjects(t *testing.T) {
	url := freshService(t, server.Options{})
	project := register(t, url, "widgets")
	document, _ := get(t, url+server.Prefix+"/openapi.json", http.StatusOK)
	schema := requestSchema(t, document, "/v1/queue", "post")

	refusals := []struct {
		body   string
		status int
		reason string
	}{
		{`{"title":"Null kind","brief":"# Brief","projects":["` + project + `"],"kind":null}`, http.StatusBadRequest, "kind is a kind's name, not null; leave it out"},
		{`{"title":"Null plan","brief":"# Brief","projects":["` + project + `"],"plan":null}`, http.StatusBadRequest, "plan is true or false, not null; leave it out"},
		{`{"title":"Null projects","brief":"# Brief","projects":null}`, http.StatusConflict, "at least one project"},
		{`{"title":"Missing projects","brief":"# Brief"}`, http.StatusConflict, "at least one project"},
		{`{"title":"No projects","brief":"# Brief","projects":[]}`, http.StatusConflict, "at least one project"},
	}
	for _, refusal := range refusals {
		if reply := string(post(t, url+server.Prefix+"/queue", refusal.body, refusal.status)); !strings.Contains(reply, refusal.reason) {
			t.Errorf("the proposal %s was answered %s, want a reason containing %q", refusal.body, reply, refusal.reason)
		}
		if schema.Validate(decode(t, []byte(refusal.body))) == nil {
			t.Errorf("the document's proposal schema accepts %s, which the service refuses", refusal.body)
		}
	}
	if queue := queueOf(t, url); len(queue) != 0 {
		t.Fatalf("refused proposals left %+v in the queue", queue)
	}

	accepted := []struct {
		body string
		kind string
		plan bool
	}{
		{`{"title":"Left out","brief":"# Left out","projects":["` + project + `"]}`, "", true},
		{`{"title":"Unplanned","brief":"# Unplanned","projects":["` + project + `"],"plan":false}`, "", false},
		{`{"title":"Given","brief":"# Given","projects":["` + project + `"],"kind":"feature","plan":true}`, "feature", true},
	}
	for _, a := range accepted {
		if err := schema.Validate(decode(t, []byte(a.body))); err != nil {
			t.Errorf("the document's proposal schema refuses %s, which the service accepts: %v", a.body, err)
		}
		var item flow.QueueItem
		if err := json.Unmarshal(post(t, url+server.Prefix+"/queue", a.body, http.StatusCreated), &item); err != nil {
			t.Fatal(err)
		}
		if item.Status != "proposed" || item.Kind != a.kind || item.Plan != a.plan || !slices.Equal(item.Projects, []string{project}) {
			t.Errorf("the proposal %s was accepted as %+v, want kind %q and plan %t", a.body, item, a.kind, a.plan)
		}
	}
	if queue := queueOf(t, url); len(queue) != len(accepted) {
		t.Fatalf("the queue holds %+v, want the %d accepted proposals", queue, len(accepted))
	}
}

func TestAMoveNamesAnEndOfTheQueueByLeavingItsNeighbourOut(t *testing.T) {
	url := freshService(t, server.Options{})
	project := register(t, url, "widgets")
	var ids []string
	for _, title := range []string{"A", "B", "C"} {
		var item flow.QueueItem
		if err := json.Unmarshal(post(t, url+server.Prefix+"/queue", `{"title":"`+title+`","brief":"# `+title+`","projects":["`+project+`"]}`, http.StatusCreated), &item); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	a, b, c := ids[0], ids[1], ids[2]
	document, _ := get(t, url+server.Prefix+"/openapi.json", http.StatusOK)
	schema := requestSchema(t, document, "/v1/queue/{id}/move", "post")

	for _, body := range []string{`{"after":""}`, `{"before":""}`, `{"after":"","before":"` + a + `"}`, `{"after":"` + b + `","before":""}`} {
		if reply := string(post(t, url+server.Prefix+"/queue/"+c+"/move", body, http.StatusBadRequest)); !strings.Contains(reply, "not an empty string; leave it out") {
			t.Errorf("the move %s was answered %s", body, reply)
		}
		if schema.Validate(decode(t, []byte(body))) == nil {
			t.Errorf("the document's move schema accepts %s, which the service refuses", body)
		}
		if got := queueIDs(t, url); !slices.Equal(got, []string{a, b, c}) {
			t.Fatalf("after the refused move %s the queue is %v", body, got)
		}
	}
	for _, body := range []string{`{"after":null}`, `{"before":null}`, `null`} {
		if reply := string(post(t, url+server.Prefix+"/queue/"+c+"/move", body, http.StatusBadRequest)); !strings.Contains(reply, "null") {
			t.Errorf("the move %s was answered %s", body, reply)
		}
		if schema.Validate(decode(t, []byte(body))) == nil {
			t.Errorf("the document's move schema accepts %s, which the service refuses", body)
		}
		if got := queueIDs(t, url); !slices.Equal(got, []string{a, b, c}) {
			t.Fatalf("after the refused move %s the queue is %v", body, got)
		}
	}

	moves := []struct {
		item, body string
		want       []string
	}{
		{c, `{"before":"` + a + `"}`, []string{c, a, b}},
		{c, `{"after":"` + b + `"}`, []string{a, b, c}},
		{b, `{"after":"` + a + `","before":"` + c + `"}`, []string{a, b, c}},
	}
	for _, move := range moves {
		if err := schema.Validate(decode(t, []byte(move.body))); err != nil {
			t.Errorf("the document's move schema refuses %s, which the service accepts: %v", move.body, err)
		}
		var moved server.Queue
		if err := json.Unmarshal(post(t, url+server.Prefix+"/queue/"+move.item+"/move", move.body, http.StatusOK), &moved); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, item := range moved.Items {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, move.want) || !slices.Equal(queueIDs(t, url), move.want) {
			t.Fatalf("the move %s answered %v and left the queue %v, want %v", move.body, got, queueIDs(t, url), move.want)
		}
	}
}

func register(t *testing.T, url, name string) string {
	t.Helper()
	var project store.Subject
	body := `{"name":"` + name + `","upstream":"https://example.com/` + name + `.git","clone":"/nowhere/` + name + `","base_branch":"main"}`
	if err := json.Unmarshal(post(t, url+server.Prefix+"/projects", body, http.StatusCreated), &project); err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func post(t *testing.T, url, body string, want int) []byte {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reply, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("POST %s %s = %d, want %d: %s", url, body, resp.StatusCode, want, reply)
	}
	return reply
}

func queueOf(t *testing.T, url string) []flow.QueueItem {
	t.Helper()
	body, _ := get(t, url+server.Prefix+"/board", http.StatusOK)
	var board server.Board
	if err := json.Unmarshal(body, &board); err != nil {
		t.Fatal(err)
	}
	return board.Queue
}

func queueIDs(t *testing.T, url string) []string {
	t.Helper()
	var ids []string
	for _, item := range queueOf(t, url) {
		ids = append(ids, item.ID)
	}
	return ids
}

func requestSchema(t *testing.T, document []byte, path, method string) *jsonschema.Resolved {
	t.Helper()
	var doc struct {
		Paths map[string]map[string]struct {
			RequestBody struct {
				Content map[string]struct{ Schema json.RawMessage }
			} `json:"requestBody"`
		}
		Components struct{ Schemas map[string]json.RawMessage }
	}
	if err := json.Unmarshal(document, &doc); err != nil {
		t.Fatal(err)
	}
	schema := doc.Paths[path][method].RequestBody.Content["application/json"].Schema
	if schema == nil {
		t.Fatalf("the document has no application/json request schema for %s %s", method, path)
	}
	return resolveSchema(t, doc.Components.Schemas, schema)
}
