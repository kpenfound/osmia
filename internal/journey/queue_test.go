package journey

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) queue() []flow.QueueItem {
	f.t.Helper()
	return f.board().Queue
}

func (f *factory) propose(p flow.Proposal) string {
	f.t.Helper()
	return f.post("/queue", p, http.StatusCreated)["id"].(string)
}

func (f *factory) try(method, path string, body any) int {
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Error(err)
		return 0
	}
	req, err := http.NewRequest(method, f.url+server.Prefix+path, bytes.NewReader(data))
	if err != nil {
		f.t.Error(err)
		return 0
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Error(err)
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func order(items []flow.QueueItem) []string {
	var ids []string
	for i, item := range items {
		if item.Position != i+1 {
			return append(ids, "position out of order")
		}
		ids = append(ids, item.ID)
	}
	return ids
}

func (f *factory) move(item, after, before string) []string {
	f.t.Helper()
	var moved server.Queue
	if err := json.Unmarshal(f.request(http.MethodPost, "/queue/"+item+"/move", server.MoveRequest{After: server.Neighbour(after), Before: server.Neighbour(before)}, http.StatusOK), &moved); err != nil {
		f.t.Fatal(err)
	}
	if moved.AsOf.IsZero() {
		f.t.Fatalf("moving %s answered a queue as of no time", item)
	}
	return order(moved.Items)
}

func byID(b server.Board, id string) (store.Subject, bool) {
	at := slices.IndexFunc(b.Subjects, func(s store.Subject) bool { return s.ID == id })
	if at < 0 {
		return store.Subject{}, false
	}
	return b.Subjects[at], true
}

func designData(t *testing.T, s store.Subject) flow.DesignData {
	t.Helper()
	var data flow.DesignData
	if err := s.Decode(&data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestADesignSessionsBriefWaitsInTheQueueAndStartsWithItsTranscript(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "draft_brief", map[string]any{"title": "Uploads survive a dropped connection", "brief": "# Uploads survive a dropped connection\n\nResume from the last acknowledged chunk.", "projects": []string{"widgets"}})
		return "I drafted a brief: resume from the last acknowledged chunk.", nil
	})

	blank := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	if refused := string(f.request(http.MethodPost, "/design/"+blank+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusConflict)); !strings.Contains(refused, "no brief") {
		t.Fatalf("queueing a session without a brief: %s", refused)
	}
	f.request(http.MethodPut, "/documents/"+blank+"/brief.md", server.DocumentRequest{Content: " \n\t", Revision: 0}, http.StatusOK)
	if refused := string(f.request(http.MethodPost, "/design/"+blank+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusConflict)); !strings.Contains(refused, "blank") {
		t.Fatalf("queueing a session whose brief is blank: %s", refused)
	}
	var blankBrief store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+blank+"/brief.md", nil, http.StatusOK), &blankBrief); err != nil {
		t.Fatal(err)
	}
	if s, _ := byID(f.board(), blank); s.State != "open" || designData(t, s).Plan || blankBrief.Revision != 1 || blankBrief.Content != " \n\t" || len(f.queue()) != 0 {
		t.Fatalf("after a refused queueing of a blank brief the session is %s with %+v, its brief %+v, and the queue %+v", s.State, designData(t, s), blankBrief, f.queue())
	}
	front := f.propose(flow.Proposal{Title: "Faster thumbnails", Brief: "# Faster thumbnails", Projects: []string{f.project}})

	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Uploads keep failing on trains."}, http.StatusAccepted)
	f.eventually("the designer's brief", func(b server.Board) bool {
		s, _ := byID(b, session)
		return s.Name == "Uploads survive a dropped connection" && strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I drafted a brief")
	})

	if stale := string(f.request(http.MethodPost, "/design/"+session+"/queue", map[string]any{"revision": 2, "plan": true}, http.StatusConflict)); !strings.Contains(stale, "revision 1, not the revision 2 you saw") {
		t.Fatalf("queueing a brief the owner did not see: %s", stale)
	}
	if unplanned := string(f.request(http.MethodPost, "/design/"+session+"/queue", map[string]int{"revision": 1}, http.StatusBadRequest)); !strings.Contains(unplanned, "plan choice") {
		t.Fatalf("queueing a brief without a plan choice: %s", unplanned)
	}
	if unplanned := string(f.request(http.MethodPost, "/design/"+session+"/queue", map[string]any{"revision": 1, "plan": nil}, http.StatusBadRequest)); !strings.Contains(unplanned, "plan choice") {
		t.Fatalf("queueing a brief with a null plan choice: %s", unplanned)
	}
	if bare := string(f.request(http.MethodPost, "/transition", server.TransitionRequest{Subject: session, To: "ready"}, http.StatusConflict)); !strings.Contains(bare, "not by a bare move") {
		t.Fatalf("moving the session to ready without naming its brief: %s", bare)
	}
	if s, _ := byID(f.board(), session); s.State != "open" || len(f.queue()) != 1 {
		t.Fatalf("after a refused queueing the session is %s and the queue holds %d", s.State, len(f.queue()))
	}

	f.post("/design/"+session+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusOK)
	b := f.board()
	if got := order(b.Queue); !slices.Equal(got, []string{front, session}) {
		t.Fatalf("the queue is %v, want the proposal then the queued session", got)
	}
	queued := b.Queue[1]
	if queued.Status != "ready" || queued.Title != "Uploads survive a dropped connection" || !slices.Equal(queued.Projects, []string{f.project}) || queued.Kind != "" || !queued.Plan {
		t.Fatalf("the queued session reads %+v", queued)
	}
	if s, _ := byID(b, session); s.State == "open" {
		t.Fatal("the queued session is still open")
	}
	if refused := string(f.request(http.MethodPost, "/design/"+session+"/message", map[string]string{"text": "One more thing."}, http.StatusConflict)); !strings.Contains(refused, "not open") {
		t.Fatalf("writing to a queued session: %s", refused)
	}
	for _, item := range []string{session, front} {
		if refused := string(f.request(http.MethodPut, "/documents/"+item+"/brief.md", server.DocumentRequest{Content: "", Revision: 1}, http.StatusConflict)); !strings.Contains(refused, "does not change while it waits") {
			t.Fatalf("replacing a queued brief: %s", refused)
		}
	}
	if bare := string(f.request(http.MethodPost, "/transition", server.TransitionRequest{Subject: session, To: "started"}, http.StatusConflict)); !strings.Contains(bare, "not by a bare move") {
		t.Fatalf("starting the queued item without naming its brief: %s", bare)
	}
	if replanned := string(f.request(http.MethodPost, "/design/"+session+"/start", map[string]any{"revision": 1, "plan": false}, http.StatusConflict)); !strings.Contains(replanned, "start it from the queue") {
		t.Fatalf("starting the queued item as an open session: %s", replanned)
	}

	if refused := string(f.request(http.MethodPost, "/queue/"+front+"/start", map[string]int{"revision": 1}, http.StatusConflict)); !strings.Contains(refused, "marked ready") {
		t.Fatalf("starting a proposal: %s", refused)
	}
	if stale := string(f.request(http.MethodPost, "/queue/"+session+"/start", map[string]int{"revision": 3}, http.StatusConflict)); !strings.Contains(stale, "revision 1, not the revision 3 you saw") {
		t.Fatalf("starting from a brief the owner did not see: %s", stale)
	}
	group := f.post("/queue/"+session+"/start", map[string]int{"revision": 1}, http.StatusAccepted)["workgroup"].(string)

	b = f.board()
	if got := order(b.Queue); !slices.Equal(got, []string{front}) {
		t.Fatalf("after the start the queue is %v", got)
	}
	workgroup, ok := byID(b, group)
	if !ok || workgroup.Name != "Uploads survive a dropped connection" {
		t.Fatalf("the started workgroup %s is %+v", group, workgroup)
	}
	var members []store.Subject
	for _, s := range b.Subjects {
		if s.Kind == "workstream" && s.Workgroup == group {
			members = append(members, s)
		}
	}
	if len(members) != 1 || members[0].Project != f.project {
		t.Fatalf("the workgroup's members are %+v", members)
	}
	transcript := string(f.request(http.MethodGet, "/documents/"+group+"/design-transcript.md", nil, http.StatusOK))
	if !strings.Contains(transcript, "Owner: Uploads keep failing on trains.") || !strings.Contains(transcript, "Designer: I drafted a brief") {
		t.Fatalf("the workgroup's design transcript: %s", transcript)
	}
	f.card("ratify")
	if drafts := f.agents.turnsOf("draft"); len(drafts) == 0 || !strings.Contains(drafts[0].Prompt, "Resume from the last acknowledged chunk.") {
		t.Fatal("the architect did not plan from the queued brief, as its plan choice asked")
	}

	f.request(http.MethodPut, "/documents/"+blank+"/brief.md", server.DocumentRequest{Content: "# Compressed chunks\n\nCompress each chunk before it is sent.", Revision: 1}, http.StatusOK)
	if direct := f.post("/design/"+blank+"/queue", map[string]any{"revision": 2, "plan": false}, http.StatusOK); direct["plan"] != false || direct["status"] != "ready" {
		t.Fatalf("queueing a brief to be built straight from it answered %v", direct)
	}
	built := f.post("/queue/"+blank+"/start", map[string]int{"revision": 2}, http.StatusAccepted)["workgroup"].(string)
	var direct []bool
	for _, s := range f.board().Subjects {
		if s.Kind != "workstream" || s.Workgroup != built {
			continue
		}
		var data flow.WorkstreamData
		if err := s.Decode(&data); err != nil {
			t.Fatal(err)
		}
		direct = append(direct, data.Direct)
	}
	if !slices.Equal(direct, []bool{true}) {
		t.Fatalf("the item queued with no plan started members built straight from the brief: %v", direct)
	}
}

