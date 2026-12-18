package journey

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) handInDirect(key string) string {
	f.t.Helper()
	handed := f.post("/handin", flow.HandIn{Key: key, Projects: []string{f.project}, Brief: "# Resumable uploads\n\nUploads should survive a dropped connection.", Direct: true}, http.StatusAccepted)
	return handed["workstreams"].([]any)[0].(string)
}

func TestADesignSessionsBriefIsBuiltStraightFromItWithOneReview(t *testing.T) {
	f := newFactory(t, reviewSkills)
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	const body = "An interrupted upload resumes where it stopped.\n\n## Checks\n\nThe builder reported a missing dependency.\n"
	const report = "Unit checks failed because a dependency is missing. Self-review left a formatting issue."
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		putFile(t, filepath.Join(req.View, "work.txt"), "resume")
		call(t, req, "done", map[string]string{"summary": report})
		return "Done.", nil
	})
	var told string
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		told = req.Prompt
		_, task, _ := strings.Cut(told, "## Your unit:")
		if !strings.Contains(task, report) || !req.Type.Commands || req.Type.Writable {
			t.Errorf("reviewer needs the builder report and read-only command access: %s", told)
		}
		if !slices.Equal(req.Skills, []string{"review", "unit", "writing", "prose"}) {
			t.Errorf("direct review skills %v", req.Skills)
		}
		refused := call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The upload resumes."})
		if !strings.Contains(refused, "the verdict carries the pull request's title and body") {
			t.Errorf("a verdict without the pull request's text was answered %q", refused)
		}
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The upload resumes.", "title": "Resume interrupted uploads", "body": body})
		return "Approved.", nil
	})
	f.agents.on("design", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "draft_brief", map[string]any{"title": "Resumable uploads", "brief": "# Resumable uploads\n\nUploads should survive a dropped connection."})
		return "I drafted the brief.", nil
	})
	session := f.post("/design", map[string]string{"project": f.project}, http.StatusCreated)["id"].(string)
	f.post("/design/"+session+"/message", map[string]string{"text": "Uploads keep failing."}, http.StatusAccepted)
	f.eventually("the brief", func(server.Board) bool {
		return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "I drafted the brief.")
	})
	f.post("/design/"+session+"/start", map[string]int{"revision": 1}, http.StatusAccepted)

	deliver := f.card("deliver")
	started, _ := subject(f.board(), "workstream", "")
	workstream := started.ID
	for _, absent := range []string{"draft", "debate", "debate-reply", "review-final"} {
		if ran := f.agents.turnsOf(absent); len(ran) != 0 {
			t.Errorf("a %s turn ran on work a design session started without asking for a plan", absent)
		}
	}
	if built, reviewed := f.agents.turnsOf("implement"), f.agents.turnsOf("review-unit"); len(built) != 1 || len(reviewed) != 1 {
		t.Fatalf("%d builds and %d reviews, want one of each", len(built), len(reviewed))
	}
	if built := f.agents.turnsOf("implement")[0].Prompt; !strings.Contains(built, "Uploads should survive a dropped connection.") {
		t.Errorf("the builder was not given the brief as its spec:\n%s", built)
	}
	if !strings.Contains(told, "yours is the only review the whole change gets") || !strings.Contains(told, "2 reviews left") {
		t.Errorf("the reviewer was not told it is the one review, or how many reviews the unit has:\n%s", told)
	}
	if deliver.Subject != workstream || !strings.Contains(deliver.Question, "is built and its review found it ready") {
		t.Fatalf("deliver card %+v", deliver)
	}
	pr := f.host.pull(1)
	if pr.Title != "Resume interrupted uploads" || pr.Body != body+builderNotice || f.checks.runs != 0 {
		t.Fatalf("the pull request carries %q:\n%s", pr.Title, pr.Body)
	}
	if message := git(t, "-C", f.upstream, "show", "-s", "--format=%B", pr.Head); message != "Resumable uploads" {
		t.Fatalf("direct commit message %q", message)
	}
	ws, _ := subject(f.board(), "workstream", "")
	data, err := flow.Workstream(ws)
	if err != nil || !data.Direct || data.BudgetHours != 2 || data.BudgetUSD != 20 || data.Started.IsZero() {
		t.Fatalf("the workstream's record %+v, %v: want it direct with the direct budget from when building began", data, err)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	if ready := f.host.pull(1); ready.Title != pr.Title || ready.Body != pr.Body {
		t.Fatalf("ready pull request %q:\n%s", ready.Title, ready.Body)
	}
}

