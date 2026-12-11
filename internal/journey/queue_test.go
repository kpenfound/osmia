package journey

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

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
}

func TestProposalsJoinTheBackOfOneQueueThatTheOwnerOrders(t *testing.T) {
	f := newFactory(t, nil)
	gadgets := f.gadgets()
	refusals := []struct {
		proposal flow.Proposal
		reason   string
	}{
		{flow.Proposal{Title: "Blank", Brief: " \n ", Projects: []string{f.project}}, "needs a brief"},
		{flow.Proposal{Title: " ", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Two\nlines", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: strings.Repeat("é", 201), Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: " " + strings.Repeat("é", 200), Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Trailing line\n", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Two\u2028lines", Brief: "# Brief", Projects: []string{f.project}}, "title"},
		{flow.Proposal{Title: "Nowhere", Brief: "# Brief"}, "at least one project"},
		{flow.Proposal{Title: "Unknown", Brief: "# Brief", Projects: []string{f.project, "p_unknown"}}, `p_unknown\" is not a registered project`},
		{flow.Proposal{Title: "Twice", Brief: "# Brief", Projects: []string{f.project, gadgets, f.project}}, "listed twice"},
		{flow.Proposal{Title: "Odd kind", Brief: "# Brief", Projects: []string{f.project}, Kind: "odd"}, `odd\" is not registered`},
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
	a := f.propose(flow.Proposal{Title: "Resumable uploads", Brief: "# Resumable uploads\n\nResume from the last chunk.", Projects: []string{gadgets, f.project}, Kind: "feature"})
	b := f.propose(flow.Proposal{Title: longest, Brief: "# Long", Projects: []string{f.project}})
	c := f.propose(flow.Proposal{Title: "C", Brief: "# C", Projects: []string{f.project}})
	d := f.propose(flow.Proposal{Title: "D", Brief: "# D", Projects: []string{f.project}})
	queue := f.queue()
	if got := order(queue); !slices.Equal(got, []string{a, b, c, d}) {
		t.Fatalf("the queue is %v, want each proposal behind the last", got)
	}
	if first := queue[0]; first.Status != "proposed" || first.Title != "Resumable uploads" || !slices.Equal(first.Projects, []string{gadgets, f.project}) || first.Kind != "feature" || !first.Plan {
		t.Fatalf("the first proposal reads %+v", first)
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
	climb := f.propose(flow.Proposal{Title: "Climb two projects", Brief: "# Climb", Projects: []string{f.project, gadgets}, Kind: "hill-climb"})
	if refused := string(f.request(http.MethodPost, "/queue/"+climb+"/ready", nil, http.StatusConflict)); !strings.Contains(refused, "exactly one project") {
		t.Fatalf("marking ready a design no hand-in accepts: %s", refused)
	}
	if refused := string(f.request(http.MethodPost, "/transition", server.TransitionRequest{Subject: climb, To: "ready"}, http.StatusConflict)); !strings.Contains(refused, "exactly one project") {
		t.Fatalf("moving to ready a design no hand-in accepts: %s", refused)
	}
	f.request(http.MethodPost, "/transition", server.TransitionRequest{Subject: climb, To: "gone"}, http.StatusOK)

	moves := []struct {
		item     string
		position int
		want     []string
	}{
		{d, 1, []string{d, a, b, c}},
		{d, 4, []string{a, b, c, d}},
		{a, 3, []string{b, c, a, d}},
		{d, 2, []string{b, d, c, a}},
		{d, 4, []string{b, c, a, d}},
	}
	for _, move := range moves {
		var moved server.Queue
		if err := json.Unmarshal(f.request(http.MethodPost, "/queue/"+move.item+"/move", server.MoveRequest{Position: move.position}, http.StatusOK), &moved); err != nil {
			t.Fatal(err)
		}
		if got := order(moved.Items); !slices.Equal(got, move.want) || moved.AsOf.IsZero() {
			t.Fatalf("moving %s to %d answered %v, want %v", move.item, move.position, got, move.want)
		}
		if got := order(f.queue()); !slices.Equal(got, move.want) {
			t.Fatalf("after moving %s to %d the board's queue is %v, want %v", move.item, move.position, got, move.want)
		}
	}
	for _, position := range []int{0, 5} {
		f.request(http.MethodPost, "/queue/"+a+"/move", server.MoveRequest{Position: position}, http.StatusConflict)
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
	var listed server.Queue
	if err := json.Unmarshal(f.request(http.MethodGet, "/queue", nil, http.StatusOK), &listed); err != nil {
		t.Fatal(err)
	}
	if got := order(listed.Items); !slices.Equal(got, []string{b, c, a, d, e}) || listed.AsOf.IsZero() {
		t.Fatalf("the queue reads %v as of %v", got, listed.AsOf)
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
	no := false
	proposed := f.propose(flow.Proposal{Title: "Resumable uploads", Brief: brief, Projects: []string{f.project, gadgets}, Kind: "feature", Plan: &no})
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
	if !ok || s.Kind != "design" || s.State != "open" || s.Name != "Resumable uploads" || s.Project != f.project || !slices.Equal(data.Projects, []string{f.project, gadgets}) || data.Kind != "feature" || data.Plan {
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
