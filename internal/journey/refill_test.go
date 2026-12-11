package journey

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) proposeReady(title string, plan bool) string {
	f.t.Helper()
	id := f.propose(flow.Proposal{Title: title, Brief: "# " + title + "\n\nUploads should survive a dropped connection.", Projects: []string{f.project}, Plan: &plan})
	f.post("/queue/"+id+"/ready", nil, http.StatusOK)
	return id
}

func workgroups(b server.Board) []string {
	var names []string
	for _, s := range b.Subjects {
		if s.Kind == "workgroup" {
			names = append(names, s.Name)
		}
	}
	slices.Sort(names)
	return names
}

func (f *factory) queueStays(why string, want []string) {
	f.t.Helper()
	time.Sleep(300 * time.Millisecond)
	if got := order(f.queue()); !slices.Equal(got, want) {
		f.t.Fatalf("%s, but the queue is %v, want %v", why, got, want)
	}
}

func TestTheServiceStartsReadyDesignsFromTheFrontOfTheQueueUntilTheMinimumIsActive(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Capacity.MinActiveWorkgroups = 2 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)

	_, first, second := f.sibling("two-projects")
	proposal := f.propose(flow.Proposal{Title: "Faster thumbnails", Brief: "# Faster thumbnails", Projects: []string{f.project}})
	retries, dedupe, progress := f.proposeReady("Upload retries", true), f.proposeReady("Chunk dedupe", true), f.proposeReady("Upload progress", true)
	f.queueStays("one workgroup is active and two are wanted while the factory is paused", []string{proposal, retries, dedupe, progress})

	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	board := f.eventually("the first ready design started after the factory resumed", func(b server.Board) bool { return len(b.Queue) == 3 })
	if got := order(board.Queue); !slices.Equal(got, []string{proposal, dedupe, progress}) || board.Queue[0].Status != "proposed" {
		t.Fatalf("after the factory resumed the queue is %+v, want the proposal in front of the two ready designs left", board.Queue)
	}
	if got := workgroups(board); !slices.Equal(got, []string{"Resumable uploads", "Upload retries"}) {
		t.Fatalf("the workgroups are %v, want the two-project hand-in and the first ready design", got)
	}

	f.eventually("both workgroups waiting on the owner to ratify them", func(server.Board) bool {
		return len(slices.DeleteFunc(f.inbox(), func(d store.Decision) bool { return d.Kind != "ratify" })) == 2
	})
	f.queueStays("two workgroups, one of them with two members, wait on the owner", []string{proposal, dedupe, progress})

	f.post("/transition", server.TransitionRequest{Subject: first, To: "gone"}, http.StatusOK)
	f.queueStays("one member of the two-project workgroup is still unfinished", []string{proposal, dedupe, progress})
	f.post("/transition", server.TransitionRequest{Subject: second, To: "gone"}, http.StatusOK)
	board = f.eventually("the next ready design started when the two-project workgroup was abandoned", func(b server.Board) bool { return len(b.Queue) == 2 })
	if got := order(board.Queue); !slices.Equal(got, []string{proposal, progress}) {
		t.Fatalf("after the workgroup was abandoned the queue is %v", got)
	}
	f.queueStays("two workgroups are active again", []string{proposal, progress})
}

func TestADeliveredWorkgroupStopsCountingAndTheNextReadyDesignTakesItsPlace(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.Capacity.MinActiveWorkgroups = 1
		c.Budget.DirectHours = 1e-9
	})
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The upload resumes.", "title": "Resume uploads", "body": "Uploads resume."})
		return "Approved.", nil
	})

	no := false
	proposal := f.propose(flow.Proposal{Title: "Faster thumbnails", Brief: "# Faster thumbnails", Projects: []string{f.project}, Plan: &no})
	f.proposeReady("Resumable uploads", false)
	f.eventually("the ready design behind the proposal started", func(b server.Board) bool {
		return slices.Equal(order(b.Queue), []string{proposal}) && slices.Equal(workgroups(b), []string{"Resumable uploads"})
	})
	next := f.proposeReady("Chunk dedupe", false)

	budget := f.card("budget")
	f.queueStays("the active workgroup's member is held by its budget", []string{proposal, next})
	f.answer(budget, "raise", "3h")
	deliver := f.card("deliver")
	f.queueStays("the active workgroup waits on the owner to deliver it", []string{proposal, next})

	f.answer(deliver, "ready", "")
	board := f.eventually("the next ready design started once the work was delivered", func(b server.Board) bool { return len(b.Queue) == 1 })
	if got := order(board.Queue); !slices.Equal(got, []string{proposal}) {
		t.Fatalf("after delivery the queue is %v", got)
	}
	if got := workgroups(board); !slices.Equal(got, []string{"Chunk dedupe", "Resumable uploads"}) {
		t.Fatalf("the workgroups are %v", got)
	}
	delivered, _ := subject(board, "workstream", "Resumable uploads")
	if pr := f.host.pull(1); delivered.State != "delivered" || pr.State != "open" || pr.Merged {
		t.Fatalf("the delivered workstream is %s and its pull request %s, merged %v", delivered.State, pr.State, pr.Merged)
	}
}