func TestDirectApprovalWithoutReviewKeepsThePublicDraft(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 0 })
	f.builders("")
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		return "", fmt.Errorf("reviewer unavailable")
	})
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "work-stuck":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Only the owner can accept the failure.", "recommendation": "Accept it.", "option": "move:approved"}})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "The owner accepted the failure."})
			}
		}
		return "Handled.", nil
	})
	f.handInDirect("uploads-unreviewed")
	f.answer(f.card("work-stuck"), "move:approved", "Approve without review.")
	deliver := f.card("deliver")
	pr := f.host.pull(1)
	if pr.Title != "Resumable uploads" || pr.Body != `This branch contains 1 commit for "Resumable uploads".`+builderNotice {
		t.Fatalf("unreviewed pull request %q:\n%s", pr.Title, pr.Body)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	if body := f.host.pull(1).Body; body != pr.Body {
		t.Fatalf("ready pull request body %q", body)
	}
}

func TestAUnitLandsAfterItsLastReviewWithItsFindingsLeftOpenForTheOwner(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	var builds, reviews atomic.Int32
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if err := os.WriteFile(filepath.Join(req.View, "work.txt"), fmt.Appendf(nil, "build %d\n", builds.Add(1)), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote work.txt."})
		return "Done.", nil
	})
	var last string
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		finding := map[string]any{"what": "The file does not name the upload.", "where": "work.txt", "action": "Name the upload."}
		if reviews.Add(1) > 1 {
			finding["earlier"], last = 1, req.Prompt
		}
		call(t, req, "verdict", map[string]any{"decision": "findings", "summary": "Read the file.", "findings": []map[string]any{finding}, "title": "Resume uploads", "body": "Uploads resume."})
		return "Findings.", nil
	})
	f.handInDirect("uploads-capped")

	deliver := f.card("deliver")
	if builds.Load() != 2 || reviews.Load() != 2 {
		t.Fatalf("%d builds and %d reviews, want the unit to land after its second review", builds.Load(), reviews.Load())
	}
	if !strings.Contains(last, "This is the unit's last review") {
		t.Errorf("the reviewer of the last review was not told it is the last:\n%s", last)
	}
	if !strings.Contains(deliver.Question, "left 1 findings open") || !strings.Contains(deliver.Detail, "The file does not name the upload.") {
		t.Fatalf("the delivery decision does not carry the finding the unit landed with: %q\n%s", deliver.Question, deliver.Detail)
	}
	if unit, _ := subject(f.board(), "unit", "work"); unit.State != "merged" {
		t.Fatalf("the unit that used its reviews is %s", unit.State)
	}
}

func TestAWorkstreamThatReachesItsHoursHoldsUntilTheOwnerRaisesThem(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.DirectHours = 1e-9 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The upload resumes.", "title": "Resume uploads", "body": "Uploads resume."})
		return "Approved.", nil
	})
	f.handInDirect("uploads-over-time")

	budget := f.card("budget")
	if !strings.Contains(budget.Question, "have run for") || len(f.agents.turnsOf("review-unit")) != 0 {
		t.Fatalf("the budget card %q arrived after %d reviews, want it to hold the work after the first session", budget.Question, len(f.agents.turnsOf("review-unit")))
	}
	refused := string(f.request(http.MethodPost, "/decisions/"+budget.ID+"/answer", map[string]string{"option": "raise", "text": "soon"}, http.StatusConflict))
	if !strings.Contains(refused, "such as 40 6h") {
		t.Fatalf("raising the budget to no amount was answered %s", refused)
	}
	f.answer(budget, "raise", "3h")
	f.card("deliver")
	ws, _ := subject(f.board(), "workstream", "")
	if data, err := flow.Workstream(ws); err != nil || data.BudgetHours != 3 {
		t.Fatalf("the raised budget is %+v, %v", data, err)
	}
}

