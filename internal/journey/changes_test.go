package journey

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/hearsay/client/hearsaytest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestABlockingFinalFindingBecomesARevisionThatIsBuiltAndReviewedAgain(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		summary := "The file exists in the candidate."
		if strings.HasSuffix(req.Turn.Thread, "/progress") {
			summary += strings.Repeat(" Verified progress after interruption.", 1024)
		}
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": summary})
		return "Approved.", nil
	})
	var finals atomic.Int32
	f.agents.on("review-final", func(t *testing.T, req turns.Request) (string, error) {
		if finals.Add(1) == 1 {
			call(t, req, "final_report", map[string]any{"summary": "Uploads resume, but nothing reports progress.", "title": "Resume uploads", "body": "Uploads resume.", "findings": []map[string]any{{"blocking": true, "what": "A resumed upload reports no progress.", "action": "Report progress after a resume.", "criteria": []int{1}}}})
			return "Blocking.", nil
		}
		if !strings.Contains(req.Prompt, "Add progress (criteria 1)") {
			t.Errorf("the second final review does not list the revision's unit:\n%s", req.Prompt)
		}
		if pr := f.host.pull(1); pr.Title != "Resume uploads" || pr.Body != "Uploads resume." {
			t.Errorf("republished pull request %q:\n%s", pr.Title, pr.Body)
		}
		call(t, req, "final_report", map[string]any{"summary": "Uploads resume and report progress.", "title": "Resume uploads and report progress", "body": "Uploads resume and report their progress."})
		return "Clean.", nil
	})
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, "Add resume (criteria 1)") || !strings.Contains(req.Prompt, "Add dedupe (criteria 2)") ||
			!strings.Contains(req.Prompt, "Wrote resume.txt.") || !strings.Contains(req.Prompt, "Fix finding 1 of the final review.") || !strings.Contains(req.Prompt, "## The last final review of the branch") ||
			!strings.Contains(req.Prompt, "1. (blocking) A resumed upload reports no progress. It concerns criterion 1 of the spec.") {
			t.Errorf("the architect was not given the reason for the revision with the final review it names a finding of:\n%s", req.Prompt)
		}
		revised := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"), unitPlan("progress", 1, "progress.txt"))
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": revised}, "reply": "Added a progress unit.", "title": "Add a unit that reports progress"})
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
					review, _ := os.ReadFile(filepath.Join(req.View, workstream, "final-review.md"))
					for _, given := range []string{req.Prompt, string(review)} {
						if !strings.Contains(given, "Uploads resume, but nothing reports progress.") || !strings.Contains(given, "1. (blocking) A resumed upload reports no progress. It concerns criterion 1 of the spec.") {
							t.Errorf("the manager deciding after the final review was not given its summary and its finding with the criterion:\n%s", given)
						}
					}
					if refused := call(t, req, "transition", map[string]string{"subject": workstream, "to": "building", "note": "Fix it."}); !strings.Contains(refused, "nothing to keep working on") {
						t.Errorf("moving a workstream with every unit merged back to building was answered %q", refused)
					}
					call(t, req, "answer", map[string]string{"decision": m[1], "option": "revise", "text": "Fix finding 1 of the final review."})
					continue
				}
				status, err := os.ReadFile(filepath.Join(req.View, "status.md"))
				if err != nil {
					t.Fatal(err)
				}
				workstream := regexpWorkstream.FindStringSubmatch(string(status))[1]
				history, err := os.ReadFile(filepath.Join(req.View, workstream, "corrections.md"))
				if err != nil || !strings.Contains(string(history), "[excerpt]") || !strings.Contains(string(history), "Added a progress unit.") || !strings.Contains(string(history), "Wrote progress.txt.") || !strings.Contains(string(history), "A resumed upload reports no progress.") {
					t.Errorf("manager lacks the earlier finding, plan and builder report: %v\n%s", err, history)
				}
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume and report progress."})
			case "revision":
				if !strings.Contains(req.Prompt, `Approve "Add a unit that reports progress", a revision of the plan?`) {
					t.Errorf("the revision's decision does not ask about it by its title:\n%s", req.Prompt)
				}
				if refused := call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The owner may want to see it.", "recommendation": ""}}); !strings.Contains(refused, "a summary is needed") {
					t.Errorf("passing the plan revision without a summary was answered %q", refused)
				}
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve", "text": "It only adds a unit."})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-revision")
	f.answer(f.card("ratify"), "ratify", "")
	deliver := f.card("deliver")
	f.checkRevisionDraft("manager")
	for _, role := range []string{"implement", "review-unit", "review-final"} {
		requests := f.agents.turnsOf(role)
		last := requests[len(requests)-1]
		for _, want := range []string{"Uploads should survive a dropped connection.", "Fix finding 1 of the final review.", "Added a progress unit.", "Wrote resume.txt.", "Final review 1", "A resumed upload reports no progress.", "Report progress after a resume."} {
			if !strings.Contains(last.Prompt, want) {
				t.Errorf("%s lacks %q in the correction context:\n%s", role, want, last.Prompt)
			}
		}
	}
	if finals.Load() != 2 {
		t.Fatalf("%d final reviews", finals.Load())
	}
	for _, d := range f.inbox() {
		if d.Kind == "intent-revision" {
			t.Fatal("a plan-only revision reached the owner")
		}
	}
	pr := f.host.pull(1)
	if pr.Title != "Resume uploads and report progress" || pr.Body != "Uploads resume and report their progress." {
		t.Fatalf("revised pull request %q:\n%s", pr.Title, pr.Body)
	}
	if out := git(t, "-C", f.upstream, "show", pr.Head+":progress.txt"); !strings.Contains(out, "built by") {
		t.Fatalf("the revision's unit is not on the pushed branch: %q", out)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
}