func TestWorkInSeveralProjectsIsQueuedOnlyAsPlannedWork(t *testing.T) {
	f := newFactory(t, nil)
	gadgets := f.gadgets()
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "open_project", map[string]string{"project": "gadgets"})
		call(t, req, "draft_brief", map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nBoth projects store chunks.", "projects": []string{"widgets", "gadgets"}})
		return "Both projects store chunks.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Which projects store chunks?"}, http.StatusAccepted)
	f.eventually("the designer's reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "Both projects store chunks.")
	})

	if refused := string(f.request(http.MethodPost, "/design/"+session+"/queue", map[string]any{"revision": 1, "plan": false}, http.StatusConflict)); !strings.Contains(refused, "work in several projects is always planned") {
		t.Fatalf("queueing work in two projects with no plan: %s", refused)
	}
	b := f.board()
	if s, _ := byID(b, session); s.State != "open" || designData(t, s).Plan || len(b.Queue) != 0 {
		t.Fatalf("after the refusal the session is %s with %+v and the queue holds %+v", s.State, designData(t, s), b.Queue)
	}

	queued := f.post("/design/"+session+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusOK)
	if projects, _ := queued["projects"].([]any); queued["plan"] != true || len(projects) != 2 || projects[0] != f.project || projects[1] != gadgets {
		t.Fatalf("queueing the work as planned answered %v", queued)
	}
}