func TestAFailedTurnChargesItsRetriesAndFallbacksOnceAgainstTheWorkstreamBudget(t *testing.T) {
	collector := newOutside(t)
	factory := newFactory(t, func(cfg *config.Config) {
		cfg.Telemetry.Endpoint = collector.server.URL + "/otel"
		cfg.Budget.Retries = 1
		cfg.Budget.DirectUSD = 3
		cfg.Profiles["default"] = config.Profile{Agent: "codex", Model: "gpt-6.3-astra", Fallback: "backup"}
		cfg.Profiles["backup"] = config.Profile{Agent: "codex", Model: "gpt-6.2-sol"}
	})
	factory.agents.on("implement", func(test *testing.T, req turns.Request) (string, error) {
		if req.Profile.Fallback != "" {
			return "", &turns.Limited{Profile: "default", Why: "usage limit reached"}
		}
		return "", fmt.Errorf("session interrupted")
	})
	factory.agents.reports("implement", func(req turns.Request) (*store.Usage, float64) {
		if req.Profile.Fallback != "" {
			return tokens(125_000, 0, 0, 0), 1
		}
		return tokens(250_000, 0, 0, 0), 0.5
	})
	factory.handInDirect("uploads-failed-budget")
	var spans []exportedSpan
	factory.eventually("the failed builder's session spans", func(server.Board) bool {
		spans = collector.turnSpansOf("implement")
		return len(spans) >= 4
	})
	if spanNames(spans) != "osmia.turn-fallback, osmia.turn-retry, osmia.turn-fallback, osmia.turn-failed" || spans[1].attrs["osmia.cost_usd"] != "1.5" || spans[3].attrs["osmia.cost_usd"] != "3" {
		t.Fatalf("builder spans: %v", spans)
	}
	board := factory.board()
	if !slices.ContainsFunc(board.Decisions, func(decision store.Decision) bool { return decision.Kind == "work-stuck" }) {
		t.Fatalf("want a stuck decision for the failed builder, got %v", board.Decisions)
	}
	workstream, _ := subject(board, "workstream", "")
	data, err := flow.Workstream(workstream)
	if err != nil || data.CostUSD != 3 {
		t.Fatalf("workstream cost %g USD (%v), want 3 USD for two attempts with fallback", data.CostUSD, err)
	}
	if budget := factory.card("budget"); !strings.Contains(budget.Question, "cost 3.00 USD of its 3.00 USD") {
		t.Fatalf("budget card: %q", budget.Question)
	}
}

func TestTimeAWorkstreamWaitsIsNotCountedAgainstItsHours(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	f.agents.mu.Lock()
	implement := f.agents.scripts["implement"]
	f.agents.mu.Unlock()
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The upload resumes.", "title": "Resume uploads", "body": "Uploads resume."})
		return "Approved.", nil
	})
	building, held := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		building <- struct{}{}
		<-held
		return implement(t, req)
	})
	f.handInDirect("uploads-waiting")
	select {
	case <-building:
	case <-time.After(10 * time.Second):
		t.Fatal("the builder's session did not start")
	}
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	release()
	f.eventually("the builder's session ended with the factory paused", func(b server.Board) bool {
		return len(b.Turns) == 1 && b.Turns[0].Type == "review-unit" && b.Turns[0].State == "queued"
	})

	f.ahead.Store(int64(5 * time.Hour))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	ws, _ := subject(f.board(), "workstream", "")
	data, err := flow.Workstream(ws)
	if err != nil || data.BudgetHours != 2 || data.RanHours <= 0 || data.RanHours >= 1 {
		t.Fatalf("after five hours paused and a few sessions, the workstream has run %g of its %g hours, %v", data.RanHours, data.BudgetHours, err)
	}
}

func TestADebateReplyThatAddsACriterionIsRefused(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	var objected atomic.Bool
	f.agents.on("debate", func(t *testing.T, req turns.Request) (string, error) {
		if objected.Swap(true) {
			call(t, req, "concede", map[string]string{"reason": "Nothing more."})
			return "Conceded.", nil
		}
		call(t, req, "object", map[string]any{"objections": []map[string]string{{"what": "Nothing says what happens to a partial chunk.", "cites": "criterion 1", "change": "Say it."}}})
		return "Objected.", nil
	})
	var grown string
	f.agents.on("debate-reply", func(t *testing.T, req turns.Request) (string, error) {
		larger := spec + "3. A partial chunk is discarded.\n"
		units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"), unitPlan("partial", 3, "partial.txt"))
		grown = call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": larger, "plan.json": units}, "reply": "Added a criterion."})
		sharper := strings.Replace(spec, "from the last acknowledged chunk", "from the last acknowledged chunk, discarding a partial one", 1)
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": sharper, "plan.json": plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))}, "reply": "Sharpened criterion 1."})
		return "Replied.", nil
	})
	_, workstream := f.handIn("uploads-debate")

	ratify := f.card("ratify")
	for _, want := range []string{"Refused: ", "does not enlarge it", "the numbered criteria went from 2 to 3", "the units went from 2 to 3", "the acceptance items went from 2 to 3"} {
		if !strings.Contains(grown, want) {
			t.Fatalf("a reply with one more criterion and unit was answered without %q:\n%s", want, grown)
		}
	}
	if !strings.Contains(ratify.Spend, "Ratifying gives each workstream 8 hours of run time and 60.00 USD") {
		t.Fatalf("the ratify card does not say what ratifying spends: %q", ratify.Spend)
	}
	if kept := string(f.request(http.MethodGet, "/documents/"+workstream+"/spec.md", nil, http.StatusOK)); !strings.Contains(kept, "discarding a partial one") || strings.Contains(kept, "3. A partial chunk") {
		t.Fatalf("the spec after the debate is not the sharpened one:\n%s", kept)
	}
}