func TestRejectedCorrectionReturnsToTheManagerWhileThePullRequestStaysOpen(t *testing.T) {
	f := newFactoryWith(t, &jev{picks: map[string]pick{"intent-revision": {"redraft", 0.99}}}, nil)
	units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))
	f.builders(units)
	const rejection = "Keep the existing restart guarantee."
	var drafts atomic.Int32
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		switch drafts.Add(1) {
		case 1:
			call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": restartSpec, "plan.json": units}, "reply": "Cover restarts.", "title": "Add restart coverage", "changes": restartChanges})
		case 2:
			if !strings.Contains(req.Prompt, vagueRestart) || !strings.Contains(req.Prompt, "Cover restarts.") || !strings.Contains(req.Prompt, "Jev requested a redraft") {
				t.Errorf("incomplete redraft: %s", req.Prompt)
			}
			call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": redraftSpec, "plan.json": units}, "reply": "Server restarts only.", "title": "Name server restarts", "changes": restartChanges})
		case 3:
			if !strings.Contains(req.Prompt, rejection) || !strings.Contains(req.Prompt, clientGap) {
				t.Errorf("missing rejection: %s", req.Prompt)
			}
			files, err := filepath.Glob(filepath.Join(req.View, "r_*.json"))
			if err != nil || len(files) != 1 {
				return "", fmt.Errorf("missing rejected proposal: %v %v", files, err)
			}
			body, err := os.ReadFile(files[0])
			var prior flow.RevisionData
			if err != nil || json.Unmarshal(body, &prior) != nil || prior.Proposed["spec.md"] != redraftSpec {
				t.Errorf("rejected spec missing: %s", body)
			}
			revised := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"), unitPlan("progress", 1, "progress.txt"))
			call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": revised}, "reply": "Keep the spec.", "title": "Report progress"})
		default:
			t.Error("unexpected further draft")
		}
		return "Drafted.", nil
	})
	f.agents.on("debate-revision", func(t *testing.T, req turns.Request) (string, error) {
		what := vagueRestart
		if drafts.Load() > 1 {
			what = clientGap
		}
		call(t, req, "object", map[string]any{"objections": []map[string]string{{"what": what, "cites": "spec.md", "change": "Clarify the scope."}}})
		return "Objected.", nil
	})
	var finals atomic.Int32
	f.agents.on("review-final", func(t *testing.T, req turns.Request) (string, error) {
		report := map[string]any{"summary": "Reviewed progress.", "title": "Uploads", "body": "Resume uploads."}
		if finals.Add(1) == 1 {
			report["findings"] = []map[string]any{{"blocking": true, "what": "Missing progress.", "action": "Report progress.", "criteria": []int{1}}}
		}
		call(t, req, "final_report", report)
		return "Reviewed.", nil
	})
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				option := "revise"
				if finals.Load() > 1 {
					option = "deliver"
				}
				call(t, req, "answer", map[string]string{"decision": m[1], "option": option, "text": "Review progress after restart."})
			case "intent-revision":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Unclear scope.", "recommendation": "Keep the original spec."}})
			case "stalled":
				status, _ := os.ReadFile(filepath.Join(req.View, "status.md"))
				ws := regexpWorkstream.FindStringSubmatch(string(status))[1]
				history, _ := os.ReadFile(filepath.Join(req.View, ws, "corrections.md"))
				for _, want := range []string{"Missing progress.", clientGap, rejection, "Server restarts only."} {
					if !strings.Contains(string(history), want) {
						t.Errorf("missing %q: %s", want, history)
					}
				}
				call(t, req, "revise", map[string]string{"workstream": ws, "reason": "Fix progress in the plan."})
			case "revision":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve"})
			default:
				t.Errorf("unhandled decision %s", m[2])
			}
		}
		return "Handled.", nil
	})
	_, ws := f.handIn("reject-revision")
	f.answer(f.card("ratify"), "ratify", "")
	card := f.card("intent-revision")
	if drafts.Load() != 2 || !strings.Contains(card.Detail, clientGap) || !strings.Contains(card.Detail, "Uploads should survive a dropped connection.") {
		t.Fatalf("expected debated redraft: %+v", card)
	}
	f.answer(card, "reject", rejection)
	f.card("deliver")
	if drafts.Load() != 3 || finals.Load() != 2 || f.document(ws, "spec.md") != spec {
		t.Fatal("the replacement did not keep the approved spec and reach review")
	}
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
	_, ws := f.handIn("uploads-conflict")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	pr := f.host.pull(1)
	if out := git(t, "-C", f.upstream, "show", pr.Head+":resume.txt"); out != "upstream's own resume\nthe feature's resume" {
		t.Fatalf("resume.txt on the pushed branch: %q", out)
	}
	if base := git(t, "-C", f.upstream, "merge-base", "main", pr.Head); base != git(t, "-C", f.upstream, "rev-parse", "main") {
		t.Fatal("the pushed branch is not on top of the moved upstream")
	}
	f.specRevision()
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The partial chunk cap is a separate choice.", "recommendation": "Keep both lines without a new limit."}})
		}
		return "Passed.", nil
	})
	f.post("/workstreams/"+ws+"/revise", server.ReviseRequest{Reason: "Reconcile partial chunks with upstream."}, http.StatusAccepted)
	card := f.card("intent-revision")
	for _, given := range []string{card.Detail, f.agents.turnsOf("draft-revision")[0].Prompt, f.agents.turnsOf("debate-revision")[0].Prompt} {
		if !strings.Contains(given, "resume.txt: kept both lines.") || !strings.Contains(given, "Uploads should survive a dropped connection.") {
			t.Errorf("missing conflict evidence or brief: %s", given)
		}
	}
}