func TestAKindThatIsAlwaysPlannedIsQueuedAndStartedOnlyAsPlannedWork(t *testing.T) {
	f := newFactory(t, nil)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "draft_brief", map[string]any{"title": "Faster uploads", "brief": "# Faster uploads\n\nLower upload latency.", "kind": "hill-climb"})
		return "A climb on upload latency.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Uploads are slow."}, http.StatusAccepted)
	f.eventually("the designer's reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "A climb on upload latency.")
	})

	if refused := string(f.request(http.MethodPost, "/design/"+session+"/queue", map[string]any{"revision": 1, "plan": false}, http.StatusConflict)); !strings.Contains(refused, "hill-climb work cannot be built straight from this brief, so it is always planned") {
		t.Fatalf("queueing a climb with no plan: %s", refused)
	}
	b := f.board()
	if s, _ := byID(b, session); s.State != "open" || designData(t, s).Plan || len(b.Queue) != 0 {
		t.Fatalf("after the refusal the session is %s with %+v and the queue holds %+v", s.State, designData(t, s), b.Queue)
	}

	if queued := f.post("/design/"+session+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusOK); queued["plan"] != true || queued["kind"] != "hill-climb" {
		t.Fatalf("queueing the climb as planned answered %v", queued)
	}
	group := f.post("/queue/"+session+"/start", map[string]int{"revision": 1}, http.StatusAccepted)["workgroup"].(string)
	var members []store.Subject
	for _, s := range f.board().Subjects {
		if s.Kind == "workstream" && s.Workgroup == group {
			members = append(members, s)
		}
	}
	var data flow.WorkstreamData
	if len(members) != 1 || members[0].Decode(&data) != nil || data.Direct || data.Kind != "hill-climb" || members[0].State != "handed" {
		t.Fatalf("the started climb's members are %+v with %+v, want one planned climb", members, data)
	}
}

