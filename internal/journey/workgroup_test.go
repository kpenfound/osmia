package journey

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

// sibling registers a second project and hands a brief to both, the first
// project first. It returns the workgroup and the two members.
func (f *factory) sibling(key string) (group, first, second string) {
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
	gadgets := f.post("/projects", server.ProjectRequest{Name: "gadgets", ProjectData: flow.ProjectData{Upstream: "acme/gadgets", Clone: clone, BaseBranch: "main"}}, http.StatusCreated)["id"].(string)
	handed := f.post("/handin", flow.HandIn{Key: key, Projects: []string{f.project, gadgets}, Brief: "# Resumable uploads\n\nUploads should survive a dropped connection, in widgets and in gadgets."}, http.StatusAccepted)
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
