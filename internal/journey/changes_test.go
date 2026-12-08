package journey

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestABlockingFinalFindingBecomesARevisionThatIsBuiltAndReviewedAgain(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var finals atomic.Int32
	f.agents.on("review-final", func(t *testing.T, req turns.Request) (string, error) {
		if finals.Add(1) == 1 {
			call(t, req, "final_report", map[string]any{"summary": "Uploads resume, but nothing reports progress.", "findings": []map[string]any{{"blocking": true, "what": "A resumed upload reports no progress.", "action": "Report progress after a resume.", "criteria": []int{1}}}})
			return "Blocking.", nil
		}
		if !strings.Contains(req.Prompt, "Add progress (criteria 1)") {
			t.Errorf("the second final review does not list the revision's unit:\n%s", req.Prompt)
		}
		call(t, req, "final_report", map[string]any{"summary": "Uploads resume and report progress."})
		return "Clean.", nil
	})
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, "A resumed upload reports no progress.") {
			t.Errorf("the architect was not given the reason for the revision:\n%s", req.Prompt)
		}
		revised := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"), unitPlan("progress", 1, "progress.txt"))
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": revised}, "reply": "Added a progress unit."})
		return "Revised.", nil
	})
	var revised atomic.Bool
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				if revised.CompareAndSwap(false, true) {
					status, _ := os.ReadFile(filepath.Join(req.View, "status.md"))
					workstream := regexpWorkstream.FindStringSubmatch(string(status))[1]
					call(t, req, "revise", map[string]string{"workstream": workstream, "reason": "The final review found: A resumed upload reports no progress."})
					call(t, req, "answer", map[string]string{"decision": m[1], "option": "rework", "text": "A revision adds progress reporting."})
					continue
				}
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume and report progress."})
			case "revision":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve", "text": "It only adds a unit."})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-revision")
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")
	if finals.Load() != 2 {
		t.Fatalf("%d final reviews", finals.Load())
	}
	for _, d := range f.inbox() {
		if d.Kind == "intent-revision" {
			t.Fatal("a plan-only revision reached the owner")
		}
	}
	pr := f.host.pull(1)
	if out := git(t, "-C", f.upstream, "show", pr.Head+":progress.txt"); !strings.Contains(out, "built by") {
		t.Fatalf("the revision's unit is not on the pushed branch: %q", out)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
}

func TestAConflictWithUpstreamIsResolvedReviewedAndThenPublished(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	var once sync.Once
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if name == "dedupe" {
			once.Do(func() { f.upstreamCommit("resume.txt", "upstream's own resume\n") })
		}
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("the feature's "+name+"\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + ".txt."})
		return "Done.", nil
	})
	f.agents.on("resolve-conflict", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, "resume.txt") {
			t.Errorf("the integrator was not told which file conflicts:\n%s", req.Prompt)
		}
		marked, err := os.ReadFile(filepath.Join(req.View, "resume.txt"))
		if err != nil || !strings.Contains(string(marked), "<<<<<<<") {
			t.Errorf("the integrator's view holds no conflict markers: %q %v", marked, err)
		}
		if err := os.WriteFile(filepath.Join(req.View, "resume.txt"), []byte("upstream's own resume\nthe feature's resume\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"notes": "resume.txt: kept both lines."})
		return "Resolved.", nil
	})
	f.agents.on("review-conflict", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "Both lines stand and no marker remains."})
		return "Sound.", nil
	})
	f.handIn("uploads-conflict")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	pr := f.host.pull(1)
	if out := git(t, "-C", f.upstream, "show", pr.Head+":resume.txt"); out != "upstream's own resume\nthe feature's resume" {
		t.Fatalf("resume.txt on the pushed branch: %q", out)
	}
	if base := git(t, "-C", f.upstream, "merge-base", "main", pr.Head); base != git(t, "-C", f.upstream, "rev-parse", "main") {
		t.Fatal("the pushed branch is not on top of the moved upstream")
	}
}