func TestProposalsJoinTheBackOfOneQueueThatTheOwnerOrders(t *testing.T) {
	f := newFactory(t, nil)
	gadgets := f.gadgets()
	no := false
	refusals := []struct {
		proposal flow.Proposal
		reason   string
	}{
		{flow.Proposal{Title: "Blank", Brief: " \n ", Projects: []string{f.project}}, "needs a brief"},
		{flow.Proposal{Title: " ", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Two\nlines", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: strings.Repeat("é", 201), Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Two\u2028lines", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Nowhere", Brief: "# Brief"}, "at least one project"},
		{flow.Proposal{Title: "Unknown", Brief: "# Brief", Projects: []string{f.project, "p_unknown"}}, `p_unknown\" is not a registered project`},
		{flow.Proposal{Title: "Twice", Brief: "# Brief", Projects: []string{f.project, gadgets, f.project}}, "listed twice"},
		{flow.Proposal{Title: "Odd kind", Brief: "# Brief", Projects: []string{f.project}, Kind: "odd"}, `odd\" is not registered`},
		{flow.Proposal{Title: "Climb two projects", Brief: "# Climb", Projects: []string{f.project, gadgets}, Kind: "hill-climb"}, "exactly one project"},
		{flow.Proposal{Title: "Unplanned", Brief: "# Brief", Projects: []string{f.project, gadgets}, Plan: &no}, "work in several projects is always planned"},
		{flow.Proposal{Title: "Unplanned climb", Brief: "# Climb", Projects: []string{f.project}, Kind: "hill-climb", Plan: &no}, "hill-climb work cannot be built straight from this brief"},
	}
	for _, refusal := range refusals {
		if reply := string(f.request(http.MethodPost, "/queue", refusal.proposal, http.StatusConflict)); !strings.Contains(reply, refusal.reason) {
			t.Errorf("proposing %+v was answered %s", refusal.proposal, reply)
		}
	}
	if queue := f.queue(); len(queue) != 0 {
		t.Fatalf("refused proposals left %+v in the queue", queue)
	}

	longest := strings.Repeat("é", 200)
	a := f.propose(flow.Proposal{Title: "  Resumable uploads \t", Brief: "# Resumable uploads\n\nResume from the last chunk.", Projects: []string{gadgets, f.project}, Kind: "feature"})
	b := f.propose(flow.Proposal{Title: " " + longest + " ", Brief: "# Long", Projects: []string{f.project}})
	c := f.propose(flow.Proposal{Title: "C", Brief: "# C", Projects: []string{f.project}})
	d := f.propose(flow.Proposal{Title: "D", Brief: "# D", Projects: []string{f.project}})
	queue := f.queue()
	if got := order(queue); !slices.Equal(got, []string{a, b, c, d}) {
		t.Fatalf("the queue is %v, want each proposal behind the last", got)
	}
	if first := queue[0]; first.Status != "proposed" || first.Title != "Resumable uploads" || !slices.Equal(first.Projects, []string{gadgets, f.project}) || first.Kind != "feature" || !first.Plan {
		t.Fatalf("the first proposal reads %+v", first)
	}
	if queue[1].Title != longest {
		t.Fatalf("the second proposal is titled %q", queue[1].Title)
	}
	var brief store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+a+"/brief.md", nil, http.StatusOK), &brief); err != nil {
		t.Fatal(err)
	}
	if brief.Revision != 1 || brief.Content != "# Resumable uploads\n\nResume from the last chunk." {
		t.Fatalf("the proposal's brief is %+v", brief)
	}

	if ready := f.post("/queue/"+b+"/ready", nil, http.StatusOK); ready["status"] != "ready" || ready["position"] != float64(2) {
		t.Fatalf("marking the second proposal ready answered %v", ready)
	}
	if queue := f.queue(); queue[1].Status != "ready" || queue[0].Status != "proposed" || !slices.Equal(order(queue), []string{a, b, c, d}) {
		t.Fatalf("after marking it ready the queue is %+v", queue)
	}
	f.request(http.MethodPost, "/queue/"+b+"/ready", nil, http.StatusConflict)

	moves := []struct {
		item, after, before string
		want                []string
	}{
		{d, "", a, []string{d, a, b, c}},
		{d, c, "", []string{a, b, c, d}},
		{a, c, d, []string{b, c, a, d}},
		{d, b, c, []string{b, d, c, a}},
		{d, a, "", []string{b, c, a, d}},
	}
	for _, move := range moves {
		if got := f.move(move.item, move.after, move.before); !slices.Equal(got, move.want) {
			t.Fatalf("moving %s between %q and %q answered %v, want %v", move.item, move.after, move.before, got, move.want)
		}
		if got := order(f.queue()); !slices.Equal(got, move.want) {
			t.Fatalf("after moving %s between %q and %q the board's queue is %v, want %v", move.item, move.after, move.before, got, move.want)
		}
	}

	f.stop()
	f.start(journeyConfig(nil))
	queue = f.queue()
	if got := order(queue); !slices.Equal(got, []string{b, c, a, d}) || queue[0].Status != "ready" || queue[2].Status != "proposed" {
		t.Fatalf("after a restart the queue is %+v", queue)
	}
	e := f.propose(flow.Proposal{Title: "E", Brief: "# E", Projects: []string{f.project}})
	if got := order(f.queue()); !slices.Equal(got, []string{b, c, a, d, e}) {
		t.Fatalf("a proposal after a restart joined the queue at %v", got)
	}

	f.post("/queue/"+a+"/ready", nil, http.StatusOK)
	group := f.post("/queue/"+a+"/start", map[string]int{"revision": 1}, http.StatusAccepted)["workgroup"].(string)
	board := f.board()
	titled := map[string][]string{}
	for _, s := range board.Subjects {
		if s.ID == group || s.Kind == "workstream" && s.Workgroup == group {
			titled[s.Kind] = append(titled[s.Kind], s.Name)
		}
	}
	if !slices.Equal(titled["workgroup"], []string{"Resumable uploads"}) || !slices.Equal(titled["workstream"], []string{"Resumable uploads", "Resumable uploads"}) {
		t.Fatalf("the started proposal's workgroup and members are titled %v", titled)
	}
	if got := order(board.Queue); !slices.Equal(got, []string{b, c, d, e}) {
		t.Fatalf("after the start the queue is %v", got)
	}
}

