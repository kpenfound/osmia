package journey

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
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

func TestAReadyDesignThatCannotStartHoldsTheQueueUntilTheOwnerMovesIt(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Capacity.MinActiveWorkgroups = 1 })
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)

	blank := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.request(http.MethodPut, "/documents/"+blank+"/brief.md", server.DocumentRequest{Content: " \n", Revision: 0}, http.StatusOK)
	f.post("/design/"+blank+"/queue", map[string]any{"revision": 1, "plan": true}, http.StatusOK)
	behind := f.proposeReady("Resumable uploads", true)

	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.queueStays("the first ready design cannot start", []string{blank, behind})
	if got := workgroups(f.board()); len(got) != 0 {
		t.Fatalf("the factory started %v behind a ready design that cannot start", got)
	}
	if refused := string(f.request(http.MethodPost, "/queue/"+blank+"/start", map[string]int{"revision": 1}, http.StatusConflict)); !strings.Contains(refused, "brief") {
		t.Fatalf("starting the blank design answered %s", refused)
	}

	f.post("/queue/"+blank+"/move", server.MoveRequest{Position: 2}, http.StatusOK)
	board := f.eventually("the design moved to the front started", func(b server.Board) bool { return slices.Equal(order(b.Queue), []string{blank}) })
	if got := workgroups(board); !slices.Equal(got, []string{"Resumable uploads"}) {
		t.Fatalf("the workgroups are %v", got)
	}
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
