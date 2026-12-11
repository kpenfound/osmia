package journey

import (
	"errors"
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
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// gadgets registers a second project with a repository of its own and
// returns its id.
func (f *factory) gadgets() string {
	f.t.Helper()
	home := filepath.Dir(f.clone)
	upstream, clone, scratch := filepath.Join(home, "remotes", "acme", "gadgets.git"), filepath.Join(home, "gadgets"), filepath.Join(home, "gadgets-scratch")
	git(f.t, "init", "--quiet", "-b", "main", scratch)
	if err := os.WriteFile(filepath.Join(scratch, "README"), []byte("gadgets\n"), 0600); err != nil {
		f.t.Fatal(err)
	}
	git(f.t, "-C", scratch, "add", "README")
	git(f.t, "-C", scratch, "commit", "--quiet", "-m", "base")
	git(f.t, "clone", "--quiet", "--bare", scratch, upstream)
	git(f.t, "clone", "--quiet", "--origin", "upstream", upstream, clone)
	return f.post("/projects", server.ProjectRequest{Name: "gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", Clone: clone, BaseBranch: "main", Checks: provider, CI: provider}}, http.StatusCreated)["id"].(string)
}

// sibling registers a second project and hands a brief to both, the first
// project first. It returns the workgroup and the two members.
func (f *factory) sibling(key string) (group, first, second string) {
	f.t.Helper()
	handed := f.post("/handin", flow.HandIn{Key: key, Projects: []string{f.project, f.gadgets()}, Brief: "# Resumable uploads\n\nUploads should survive a dropped connection, in widgets and in gadgets."}, http.StatusAccepted)
	members := handed["workstreams"].([]any)
	return handed["workgroup"].(string), members[0].(string), members[1].(string)
}

func state(b server.Board, id string) string {
	for _, s := range b.Subjects {
		if s.ID == id {
			return s.State
		}
	}
	return ""
}

// quiet lets the stuck policy sweep several times and fails if a stalled
// decision is open for anyone or the manager was given a turn.
func (f *factory) quiet(why string) {
	f.t.Helper()
	time.Sleep(500 * time.Millisecond)
	for _, d := range f.board().Decisions {
		if d.Kind == "stalled" {
			f.t.Fatalf("%s, but a stalled decision is open on %s for the %s: %s", why, d.Subject, d.Answerer, d.Question)
		}
	}
	if managed := f.agents.turnsOf("manage"); len(managed) != 0 {
		f.t.Fatalf("%s, but the manager was given %d turns:\n%s", why, len(managed), managed[0].Prompt)
	}
}

func (f *factory) sessions(turnType, workstream string) int {
	return len(slices.DeleteFunc(f.agents.turnsOf(turnType), func(r turns.Request) bool { return r.Turn.Workstream != workstream }))
}

func TestMembersWaitForEachOtherWithoutAStallAndAreApprovedTogether(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.mu.Lock()
	draft, debate := f.agents.scripts["draft"], f.agents.scripts["debate"]
	f.agents.mu.Unlock()
	drafted, debated := make(chan struct{}), make(chan struct{})
	var slow string
	var known sync.WaitGroup
	known.Add(1)
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		known.Wait()
		if req.Turn.Workstream == slow {
			<-drafted
		}
		return draft(t, req)
	})
	f.agents.on("debate", func(t *testing.T, req turns.Request) (string, error) {
		if req.Turn.Workstream == slow {
			<-debated
		}
		return debate(t, req)
	})
	_, first, second := f.sibling("uploads-two")
	slow = second
	known.Done()

	f.eventually("the first member drafted while its sibling is still being drafted", func(b server.Board) bool {
		return state(b, first) == "sketched" && state(b, second) == "handed"
	})
	f.quiet("a drafted member waits for a sibling that is being drafted")

	close(drafted)
	f.eventually("the first member's debate ended while its sibling's goes on", func(b server.Board) bool {
		ws, _ := flow.Workstream(findSubject(b, first))
		return state(b, first) == "in-shed" && ws.Debated && state(b, second) == "in-shed"
	})
	f.quiet("a debated member waits for a sibling that is being debated")
	if n := f.sessions("debate", first); n != 1 {
		t.Fatalf("the member that waited was debated %d times, want once", n)
	}
	if n := f.sessions("draft", first); n != 1 {
		t.Fatalf("the member that waited was drafted %d times, want once", n)
	}

	close(debated)
	ratify := f.card("ratify")
	if managed := f.agents.turnsOf("manage"); len(managed) != 1 {
		t.Fatalf("the manager had %d turns before ratification, want the one that recommended it", len(managed))
	}
	if inbox := f.inbox(); len(inbox) != 1 {
		t.Fatalf("the owner has %d cards, want the workgroup's ratification alone: %+v", len(inbox), inbox)
	}
	f.answer(ratify, "ratify", "")
	f.eventually("both members building or beyond", func(b server.Board) bool {
		built := []string{"building", "assembled", "delivered"}
		return slices.Contains(built, state(b, first)) && slices.Contains(built, state(b, second))
	})
}