func TestAMoveWhosePlaceIsGoneIsRefusedAndChangesNothing(t *testing.T) {
	f := newFactory(t, nil)
	var a, b, c, d, e string
	for i, id := range []*string{&a, &b, &c, &d, &e} {
		*id = f.propose(flow.Proposal{Title: string(rune('A' + i)), Brief: "# Item", Projects: []string{f.project}})
	}
	refused := func(why, item, after, before string) {
		t.Helper()
		want := order(f.queue())
		if reply := string(f.request(http.MethodPost, "/queue/"+item+"/move", server.MoveRequest{After: server.Neighbour(after), Before: server.Neighbour(before)}, http.StatusConflict)); !strings.Contains(reply, "the queue changed") {
			t.Fatalf("%s: the move answered %s", why, reply)
		}
		if got := order(f.queue()); !slices.Equal(got, want) {
			t.Fatalf("%s: the refused move left the queue %v, want %v", why, got, want)
		}
	}

	if got := f.move(d, a, b); !slices.Equal(got, []string{a, d, b, c, e}) {
		t.Fatalf("moving d between a and b answered %v", got)
	}
	refused("another move put d between a and b", e, a, b)

	if got := f.move(d, "", a); !slices.Equal(got, []string{d, a, b, c, e}) {
		t.Fatalf("moving d to the front answered %v", got)
	}
	refused("a and d are next to each other in the other order", e, a, d)
	refused("a is no longer at the front", e, "", a)
	refused("c is no longer at the back once e is set aside", a, c, "")

	f.post("/queue/"+b+"/redesign", nil, http.StatusCreated)
	refused("b left the queue", e, a, b)
	refused("b left the queue, so nothing is behind it", e, b, "")
	refused("an unknown design is named", e, "s_unknown", "")

	if got := f.move(e, "", d); !slices.Equal(got, []string{e, d, a, c}) {
		t.Fatalf("moving e to the front answered %v", got)
	}
	if got := f.move(e, c, ""); !slices.Equal(got, []string{d, a, c, e}) {
		t.Fatalf("moving e to the back answered %v", got)
	}
	if reply := string(f.request(http.MethodPost, "/queue/"+e+"/move", server.MoveRequest{After: server.Neighbour(e)}, http.StatusConflict)); !strings.Contains(reply, "not by the design itself") {
		t.Fatalf("naming the design itself as its neighbour answered %s", reply)
	}
	f.request(http.MethodPost, "/queue/"+e+"/move", map[string]int{"position": 1}, http.StatusBadRequest)
	for _, body := range []string{`null`, `{"after":null}`, `{"after":"` + c + `","before":null}`} {
		if reply := string(f.request(http.MethodPost, "/queue/"+e+"/move", json.RawMessage(body), http.StatusBadRequest)); !strings.Contains(reply, "null") {
			t.Fatalf("the move request %s answered %s", body, reply)
		}
	}

	f.stop()
	f.start(journeyConfig(nil))
	if got := order(f.queue()); !slices.Equal(got, []string{d, a, c, e}) {
		t.Fatalf("after refused moves and a restart the stored queue is %v", got)
	}
}

func TestAMoveAnswersTheOrderItsOwnChangeCommittedWhenTheBoardCannotBeRebuilt(t *testing.T) {
	f := newFactory(t, nil)
	a := f.propose(flow.Proposal{Title: "A", Brief: "# A", Projects: []string{f.project}})
	b := f.propose(flow.Proposal{Title: "B", Brief: "# B", Projects: []string{f.project}})
	c := f.propose(flow.Proposal{Title: "C", Brief: "# C", Projects: []string{f.project}})

	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.root, "factory.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO subjects (id, kind, project, name, state, version, created_at, updated_at) VALUES ('s_unreadable', 'workgroup', ?, 'Unreadable', 'open', 'unreadable', 0, 0)`, f.project); err != nil {
		t.Fatal(err)
	}

	if got := f.move(c, "", a); !slices.Equal(got, []string{c, a, b}) {
		t.Fatalf("moving c to the front answered %v", got)
	}
	if got := f.move(a, b, ""); !slices.Equal(got, []string{c, b, a}) {
		t.Fatalf("moving a to the back answered %v", got)
	}
	if got := order(f.queue()); !slices.Equal(got, []string{a, b, c}) {
		t.Fatalf("the board could not be rebuilt, yet its queue is %v", got)
	}

	if _, err := db.Exec(`DELETE FROM subjects WHERE id = 's_unreadable'`); err != nil {
		t.Fatal(err)
	}
	if got := f.move(b, "", c); !slices.Equal(got, []string{b, c, a}) {
		t.Fatalf("moving b to the front answered %v", got)
	}
	if got := order(f.queue()); !slices.Equal(got, []string{b, c, a}) {
		t.Fatalf("once the board is rebuilt its queue is %v", got)
	}
}