func TestTheOwnerAcceptsAConflictResolutionItsReviewerKeepsSendingBack(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.SendBacks = 0 })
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
		if err := os.WriteFile(filepath.Join(req.View, "resume.txt"), []byte("upstream's own resume\nthe feature's resume\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"notes": "resume.txt: kept both lines."})
		return "Resolved.", nil
	})
	f.agents.on("review-conflict", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]any{"decision": "findings", "summary": "Read the resolved file.", "findings": []map[string]string{{"what": "The lines are in the wrong order.", "where": "resume.txt", "action": "Put the feature's line first."}}})
		return "Sent back.", nil
	})
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "work-stuck":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The resolution is sound and only the owner can accept it over its reviewer.", "recommendation": "Accept the resolution.", "option": "move:done"}})
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-accepted-conflict")
	f.answer(f.card("ratify"), "ratify", "")

	stuck := f.card("work-stuck")
	if !strings.Contains(stuck.Detail, "1. (blocking) The lines are in the wrong order.") {
		t.Fatalf("the stuck card does not give the reviewer's finding as the one that sent the resolution back: %q", stuck.Detail)
	}
	accept := slices.IndexFunc(stuck.Options, func(o store.Option) bool { return o.Name == "move:done" })
	if accept < 0 || !strings.HasPrefix(stuck.Options[accept].Label, "Accept the resolution") || stuck.Options[accept].Needs != "owner" {
		t.Fatalf("the stuck card's options: %+v", stuck.Options)
	}
	f.answer(stuck, "move:done", "The order is fine.")
	f.card("deliver")
	pr := f.host.pull(1)
	if out := git(t, "-C", f.upstream, "show", pr.Head+":resume.txt"); out != "upstream's own resume\nthe feature's resume" {
		t.Fatalf("resume.txt on the pushed branch: %q", out)
	}
	if base := git(t, "-C", f.upstream, "merge-base", "main", pr.Head); base != git(t, "-C", f.upstream, "rev-parse", "main") {
		t.Fatal("the pushed branch is not on top of the moved upstream")
	}
	if ran := len(f.agents.turnsOf("resolve-conflict")); ran != 1 {
		t.Fatalf("the integrator resolved the conflict %d times, want once: accepting sends nothing back", ran)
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
	if !strings.Contains(refused, "which has not merged yet, so its pull request still shows that work too") {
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
	if seen("/hooks/osmia-work", "kind", "document") {
		t.Fatal("a post was accepted while Hearsay was down")
	}

	down.Store(false)
	f.eventually("the ratified spec posted to Hearsay after the workstream was deleted", func(server.Board) bool {
		return seen("/hooks/osmia-work", "document", "spec.md") && seen("/hooks/osmia-work", "kind", "workstream")
	})
	if seen("/hooks/osmia-work", "kind", "decision") {
		t.Fatal("a step of the workstream was posted as project memory")
	}
}

// outside stands in for the services the factory posts to: Hearsay, the
// notification webhook and the telemetry collector. Hearsay's part is
// Hearsay's own stand-in, which accepts and refuses records as the service
// does; a request it refuses is not counted as seen.
type outside struct {
	mu     sync.Mutex
	down   atomic.Bool
	posts  map[string][]map[string]any
	server *httptest.Server
}

func newOutside(t *testing.T) *outside {
	w := &outside{posts: map[string][]map[string]any{}}
	memory := hearsaytest.New([]string{"osmia-work"}, map[string]hearsaytest.Caller{
		"journey-token": {Name: "osmia", Reads: []string{"osmia-work"}, Posts: []string{"osmia-work"}},
	})
	t.Cleanup(memory.Close)
	w.server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		toHearsay := strings.HasPrefix(r.URL.Path, "/hooks/") || strings.HasPrefix(r.URL.Path, "/v1/")
		if w.down.Load() && toHearsay {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var post map[string]any
		json.Unmarshal(body, &post)
		if toHearsay {
			forward, _ := http.NewRequestWithContext(r.Context(), r.Method, memory.URL+r.URL.Path, bytes.NewReader(body))
			forward.Header = r.Header.Clone()
			resp, err := http.DefaultClient.Do(forward)
			if err != nil {
				rw.WriteHeader(http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			answer, _ := io.ReadAll(resp.Body)
			if resp.StatusCode < 300 {
				post["caller"] = r.Header.Get("Authorization")
				post["trace"] = r.Header.Get("traceparent")
				w.mu.Lock()
				w.posts[r.URL.Path] = append(w.posts[r.URL.Path], post)
				w.mu.Unlock()
			}
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(resp.StatusCode)
			rw.Write(answer)
			return
		}
		w.mu.Lock()
		w.posts[r.URL.Path] = append(w.posts[r.URL.Path], post)
		w.mu.Unlock()
		rw.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(w.server.Close)
	t.Setenv("JOURNEY_HEARSAY_TOKEN", "journey-token")
	return w
}

func (w *outside) hearsay() config.Hearsay {
	return config.Hearsay{URL: w.server.URL, TokenEnv: "JOURNEY_HEARSAY_TOKEN", Source: "osmia-work"}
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