func TestAWorkstreamBuiltOnAnotherIsDeliveredOnlyAfterThatOneMerges(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	_, first := f.handIn("uploads-base")
	f.answer(f.card("ratify"), "ratify", "")
	firstDeliver := f.card("deliver")

	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if _, err := os.Stat(filepath.Join(req.View, "resume.txt")); err != nil {
			t.Errorf("the second workstream does not start from the first one's branch: %v", err)
		}
		if err := os.WriteFile(filepath.Join(req.View, "second-"+name+".txt"), []byte("built\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote a file."})
		return "Done.", nil
	})
	handed := f.post("/handin", flow.HandIn{Key: "uploads-on-top", Projects: []string{f.project}, Brief: "# Upload progress\n\nShow progress.", Base: first}, http.StatusAccepted)
	second := handed["workstreams"].([]any)[0].(string)
	var ratify, secondDeliver string
	f.eventually("the second workstream's ratify card", func(server.Board) bool {
		for _, d := range f.inbox() {
			if d.Kind == "ratify" {
				ratify = d.ID
			}
		}
		return ratify != ""
	})
	f.post("/decisions/"+ratify+"/answer", server.AnswerRequest{Option: "ratify"}, http.StatusOK)
	f.eventually("the second workstream's deliver card", func(server.Board) bool {
		for _, d := range f.inbox() {
			if d.Kind == "deliver" && d.Subject == second {
				secondDeliver = d.ID
			}
		}
		return secondDeliver != ""
	})
	refused := string(f.request(http.MethodPost, "/decisions/"+secondDeliver+"/answer", server.AnswerRequest{Option: "ready"}, http.StatusConflict))
	if !strings.Contains(refused, "that has not merged yet") {
		t.Fatalf("delivering before the base merged: %s", refused)
	}

	f.answer(firstDeliver, "ready", "")
	f.eventually("the first pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.host.merge(1)
	f.eventually("the edge satisfied after the base merged and was deleted", func(b server.Board) bool {
		_, gone := subject(b, "workstream", "Resumable uploads")
		edge, _ := subject(b, "edge", "")
		return !gone && edge.State == "satisfied"
	})
	f.post("/decisions/"+secondDeliver+"/answer", server.AnswerRequest{Option: "ready"}, http.StatusOK)
	f.eventually("the second pull request marked ready", func(server.Board) bool { return !f.host.pull(2).Draft && f.host.pull(2).Number == 2 })
}

func TestProjectMemoryAndNotificationsAreDeliveredEvenAfterTheWorkIsDeleted(t *testing.T) {
	w := newOutside(t)
	mu, down, posts, outside, seen := &w.mu, &w.down, w.posts, w.server, w.seen
	down.Store(true)
	f := newFactory(t, func(c *config.Config) {
		c.Telemetry.Endpoint = outside.URL + "/otel"
		c.Notify.Webhook = outside.URL + "/notify"
		c.Hearsay = w.hearsay()
	})
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.handIn("uploads-memory")
	ratify := f.card("ratify")
	f.eventually("the webhook told of the ratify card", func(server.Board) bool { return seen("/notify", "decision", ratify.ID) })
	f.answer(ratify, "ratify", "")
	f.answer(f.card("deliver"), "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.eventually("turn spans exported to the collector", func(server.Board) bool {
		mu.Lock()
		defer mu.Unlock()
		data, _ := json.Marshal(posts["/otel/v1/traces"])
		text := string(data)
		for _, want := range []string{
			`"name":"osmia.turn"`, "implement turn ended: done",
			`{"key":"osmia.role","value":{"stringValue":"builder"}}`, `{"key":"osmia.profile","value":{"stringValue":"default"}}`,
			`"name":"osmia.check"`, `{"key":"osmia.state","value":{"stringValue":"passed"}}`,
			`{"key":"osmia.subject_kind","value":{"stringValue":"unit"}}`,
		} {
			if !strings.Contains(text, want) {
				return false
			}
		}
		return true
	})
	f.host.merge(1)
	f.eventually("the workstream deleted", func(b server.Board) bool { _, ok := subject(b, "workstream", ""); return !ok })
	if seen("/hooks/osmia-owner", "kind", "document") {
		t.Fatal("a post was accepted while Hearsay was down")
	}

	down.Store(false)
	f.eventually("the ratified spec posted to Hearsay after the workstream was deleted", func(server.Board) bool {
		return seen("/hooks/osmia-owner", "document", "spec.md") && seen("/hooks/osmia-work", "kind", "workstream")
	})
	if seen("/hooks/osmia-owner", "kind", "decision") || seen("/hooks/osmia-work", "kind", "decision") {
		t.Fatal("a step of the workstream was posted as project memory")
	}
}

// outside stands in for the services the factory posts to: Hearsay's hooks,
// the notification webhook and the telemetry collector.
type outside struct {
	mu     sync.Mutex
	down   atomic.Bool
	posts  map[string][]map[string]any
	server *httptest.Server
}