func TestARedesignedDesignOpensAFreshSessionWhoseFirstTurnIsToldWhereItsBriefCameFrom(t *testing.T) {
	f := newFactory(t, nil)
	gadgets := f.gadgets()
	type turn struct {
		prompt string
		views  []string
	}
	seen := make(chan turn, 4)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		var views []string
		for _, project := range []string{"widgets", "gadgets"} {
			if _, err := os.Stat(filepath.Join(req.View, project, "README")); err == nil {
				views = append(views, project)
			}
		}
		seen <- turn{req.Prompt, views}
		return "Noted.", nil
	})
	const brief = "# Resumable uploads\n\n## Decisions\n\n- Resume from the last acknowledged chunk."
	proposed := f.propose(flow.Proposal{Title: "Resumable uploads", Brief: brief, Projects: []string{f.project, gadgets}, Kind: "feature"})
	other := f.propose(flow.Proposal{Title: "Faster thumbnails", Brief: "# Faster thumbnails", Projects: []string{gadgets}})
	f.post("/queue/"+other+"/ready", nil, http.StatusOK)

	redesigned := f.post("/queue/"+proposed+"/redesign", nil, http.StatusCreated)
	session := redesigned["id"].(string)
	if session == proposed {
		t.Fatal("the redesigned session kept the queued item's identifier")
	}
	if refused := string(f.request(http.MethodPost, "/queue/"+proposed+"/redesign", nil, http.StatusConflict)); !strings.Contains(refused, "not in the queue") {
		t.Fatalf("redesigning an item that already left the queue: %s", refused)
	}
	b := f.board()
	if got := order(b.Queue); !slices.Equal(got, []string{other}) {
		t.Fatalf("after the redesign the queue is %v", got)
	}
	s, ok := byID(b, session)
	data := designData(t, s)
	if !ok || s.Kind != "design" || s.State != "open" || s.Name != "Resumable uploads" || s.Project != f.project || !slices.Equal(data.Projects, []string{f.project, gadgets}) || data.Kind != "feature" || !data.Plan {
		t.Fatalf("the redesigned session is %+v with %+v", s, data)
	}
	var doc store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+session+"/brief.md", nil, http.StatusOK), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Revision != 1 || doc.Content != brief {
		t.Fatalf("the redesigned session's brief is %+v", doc)
	}
	var conversation server.Conversation
	if err := json.Unmarshal(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK), &conversation); err != nil {
		t.Fatal(err)
	}
	if len(conversation.Messages) != 0 {
		t.Fatalf("the redesigned session's conversation is %+v", conversation.Messages)
	}
	for _, turn := range b.Turns {
		if turn.Subject == session {
			t.Fatalf("the redesign queued a %s turn", turn.Type)
		}
	}

	ready := f.post("/queue/"+other+"/redesign", nil, http.StatusCreated)
	if b := f.board(); len(b.Queue) != 0 {
		t.Fatalf("after redesigning the ready item the queue is %+v", b.Queue)
	}
	if s, _ := byID(f.board(), ready["id"].(string)); s.State != "open" || s.Name != "Faster thumbnails" || s.Project != gadgets {
		t.Fatalf("the session redesigned from a ready item is %+v", s)
	}
	if ran := f.agents.turnsOf("design"); len(ran) != 0 {
		t.Fatalf("%d designer turns ran before the owner wrote", len(ran))
	}

	f.post("/design/"+session+"/message", map[string]string{"text": "Make the chunk size configurable."}, http.StatusAccepted)
	first := <-seen
	for _, want := range []string{
		"The brief as it stands (revision 1)", "Resume from the last acknowledged chunk.",
		"Brief revision 1 of this session came from the factory queue",
		"The earlier conversation of this session is empty, and that is expected",
		"Take the supplied brief revision 1, and the decisions it records as settled, as the starting point for the change the owner asks for.",
		"`gadgets` (`acme/gadgets`: gadgets) is open at `gadgets/`", "`widgets` (`acme/widgets`: widgets) is open at `widgets/`",
		"Make the chunk size configurable.",
	} {
		if !strings.Contains(first.prompt, want) {
			t.Errorf("the redesigned session's first turn lacks %q:\n%s", want, first.prompt)
		}
	}
	if !slices.Equal(first.views, []string{"widgets", "gadgets"}) {
		t.Errorf("the first turn's view holds %v", first.views)
	}

	f.post("/design/"+session+"/message", map[string]string{"text": "And keep the default."}, http.StatusAccepted)
	if second := <-seen; strings.Contains(second.prompt, "factory queue") || !strings.Contains(second.prompt, "The brief as it stands (revision 1)") {
		t.Errorf("the redesigned session's second turn reads:\n%s", second.prompt)
	}

	plain := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+plain+"/message", map[string]string{"text": "Uploads keep failing."}, http.StatusAccepted)
	if opened := <-seen; strings.Contains(opened.prompt, "factory queue") {
		t.Errorf("a session opened in a project is told its brief came from the queue:\n%s", opened.prompt)
	}

	edited := ready["id"].(string)
	f.request(http.MethodPut, "/documents/"+edited+"/brief.md", server.DocumentRequest{Content: "# Faster thumbnails\n\nThe owner's edit.", Revision: 1}, http.StatusOK)
	f.post("/design/"+edited+"/message", map[string]string{"text": "Cache them too."}, http.StatusAccepted)
	first = <-seen
	if !strings.Contains(first.prompt, "Brief revision 1, from the factory queue\n\n# Faster thumbnails\n") || !strings.Contains(first.prompt, "The brief as it stands (revision 2)\n\n# Faster thumbnails\n\nThe owner's edit.") || !strings.Contains(first.prompt, "Brief revision 1 of this session came from the factory queue") {
		t.Errorf("the first turn of a redesigned session whose brief the owner edited reads:\n%s", first.prompt)
	}
}

func TestCoincidingStartsAndRedesignsOfOneQueuedDesignHaveOneOutcome(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	actions := map[string]func(id string) int{
		"start": func(id string) int {
			return f.try(http.MethodPost, "/queue/"+id+"/start", map[string]int{"revision": 1})
		},
		"redesign": func(id string) int { return f.try(http.MethodPost, "/queue/"+id+"/redesign", nil) },
	}
	won := map[string]int{}
	for round := range 3 {
		for _, pair := range [][2]string{{"start", "start"}, {"start", "redesign"}, {"redesign", "redesign"}} {
			id := f.propose(flow.Proposal{Title: "Item " + pair[0] + " " + pair[1], Brief: "# Item", Projects: []string{f.project}})
			f.post("/queue/"+id+"/ready", nil, http.StatusOK)
			statuses := make([]int, 2)
			var wg sync.WaitGroup
			for i, action := range pair {
				wg.Go(func() { statuses[i] = actions[action](id) })
			}
			wg.Wait()
			winners := 0
			for i, status := range statuses {
				switch status {
				case http.StatusAccepted, http.StatusCreated:
					winners++
					won[pair[i]]++
				case http.StatusConflict:
				default:
					t.Errorf("round %d: %s of %s answered %d", round, pair[i], id, status)
				}
			}
			if winners != 1 {
				t.Errorf("round %d: %s and %s of one item both answered %v", round, pair[0], pair[1], statuses)
			}
		}
	}
	b := f.board()
	if len(b.Queue) != 0 {
		t.Fatalf("items stayed in the queue: %+v", b.Queue)
	}
	groups, sessions := 0, 0
	for _, s := range b.Subjects {
		switch {
		case s.Kind == "workgroup":
			groups++
		case s.Kind == "design" && s.State == "open":
			sessions++
		}
	}
	if groups != won["start"] || sessions != won["redesign"] {
		t.Fatalf("%d starts and %d redesigns took effect, and the factory holds %d workgroups and %d open sessions", won["start"], won["redesign"], groups, sessions)
	}
}