func findSubject(b server.Board, id string) store.Subject {
	for _, s := range b.Subjects {
		if s.ID == id {
			return s
		}
	}
	return store.Subject{}
}

func TestAMemberRatifiedAloneStaysRatifiedWhenItsWorkgroupIsRatified(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.mu.Lock()
	draft := f.agents.scripts["draft"]
	f.agents.mu.Unlock()
	drafted := make(chan struct{})
	var slow string
	var known sync.WaitGroup
	known.Add(1)
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		known.Wait()
		if req.Turn.Workstream == slow {
			<-drafted
		}
		return draft(t, req)
	})
	_, first, second := f.sibling("uploads-alone")
	slow = second
	known.Done()

	f.eventually("the first member drafted", func(b server.Board) bool { return state(b, first) == "sketched" })
	f.post("/transition", server.TransitionRequest{Subject: first, To: "ratified"}, http.StatusOK)
	f.eventually("the first member sealed", func(b server.Board) bool {
		ws, _ := flow.Workstream(findSubject(b, first))
		return state(b, first) == "ratified" && ws.Seal != nil
	})
	f.quiet("a sealed member waits for a sibling that is being drafted")

	close(drafted)
	f.answer(f.card("ratify"), "ratify", "")
	f.eventually("both members building or beyond", func(b server.Board) bool {
		built := []string{"building", "assembled", "delivered"}
		return slices.Contains(built, state(b, first)) && slices.Contains(built, state(b, second))
	})
	if n := f.sessions("draft", first); n != 1 {
		t.Fatalf("the member ratified alone was drafted %d times, want once", n)
	}
}

func TestAMemberWhoseSiblingCannotBeDraftedStaysQuietWhileTheFailureReachesTheOwner(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.Budget.Retries, c.Budget.StallAfter = 0, config.Duration(300*time.Millisecond)
	})
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.mu.Lock()
	draft := f.agents.scripts["draft"]
	f.agents.mu.Unlock()
	var broken string
	var known sync.WaitGroup
	known.Add(1)
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		known.Wait()
		if req.Turn.Workstream == broken {
			return "", errors.New("the model returned nothing")
		}
		return draft(t, req)
	})
	f.agents.on("manage", func(*testing.T, turns.Request) (string, error) { return "Left for the owner.", nil })
	_, first, second := f.sibling("uploads-broken")
	broken = second
	known.Done()

	stuck := f.card("work-stuck")
	if stuck.Subject != second {
		t.Fatalf("the failure card names %s, want the member that cannot be drafted, %s", stuck.Subject, second)
	}
	time.Sleep(500 * time.Millisecond)
	b := f.board()
	if state(b, first) != "sketched" {
		t.Fatalf("the member that waits is %s, want sketched", state(b, first))
	}
	for _, d := range b.Decisions {
		if d.Subject == first || d.Kind == "stalled" {
			t.Fatalf("a %s decision is open on %s; only the failed sibling needs anyone", d.Kind, d.Subject)
		}
	}
	if n := f.sessions("draft", first); n != 1 {
		t.Fatalf("the member that waits was drafted %d times, want once", n)
	}
}