func newOutside(t *testing.T) *outside {
	w := &outside{posts: map[string][]map[string]any{}}
	w.server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if w.down.Load() && strings.HasPrefix(r.URL.Path, "/hooks/") {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var post map[string]any
		json.Unmarshal(body, &post)
		if source, hook := strings.CutPrefix(r.URL.Path, "/hooks/"); hook {
			if reason := hearsayRefusal(source == "osmia-owner", post); reason != "" {
				http.Error(rw, reason, http.StatusBadRequest)
				return
			}
		}
		read := strings.HasPrefix(r.URL.Path, "/v1/") && r.Header.Get("Hearsay-Agent") != ""
		if read {
			post["caller"] = strings.Join([]string{r.Header.Get("Authorization"), r.Header.Get("Hearsay-Principal"), r.Header.Get("Hearsay-Agent"), r.Header.Get("Hearsay-Agent-Token")}, " ")
		}
		w.mu.Lock()
		w.posts[r.URL.Path] = append(w.posts[r.URL.Path], post)
		w.mu.Unlock()
		if read {
			rw.Header().Set("Content-Type", "application/json")
			rw.Write([]byte(`{"documents":[]}`))
			return
		}
		rw.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(w.server.Close)
	t.Setenv("JOURNEY_HEARSAY_TOKEN", "token")
	t.Setenv("JOURNEY_HEARSAY_AGENT_TOKEN", "agent-token")
	return w
}

func (w *outside) hearsay() config.Hearsay {
	return config.Hearsay{URL: w.server.URL, TokenEnv: "JOURNEY_HEARSAY_TOKEN", WorkSource: "osmia-work", OwnerSource: "osmia-owner",
		Principal: "owner", Agent: "worker", AgentTokenEnv: "JOURNEY_HEARSAY_AGENT_TOKEN"}
}

func (w *outside) seen(path, field, value string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, post := range w.posts[path] {
		if text, _ := post[field].(string); strings.Contains(text, value) {
			return true
		}
	}
	return false
}

var hearsayFields = map[string][]string{
	"project":    {"kind", "project", "name", "description", "state", "status", "created_at"},
	"workstream": {"kind", "project", "workstream", "name", "description", "state", "status", "created_at"},
	"document":   {"kind", "project", "workstream", "document", "name", "body", "created_at"},
	"decision":   {"kind", "project", "workstream", "decision", "context", "outcome", "rationale", "decider", "pull_request", "created_at"},
}

var hearsayID = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)

// hearsayRefusal is the reason Hearsay's work source answers 400 to a post,
// or "" for one it accepts. The rules are those of "Work updates" and
// "Documents and decisions on the work source" in Hearsay's connector
// contract.
func hearsayRefusal(ownerSource bool, post map[string]any) string {
	text := func(field string) string { value, _ := post[field].(string); return value }
	kind := text("kind")
	allowed, known := hearsayFields[kind]
	if !known {
		return "kind must be project, workstream, update, document or decision"
	}
	for field, value := range post {
		if _, isText := value.(string); !isText || !slices.Contains(allowed, field) {
			return field + " does not belong on a " + kind
		}
	}
	if ownerSource && kind != "document" && kind != "decision" {
		return "an owner source holds only documents and decisions"
	}
	for _, id := range []string{"project", "workstream", kind} {
		if _, given := post[id]; (given || id == "project" || id == kind) && !hearsayID.MatchString(text(id)) {
			return id + " is not a valid id"
		}
	}
	if _, err := time.Parse(time.RFC3339, text("created_at")); err != nil {
		return "created_at is required RFC 3339"
	}
	switch kind {
	case "project", "workstream":
		_, stated := post["state"]
		_, status := post["status"]
		switch {
		case text("name") == "":
			return "name is required on a project or workstream"
		case stated && !slices.Contains([]string{"proposed", "started", "blocked", "completed", "abandoned"}, text("state")):
			return "state must be a core state"
		case status && !stated, len(text("status")) > 64:
			return "status requires state and is at most 64 bytes"
		}
	case "document":
		if strings.TrimSpace(text("name")) == "" || strings.TrimSpace(text("body")) == "" {
			return "name and body are required on a document"
		}
	case "decision":
		if strings.TrimSpace(text("outcome")) == "" || !slices.Contains([]string{"owner", "chief_of_staff", "committee"}, text("decider")) {
			return "a decision needs an outcome and a decider of owner, chief_of_staff or committee"
		}
	}
	return ""
}