func members(b server.Board, group string) []store.Subject {
	var out []store.Subject
	for _, s := range b.Subjects {
		if s.Kind == "workstream" && s.Workgroup == group {
			out = append(out, s)
		}
	}
	return out
}

func TestAQueuedStartMakesAWorkgroupOfItsOwnThatNoHandInKeyClaims(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	item := f.proposeReady("Queued uploads", true)
	byKey := flow.HandIn{Key: item, Projects: []string{f.project}, Brief: "# Hand-in by key\n\nShow upload progress.", Title: "Hand-in by key", Direct: true}
	handed := f.post("/handin", byKey, http.StatusAccepted)["workgroup"].(string)

	group := f.post("/queue/"+item+"/start", map[string]int{"revision": 1}, http.StatusAccepted)["workgroup"].(string)
	if group == handed {
		t.Fatalf("the queued start took over the workgroup %s that a hand-in keyed by the item's identifier made", handed)
	}
	var retried server.ErrorReply
	if err := json.Unmarshal(f.request(http.MethodPost, "/queue/"+item+"/start", map[string]int{"revision": 1}, http.StatusConflict), &retried); err != nil {
		t.Fatal(err)
	}
	if retried.Error.Code != "refused" || retried.Error.Workgroup != group {
		t.Fatalf("retrying the start answered %+v, want a refusal naming workgroup %s", retried.Error, group)
	}
	if again := f.post("/handin", byKey, http.StatusAccepted)["workgroup"]; again != handed {
		t.Fatalf("the same hand-in again answered workgroup %v, want %s", again, handed)
	}
	byKey.Brief = "Something else."
	if refused := string(f.request(http.MethodPost, "/handin", byKey, http.StatusConflict)); !strings.Contains(refused, "already used for a different hand-in") {
		t.Fatalf("a different hand-in with the same key answered: %s", refused)
	}

	later := f.proposeReady("Later uploads", true)
	started := f.post("/queue/"+later+"/start", map[string]int{"revision": 1}, http.StatusAccepted)["workgroup"].(string)
	claimed := f.post("/handin", flow.HandIn{Key: later, Projects: []string{f.project}, Brief: "# Claim\n\nTry the started design's identifier as a key."}, http.StatusAccepted)["workgroup"].(string)
	if claimed == started {
		t.Fatalf("a hand-in keyed by a started design's identifier answered its workgroup %s", started)
	}

	b := f.board()
	want := map[string]struct {
		title  string
		direct bool
	}{handed: {"Hand-in by key", true}, group: {"Queued uploads", false}, started: {"Later uploads", false}, claimed: {"Claim", false}}
	groups := 0
	for _, s := range b.Subjects {
		if s.Kind == "workgroup" {
			groups++
		}
	}
	if groups != len(want) {
		t.Fatalf("the factory holds %d workgroups, want %d", groups, len(want))
	}
	for id, w := range want {
		s, ok := byID(b, id)
		of := members(b, id)
		if !ok || s.Name != w.title || len(of) != 1 || of[0].Name != w.title {
			t.Fatalf("workgroup %s is %+v with members %+v, want it and its one member titled %q", id, s, of, w.title)
		}
		var data flow.WorkstreamData
		if err := of[0].Decode(&data); err != nil {
			t.Fatal(err)
		}
		if data.Direct != w.direct || data.Kind != "feature" {
			t.Fatalf("the member of %q is %+v, want a feature built directly: %v", w.title, data, w.direct)
		}
	}
}