func TestWithNoMinimumNothingStartsByItselfAndARestartedServiceCatchesUpToItsMinimum(t *testing.T) {
	f := newFactory(t, nil)
	if f.server.Config.Capacity.MinActiveWorkgroups != 0 {
		t.Fatalf("the default minimum is %d", f.server.Config.Capacity.MinActiveWorkgroups)
	}
	item := f.proposeReady("Resumable uploads", true)
	f.queueStays("no minimum is set", []string{item})
	if got := workgroups(f.board()); len(got) != 0 {
		t.Fatalf("with no minimum the factory started %v", got)
	}

	f.stop()
	f.start(journeyConfig(func(c *config.Config) { c.Capacity.MinActiveWorkgroups = 1 }))
	board := f.eventually("the ready design started after the restart", func(b server.Board) bool { return len(b.Queue) == 0 })
	if got := workgroups(board); !slices.Equal(got, []string{"Resumable uploads"}) {
		t.Fatalf("after the restart the workgroups are %v", got)
	}
	started, _ := subject(board, "design", "Resumable uploads")
	if started.State != "started" || designData(t, started).Workgroup == "" {
		t.Fatalf("the queued design is %s with %+v", started.State, designData(t, started))
	}
}

type held struct {
	*factory
	outside         *outside
	blocked         string
	behind          string
	decision        store.Decision
	registerGadgets func(*store.Tx) error
}

func (f *factory) unregister(project string) func(*store.Tx) error {
	f.t.Helper()
	var lost store.Subject
	if err := f.server.Store.Update(context.Background(), func(tx *store.Tx) (err error) {
		if lost, err = tx.Reader().Subject(project); err != nil {
			return err
		}
		return tx.Forget(project)
	}); err != nil {
		f.t.Fatal(err)
	}
	return func(tx *store.Tx) error {
		_, err := tx.Create(store.Subject{ID: lost.ID, Kind: lost.Kind, Project: lost.Project, Name: lost.Name, State: lost.State}, lost.Data)
		return err
	}
}

func newHeld(t *testing.T) *held {
	t.Helper()
	w := newOutside(t)
	f := newFactory(t, func(c *config.Config) {
		c.Capacity.MinActiveWorkgroups = 1
		c.Budget.StallAfter = 0
		c.Notify.Webhook = w.server.URL + "/notify"
	})
	h := &held{factory: f, outside: w}
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	gadgets := f.post("/projects", server.ProjectRequest{Name: "gadgets", ID: "p_gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", Clone: f.clone, BaseBranch: "main", Checks: provider, CI: provider}}, http.StatusCreated)["id"].(string)
	h.blocked = f.propose(flow.Proposal{Title: "Uploads across widgets and gadgets", Brief: "# Uploads across widgets and gadgets\n\nBoth resume a dropped upload.", Projects: []string{f.project, gadgets}})
	f.post("/queue/"+h.blocked+"/ready", nil, http.StatusOK)
	h.behind = f.proposeReady("Resumable uploads", true)
	h.registerGadgets = f.unregister(gadgets)

	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	h.decision = f.card("queue-blocked")
	return h
}

func (h *held) holds() []store.Decision {
	return slices.DeleteFunc(h.board().Decisions, func(d store.Decision) bool { return d.Kind != "queue-blocked" })
}

func (h *held) voided(why string) {
	h.t.Helper()
	h.eventually("the queue-blocked decision withdrawn", func(b server.Board) bool {
		return !slices.ContainsFunc(b.Decisions, func(d store.Decision) bool { return d.Kind == "queue-blocked" })
	})
	if why == "" {
		return
	}
	if void := string(h.request(http.MethodGet, "/history/"+h.blocked+"?kind=decision-void", nil, http.StatusOK)); !strings.Contains(void, h.decision.ID) || !strings.Contains(void, why) {
		h.t.Fatalf("the decision's withdrawal is not recorded as %q: %s", why, void)
	}
}