func TestAUnitThatWaitsForASiblingProjectIsBuiltOnlyAfterThatProjectMerges(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	waiting := unitPlan("dedupe", 2, "dedupe.txt")
	waiting["after"] = []string{"widgets"}
	var gadgets string
	var known sync.WaitGroup
	known.Add(1)
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		known.Wait()
		planText := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))
		if req.Turn.Workstream == gadgets {
			planText = plan(unitPlan("resume", 1, "resume.txt"), waiting)
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": planText}})
		return "Drafted.", nil
	})
	_, first, second := f.sibling("uploads-after")
	gadgets = second
	known.Done()
	f.answer(f.card("ratify"), "ratify", "")

	deliver := f.card("deliver")
	if deliver.Subject != first {
		t.Fatalf("the first delivery card is for %s, want the project nothing waits on", deliver.Subject)
	}
	f.eventually("the waiting project built everything but the unit that waits", func(b server.Board) bool {
		resume, _ := unitOf(b, second, "resume")
		return resume.State == "merged"
	})
	time.Sleep(500 * time.Millisecond)
	b := f.board()
	if held, _ := unitOf(b, second, "dedupe"); held.State != "planned" || state(b, second) != "building" {
		t.Fatalf("the unit that waits is %s and its workstream %s, want planned and building", held.State, state(b, second))
	}
	for _, d := range b.Decisions {
		if d.Kind == "stalled" || d.Workstream == second {
			t.Fatalf("a %s decision is open on %s while a unit waits for a sibling to merge", d.Kind, d.Subject)
		}
	}
	if n := f.sessions("implement", second); n != 1 {
		t.Fatalf("the waiting project had %d builder sessions before its sibling merged, want the one for the unit that does not wait", n)
	}

	f.answer(deliver, "ready", "")
	number := 0
	f.eventually("the first project's pull request marked ready", func(b server.Board) bool {
		ws, _ := flow.Workstream(findSubject(b, first))
		if ws.PullRequest == nil {
			return false
		}
		number = ws.PullRequest.Number
		return !f.host.pull(number).Draft
	})
	f.host.merge(number)
	second2 := f.card("deliver")
	if second2.Subject != second {
		t.Fatalf("after the sibling merged the delivery card is for %s, want %s", second2.Subject, second)
	}
	if held, _ := unitOf(f.board(), second, "dedupe"); held.State != "merged" {
		t.Fatalf("the unit that waited is %s after its sibling merged, want merged", held.State)
	}
}

func unitOf(b server.Board, workstream, name string) (store.Subject, bool) {
	for _, s := range b.Subjects {
		if s.Kind == "unit" && s.Workstream == workstream && s.Name == name {
			return s, true
		}
	}
	return store.Subject{}, false
}

func TestAPullRequestThatMustMergeAfterItsSiblingIsMarkedReadyAndSaysSo(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var gadgets string
	var known sync.WaitGroup
	known.Add(1)
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		known.Wait()
		planText := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))
		if req.Turn.Workstream == gadgets {
			planText = strings.TrimSuffix(planText, "}") + `,"after":["widgets"]}`
		}
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": planText}})
		return "Drafted.", nil
	})
	_, first, second := f.sibling("uploads-merge-after")
	gadgets = second
	known.Done()
	f.answer(f.card("ratify"), "ratify", "")

	var waiting store.Decision
	f.eventually("delivery decisions for both projects", func(server.Board) bool {
		cards := f.inbox()
		for _, d := range cards {
			if d.Kind == "deliver" && d.Subject == second {
				waiting = d
			}
		}
		return len(cards) == 2 && waiting.ID != ""
	})
	if !strings.Contains(waiting.Detail, "must merge after") || slices.ContainsFunc(waiting.Options, func(o store.Option) bool { return o.Name == "land" }) {
		t.Fatalf("the delivery decision of the project that merges second: %s\noptions %+v", waiting.Detail, waiting.Options)
	}
	f.answer(waiting, "ready", "")
	var ready pulls.PullRequest
	f.eventually("the waiting project's pull request marked ready before its sibling merged", func(b server.Board) bool {
		ws, _ := flow.Workstream(findSubject(b, second))
		if ws.PullRequest == nil {
			return false
		}
		ready = f.host.pull(ws.PullRequest.Number)
		return !ready.Draft
	})
	if state(f.board(), first) != "assembled" {
		t.Fatalf("the sibling is %s, want it still waiting to be delivered", state(f.board(), first))
	}
	if !strings.HasPrefix(ready.Body, "> Merge this after ") || !strings.Contains(strings.SplitN(ready.Body, "\n", 2)[0], "/pull/") {
		t.Fatalf("the pull request marked ready does not open with what has to merge first:\n%s", ready.Body)
	}
}