func TestARedesignDeletesTheQueuedDesignsConversation(t *testing.T) {
	f := newFactory(t, nil)
	f.stop()
	f.sweep = time.Hour
	f.start(journeyConfig(nil))
	const (
		brief = "# Uploads survive a dropped connection\n\nResume from the last acknowledged chunk."
		reply = "I drafted a brief: resume from the last acknowledged chunk."
	)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "draft_brief", map[string]any{"title": "Uploads survive a dropped connection", "brief": brief, "projects": []string{"widgets"}})
		return reply, nil
	})
	item := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+item+"/message", map[string]string{"text": "Uploads keep failing on trains."}, http.StatusAccepted)
	f.eventually("the designer's reply", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+item+"/conversation", nil, http.StatusOK)), reply)
	})
	f.post("/design/"+item+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusOK)

	var history server.History
	if err := json.Unmarshal(f.request(http.MethodGet, "/history/"+item, nil, http.StatusOK), &history); err != nil {
		t.Fatal(err)
	}
	var body string
	for _, e := range history.Events {
		if e.Blob != "" && string(f.request(http.MethodGet, "/blobs/"+e.Blob, nil, http.StatusOK)) == reply {
			body = "/blobs/" + e.Blob
		}
	}
	if body == "" {
		t.Fatalf("no event in the queued item's history refers to the designer's reply: %+v", history.Events)
	}
	if transcript := string(f.request(http.MethodGet, "/documents/"+item+"/design-transcript.md", nil, http.StatusOK)); !strings.Contains(transcript, "Designer: "+reply) {
		t.Fatalf("the queued item's transcript: %s", transcript)
	}

	session := f.post("/queue/"+item+"/redesign", nil, http.StatusCreated)["id"].(string)
	if history := string(f.request(http.MethodGet, "/history/"+item, nil, http.StatusOK)); !strings.Contains(history, `"events":[]`) {
		t.Fatalf("the redesigned item's history: %s", history)
	}
	var conversation server.Conversation
	for _, of := range []string{item, session} {
		if err := json.Unmarshal(f.request(http.MethodGet, "/design/"+of+"/conversation", nil, http.StatusOK), &conversation); err != nil {
			t.Fatal(err)
		}
		if len(conversation.Messages) != 0 {
			t.Fatalf("after the redesign the conversation of %s is %+v", of, conversation.Messages)
		}
	}
	f.request(http.MethodGet, body, nil, http.StatusNotFound)
	f.request(http.MethodGet, "/documents/"+item+"/design-transcript.md", nil, http.StatusNotFound)
	var doc store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+session+"/brief.md", nil, http.StatusOK), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Revision != 1 || doc.Content != brief {
		t.Fatalf("the new session's brief is %+v", doc)
	}
}

func TestARedesignThatCommittedIsReportedWhenTheBoardCannotBeRebuilt(t *testing.T) {
	f := newFactory(t, nil)
	const brief = "# Resumable uploads\n\nResume from the last acknowledged chunk."
	item := f.propose(flow.Proposal{Title: "Resumable uploads", Brief: brief, Projects: []string{f.project}})
	other := f.propose(flow.Proposal{Title: "Faster thumbnails", Brief: "# Faster thumbnails", Projects: []string{f.project}})

	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.root, "factory.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO subjects (id, kind, project, name, state, version, data, created_at, updated_at) VALUES ('s_unreadable', 'design', ?, 'Unreadable', 'ready', 1, '{"position":"front"}', 0, 0)`, f.project); err != nil {
		t.Fatal(err)
	}

	redesigned := f.post("/queue/"+item+"/redesign", nil, http.StatusCreated)
	session, _ := redesigned["id"].(string)
	if session == "" || session == item || redesigned["state"] != "open" || redesigned["name"] != "Resumable uploads" {
		t.Fatalf("the redesign answered %v", redesigned)
	}
	if refused := string(f.request(http.MethodPost, "/queue/"+item+"/redesign", nil, http.StatusConflict)); !strings.Contains(refused, "not in the queue") {
		t.Fatalf("redesigning the item again answered: %s", refused)
	}

	if _, err := db.Exec(`DELETE FROM subjects WHERE id = 's_unreadable'`); err != nil {
		t.Fatal(err)
	}
	third := f.propose(flow.Proposal{Title: "Chunk dedupe", Brief: "# Chunk dedupe", Projects: []string{f.project}})
	b := f.board()
	if got := order(b.Queue); !slices.Equal(got, []string{other, third}) {
		t.Fatalf("once the board is rebuilt the queue is %v", got)
	}
	if s, ok := byID(b, session); !ok || s.State != "open" || s.Name != "Resumable uploads" {
		t.Fatalf("once the board is rebuilt the new session is %+v", s)
	}
	var doc store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+session+"/brief.md", nil, http.StatusOK), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Revision != 1 || doc.Content != brief {
		t.Fatalf("the new session's brief is %+v", doc)
	}
}

func TestARedesignedSessionsFirstTurnWaitsUntilEveryListedProjectCanBeRead(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 1 })
	lost := f.post("/projects", server.ProjectRequest{Name: "lost", ProjectData: flow.ProjectData{Upstream: "acme/lost", Clone: f.clone, BaseBranch: "main"}}, http.StatusCreated)["id"].(string)
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) { return "Noted.", nil })
	item := f.propose(flow.Proposal{Title: "Resumable uploads", Brief: "# Resumable uploads", Projects: []string{f.project, lost}})
	session := f.post("/queue/"+item+"/redesign", nil, http.StatusCreated)["id"].(string)

	f.post("/design/"+session+"/message", map[string]string{"text": "Make the chunk size configurable."}, http.StatusAccepted)
	f.eventually("the first turn stuck", func(b server.Board) bool {
		return slices.ContainsFunc(b.Decisions, func(d store.Decision) bool { return d.Kind == "work-stuck" && d.Subject == session })
	})
	if ran := f.agents.turnsOf("design"); len(ran) != 0 {
		t.Fatalf("the designer ran %d times without the lost project", len(ran))
	}
	if retried := string(f.request(http.MethodGet, "/history/"+session+"?kind=turn-retry", nil, http.StatusOK)); !strings.Contains(retried, "read lost") {
		t.Fatalf("the first turn was not retried for the lost project: %s", retried)
	}
}