func TestARefusedStartHoldsTheQueueAndTheOwnerIsToldOnce(t *testing.T) {
	h := newHeld(t)
	d := h.decision
	if d.Subject != h.blocked || d.Answerer != "owner" || !strings.Contains(d.Question, "Uploads across widgets and gadgets") || !strings.Contains(d.Question, `"p_gadgets" is not a registered project`) {
		t.Fatalf("the decision is %+v", d)
	}
	if len(d.Options) != 1 || d.Options[0].Name != "pause" || d.Options[0].Label != "Pause the factory" {
		t.Fatalf("the decision offers %+v, want only Pause the factory", d.Options)
	}
	h.eventually("the webhook told the owner of the decision", func(server.Board) bool { return h.outside.seen("/notify", "decision", d.ID) })

	h.queueStays("the first ready design cannot start", []string{h.blocked, h.behind})
	if got := workgroups(h.board()); len(got) != 0 {
		t.Fatalf("the factory started %v behind a ready design that cannot start", got)
	}
	if holds := h.holds(); len(holds) != 1 || holds[0].ID != d.ID {
		t.Fatalf("after repeated passes the open queue-blocked decisions are %+v", holds)
	}
	if opened := string(h.request(http.MethodGet, "/history/"+h.blocked+"?kind=decision-open", nil, http.StatusOK)); strings.Count(opened, `"decision-open"`) != 1 {
		t.Fatalf("refill opened more than one decision on the design: %s", opened)
	}

	h.answer(d, "pause", "")
	board := h.eventually("the factory paused", func(b server.Board) bool { return b.Paused })
	if got := order(board.Queue); !slices.Equal(got, []string{h.blocked, h.behind}) || board.Queue[0].Status != "ready" || board.Queue[0].Title != "Uploads across widgets and gadgets" {
		t.Fatalf("after the pause the queue is %+v", board.Queue)
	}
	if holds := h.holds(); len(holds) != 0 {
		t.Fatalf("the answered decision is still open: %+v", holds)
	}

	h.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	again := h.card("queue-blocked")
	if again.ID == d.ID || again.Subject != h.blocked {
		t.Fatalf("after the resume the decision is %+v", again)
	}
	h.decision = again

	h.request(http.MethodPut, "/pause", nil, http.StatusOK)
	if err := h.server.Store.Update(context.Background(), h.registerGadgets); err != nil {
		t.Fatal(err)
	}
	h.voided("the design can start now")
	h.queueStays("the factory is paused", []string{h.blocked, h.behind})

	h.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	board = h.eventually("the design that can start again started", func(b server.Board) bool { return slices.Equal(order(b.Queue), []string{h.behind}) })
	if got := workgroups(board); !slices.Equal(got, []string{"Uploads across widgets and gadgets"}) {
		t.Fatalf("the workgroups are %v", got)
	}
}

func TestTheQueueBlockedDecisionIsWithdrawnWhenItsDesignStartsLeavesOrCanStart(t *testing.T) {
	t.Run("started by hand", func(t *testing.T) {
		h := newHeld(t)
		if err := h.server.Store.Update(context.Background(), func(tx *store.Tx) error {
			if err := h.registerGadgets(tx); err != nil {
				return err
			}
			_, err := h.server.Flow.StartQueued(tx, h.blocked, 1, core.OwnerActor)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		h.voided("the design moved to started")
		h.queueStays("one workgroup is active", []string{h.behind})
	})

	t.Run("redesigned", func(t *testing.T) {
		h := newHeld(t)
		session := h.post("/queue/"+h.blocked+"/redesign", nil, http.StatusCreated)["id"].(string)
		h.voided("")
		board := h.eventually("the ready design behind it started", func(b server.Board) bool { return len(b.Queue) == 0 })
		if got := workgroups(board); !slices.Equal(got, []string{"Resumable uploads"}) {
			t.Fatalf("the workgroups are %v", got)
		}
		if s, _ := byID(board, session); s.State != "open" {
			t.Fatalf("the redesigned session is %+v", s)
		}
	})

	t.Run("registered again below the minimum", func(t *testing.T) {
		h := newHeld(t)
		h.post("/projects", server.ProjectRequest{Name: "gadgets", ID: "p_gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", Clone: h.clone, BaseBranch: "main", Checks: provider, CI: provider}}, http.StatusCreated)
		board := h.eventually("refill started the design", func(b server.Board) bool { return slices.Equal(order(b.Queue), []string{h.behind}) })
		h.voided("")
		if s, _ := byID(board, h.blocked); s.State != "started" {
			t.Fatalf("the design is %s", s.State)
		}
	})

	t.Run("a new reason while paused", func(t *testing.T) {
		h := newHeld(t)
		h.request(http.MethodPut, "/pause", nil, http.StatusOK)
		registerWidgets := h.unregister(h.project)
		board := h.eventually("the decision gives the new reason", func(b server.Board) bool {
			return slices.ContainsFunc(b.Decisions, func(d store.Decision) bool {
				return d.Kind == "queue-blocked" && strings.Contains(d.Question, fmt.Sprintf("%q is not a registered project", h.project))
			})
		})
		holds := slices.DeleteFunc(board.Decisions, func(d store.Decision) bool { return d.Kind != "queue-blocked" })
		if len(holds) != 1 || holds[0].ID == h.decision.ID || holds[0].Subject != h.blocked || holds[0].Answerer != "owner" {
			t.Fatalf("the open queue-blocked decisions are %+v", holds)
		}
		if void := string(h.request(http.MethodGet, "/history/"+h.blocked+"?kind=decision-void", nil, http.StatusOK)); !strings.Contains(void, h.decision.ID) || !strings.Contains(void, "the reason the design cannot start changed") {
			t.Fatalf("the replaced decision's withdrawal is not recorded: %s", void)
		}
		h.eventually("the webhook told the owner of the new decision", func(server.Board) bool { return h.outside.seen("/notify", "decision", holds[0].ID) })

		h.decision = holds[0]
		if err := h.server.Store.Update(context.Background(), func(tx *store.Tx) error {
			if err := registerWidgets(tx); err != nil {
				return err
			}
			return h.registerGadgets(tx)
		}); err != nil {
			t.Fatal(err)
		}
		h.voided("the design can start now")
		h.queueStays("the factory is paused", []string{h.blocked, h.behind})
	})

	t.Run("registered again at the minimum", func(t *testing.T) {
		h := newHeld(t)
		h.post("/queue/"+h.behind+"/start", map[string]int{"revision": 1}, http.StatusAccepted)
		h.post("/projects", server.ProjectRequest{Name: "gadgets", ID: "p_gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", Clone: h.clone, BaseBranch: "main", Checks: provider, CI: provider}}, http.StatusCreated)
		h.voided("the design can start now")
		h.queueStays("one workgroup is active and one is wanted", []string{h.blocked})
		if q := h.queue(); q[0].Status != "ready" {
			t.Fatalf("the design is %+v", q[0])
		}
	})
}