func approveDirect(t *testing.T, req turns.Request) (string, error) {
	call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "Uploads resume.", "title": "Resume uploads", "body": "Uploads resume."})
	return "Approved.", nil
}

func TestManagerCanRetryDirectReviewWithoutRebuilding(t *testing.T) {
	f := newFactory(t, func(cfg *config.Config) { cfg.Budget.Retries = 0 })
	f.builders("")
	var reviews atomic.Int32
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		if reviews.Add(1) == 1 {
			return "", fmt.Errorf("reviewer interrupted")
		}
		return approveDirect(t, req)
	})
	f.agents.on("manage", manager(map[string][2]string{
		"work-stuck":    {"move:reviewing", "Review the recorded candidate."},
		"final-outcome": {"deliver", "Ready."},
	}))
	f.handInDirect("retry-review")
	f.card("deliver")
	if reviews.Load() != 2 || len(f.agents.turnsOf("implement")) != 1 || f.checks.runs != 0 {
		t.Fatalf("unexpected work for a review retry: %s", f.describe())
	}
}

func TestManagerRequestedReviewDistinguishesAnEarlierReport(t *testing.T) {
	f := newFactory(t, func(cfg *config.Config) { cfg.Budget.Retries = 0 })
	f.builders("")
	const report = "The resume tests passed."
	var builds, reviews atomic.Int32
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if builds.Add(1) == 1 {
			putFile(t, filepath.Join(req.View, "work.txt"), "resume")
			call(t, req, "done", map[string]string{"summary": report})
			return "Done.", nil
		}
		putFile(t, filepath.Join(req.View, "work.txt"), "resume upload 42")
		return "Interrupted.", nil
	})
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		if reviews.Add(1) == 1 {
			call(t, req, "verdict", map[string]any{"title": "Resume uploads", "body": "Uploads resume.", "decision": "findings", "summary": "Missing upload ID.",
				"findings": []map[string]string{{"what": "Missing upload ID.", "where": "work.txt", "action": "Name the upload."}}})
			return "Findings.", nil
		}
		if got := git(t, "-C", req.View, "show", "osmia-reviewed:work.txt"); got != "resume upload 42" {
			t.Errorf("reviewed %q", got)
		}
		_, task, _ := strings.Cut(req.Prompt, "## Your unit:")
		if !strings.Contains(task, "No builder verification report for this candidate") || strings.Contains(task, report) {
			t.Errorf("verification for the interrupted build: %s", task)
		}
		return approveDirect(t, req)
	})
	f.agents.on("manage", manager(map[string][2]string{
		"work-stuck":    {"move:reviewing", "Review the recorded candidate."},
		"final-outcome": {"deliver", "Ready."},
	}))
	f.handInDirect("interrupted-build")
	f.card("deliver")
	if reviews.Load() != 2 || f.checks.runs != 0 || strings.Contains(f.host.pull(1).Body, "Builders reported") {
		t.Fatalf("unexpected review or verification: %s", f.describe())
	}
}

func TestAPlanRevisionUpdatesAnOpenDecisionOnDirectWork(t *testing.T) {
	f := newFactory(t, func(cfg *config.Config) { cfg.Budget.Retries = 0 })
	f.builders("")
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		putFile(t, filepath.Join(req.View, "work.txt"), "resume")
		return "Interrupted.", nil
	})
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "work-stuck":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The builder stopped.", "recommendation": "Review the candidate.", "option": "move:reviewing"}})
			case "revision":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve", "text": "Add progress reporting."})
			}
		}
		return "Handled.", nil
	})
	ws := f.handInDirect("interrupted-direct")
	card := f.card("work-stuck")
	if card.Recommended != "move:reviewing" {
		t.Fatalf("expected a recommendation to review the direct candidate: %+v", card)
	}
	var brief store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+ws+"/spec.md", nil, http.StatusOK), &brief); err != nil {
		t.Fatal(err)
	}
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		revised := plan(unitPlan("work", 1, "work.txt"), unitPlan("progress", 1, "progress.txt", "work"))
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": brief.Content, "plan.json": revised}, "reply": "Added progress.", "title": "Report progress"})
		return "Revised.", nil
	})
	id := f.post("/workstreams/"+ws+"/revise", server.ReviseRequest{Reason: "Report progress."}, http.StatusAccepted)["id"].(string)
	f.eventually("applied revision", func(b server.Board) bool { return state(b, id) == "applied" })
	updated := f.card("work-stuck")
	if updated.ID != card.ID || updated.Recommended != "" || updated.Recommendation != "" ||
		slices.ContainsFunc(updated.Options, func(o store.Option) bool { return o.Move == "reviewing" }) {
		t.Fatalf("decision after the work became planned: %+v", updated)
	}
}