func TestAPauseStopsRefillBetweenStarts(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Capacity.MinActiveWorkgroups = 30 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	var items []string
	for i := range 20 {
		items = append(items, f.proposeReady(fmt.Sprintf("Design %d", i), true))
	}
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	left := order(f.queue())
	f.queueStays("the factory is paused", left)
	if !slices.Equal(left, items[len(items)-len(left):]) {
		t.Fatalf("after the pause the queue is %v, want the back of %v", left, items)
	}
}

func TestRefillGivesASessionsWorkgroupTheTranscriptKeptWhenItWasQueued(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Capacity.MinActiveWorkgroups = 1 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "draft_brief", map[string]any{"title": "Uploads survive a dropped connection", "brief": "# Uploads survive a dropped connection\n\nResume from the last acknowledged chunk.", "projects": []string{"widgets"}})
		return "I drafted a brief: resume from the last acknowledged chunk.", nil
	})
	talk := func() string {
		session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
		f.post("/design/"+session+"/message", map[string]string{"text": "Uploads keep failing on trains."}, http.StatusAccepted)
		f.eventually("the designer's reply", func(server.Board) bool {
			return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I drafted a brief")
		})
		return session
	}
	transcript := func(session string) string {
		s, _ := byID(f.board(), session)
		var doc store.Document
		if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+designData(t, s).Workgroup+"/design-transcript.md", nil, http.StatusOK), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Content
	}

	queued := talk()
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	f.post("/design/"+queued+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusOK)
	for _, revision := range []int{0, 1} {
		f.request(http.MethodPut, "/documents/"+queued+"/design-transcript.md", server.DocumentRequest{Content: "Owner: Build something else.", Revision: revision}, http.StatusConflict)
	}
	if err := os.RemoveAll(filepath.Join(f.root, "blobs", queued)); err != nil {
		t.Fatal(err)
	}
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.eventually("refill started the queued session", func(b server.Board) bool {
		s, _ := byID(b, queued)
		return len(b.Queue) == 0 && s.State == "started"
	})
	kept := transcript(queued)

	immediate := talk()
	f.post("/design/"+immediate+"/start", map[string]any{"revision": 1, "plan": true}, http.StatusAccepted)
	if started := transcript(immediate); kept != started || !strings.Contains(kept, "Owner: Uploads keep failing on trains.") || !strings.Contains(kept, "Designer: I drafted a brief") {
		t.Fatalf("refill gave the workgroup the transcript:\n%s\nand an immediate start gave:\n%s", kept, started)
	}

	proposed := f.proposeReady("Faster thumbnails", true)
	f.request(http.MethodPut, "/documents/"+proposed+"/design-transcript.md", server.DocumentRequest{Content: "Owner: Build something else."}, http.StatusConflict)
	group := f.post("/queue/"+proposed+"/start", map[string]int{"revision": 1}, http.StatusAccepted)["workgroup"].(string)
	f.request(http.MethodGet, "/documents/"+group+"/design-transcript.md", nil, http.StatusNotFound)
}
