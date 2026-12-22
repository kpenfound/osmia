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
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) handInDirect(key string) string {
	f.t.Helper()
	handed := f.post("/handin", flow.HandIn{Key: key, Projects: []string{f.project}, Brief: "# Resumable uploads\n\nUploads should survive a dropped connection.", Direct: true}, http.StatusAccepted)
	return handed["workstreams"].([]any)[0].(string)
}

type directOutcome struct {
	approval               flow.DirectApproval
	text, summary, finding string
}

func (want directOutcome) manager(t *testing.T, req turns.Request) (string, error) {
	for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
		switch m[2] {
		case "work-stuck", "unit-stuck":
			call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Only the owner can approve.", "recommendation": "Accept it.", "option": "move:approved"}})
		case "checks-missing":
			call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "No statuses.", "recommendation": "Continue.", "option": "continue"}})
		case "final-outcome":
			status, err := os.ReadFile(filepath.Join(req.View, "status.md"))
			if err != nil || !strings.Contains(string(status), want.text) {
				t.Errorf("manager status: %s, %v", status, err)
			}
			want.checkText(t, req.Prompt)
			want.checkText(t, directFile(t, req, "final-review.md"))
			call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Proceed to delivery."})
		}
	}
	return "Handled.", nil
}

func directFile(t *testing.T, req turns.Request, name string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(req.View, "w_*", name))
	if err != nil || len(files) != 1 {
		t.Errorf("expected one %s: %v, %v", name, files, err)
		return ""
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Error(err)
	}
	return string(data)
}

func (want directOutcome) checkText(t *testing.T, text string) {
	t.Helper()
	for _, part := range []string{want.text, want.summary, want.finding} {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in delivery account: %s", part, text)
		}
	}
	if want.approval == flow.OwnerWithoutReview {
		for _, claim := range []string{"Final review 1", "found it ready", "It has no findings", "only review", "Missing upload ID."} {
			if strings.Contains(text, claim) {
				t.Errorf("unreviewed delivery includes %q: %s", claim, text)
			}
		}
	}
}

func (want directOutcome) delivery(f *factory) store.Decision {
	t := f.t
	t.Helper()
	d := f.card("deliver")
	want.checkText(t, d.Question+"\n"+d.Detail)
	board := f.board()
	ws, err := flow.Workstream(findSubject(board, d.Subject))
	if err != nil || ws.Review == nil || ws.PullRequest == nil {
		t.Fatalf("delivery record: %+v, %v", ws, err)
	}
	u, _ := subject(board, "unit", "")
	var data feature.UnitData
	if err := u.Decode(&data); err != nil {
		t.Fatal(err)
	}
	r := ws.Review
	if r.Candidate == "" || r.Candidate != data.Candidate || r.Commit != ws.PullRequest.Reviewed || r.Approval != want.approval || r.Summary != want.summary {
		t.Fatalf("approval for %s: %+v", data.Candidate, r)
	}
	if want.finding == "" && len(r.Findings) != 0 || want.finding != "" && (len(r.Findings) != 1 || r.Findings[0].What != want.finding) {
		t.Errorf("open findings: %+v", r.Findings)
	}
	if want.approval == flow.OwnerWithoutReview && (ws.Reviews != 0 || r.Number != 0) {
		t.Errorf("counted owner approval as a review: %+v", ws)
	}
	return d
}

func TestADesignSessionsBriefIsBuiltStraightFromItWithOneReview(t *testing.T) {
	f := newFactory(t, reviewSkills)
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	want := directOutcome{approval: flow.Satisfactory, text: "The reviewer found the landed candidate satisfactory", summary: "The upload resumes."}
	f.agents.on("manage", want.manager)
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

	deliver := want.delivery(f)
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
	if deliver.Subject != workstream || !strings.Contains(deliver.Question, want.text) {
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
	want := directOutcome{approval: flow.OwnerWithoutReview, text: "The owner approved the landed candidate without a review"}
	f.agents.on("manage", want.manager)
	f.handInDirect("uploads-unreviewed")
	f.answer(f.card("work-stuck"), "move:approved", "Approve without review.")
	deliver := want.delivery(f)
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

func reportUploadFinding(t *testing.T, req turns.Request) (string, error) {
	call(t, req, "verdict", map[string]any{"decision": "findings", "summary": "Checked upload identity.", "title": "Resume by ID", "body": "Resume work in progress.",
		"findings": []map[string]string{{"what": "Missing upload ID.", "where": "work.txt", "action": "Name the upload."}}})
	return "Findings.", nil
}

func TestOwnerApprovesDirectWorkOverItsReviewersFindings(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.SendBacks = 0 })
	f.builders("")
	f.agents.on("review-unit", reportUploadFinding)
	want := directOutcome{flow.OwnerOverFindings, "The owner approved the landed candidate over the reviewer's open findings", "Checked upload identity.", "Missing upload ID."}
	f.agents.on("manage", want.manager)
	f.handInDirect("uploads-override")
	f.answer(f.card("unit-stuck"), "move:approved", "Accept the missing ID.")
	d := want.delivery(f)
	if pr := f.host.pull(1); pr.Title != "Resume by ID" || pr.Body != "Resume work in progress."+builderNotice {
		t.Fatalf("reviewer's description: %+v", pr)
	}
	f.answer(d, "ready", "")
	f.eventually("ready over findings", func(server.Board) bool { return !f.host.pull(1).Draft })
}

func TestDirectApprovalKeepsThePreviousCandidatesFindingsInHistory(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 0 })
	f.builders("")
	f.publishWithoutStatuses()
	var builds atomic.Int32
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		putFile(t, filepath.Join(req.View, "work.txt"), fmt.Sprintf("resume %d", builds.Add(1)))
		call(t, req, "done", map[string]string{"summary": "Checked the upload."})
		return "Done.", nil
	})
	var earlier atomic.Value
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		if builds.Load() == 1 {
			earlier.Store(git(t, "-C", req.View, "rev-parse", "osmia-reviewed"))
			return reportUploadFinding(t, req)
		}
		return "", fmt.Errorf("reviewer unavailable")
	})
	want := directOutcome{approval: flow.OwnerWithoutReview, text: "The owner approved the landed candidate without a review"}
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		if strings.Contains(req.Prompt, "(final-outcome)") {
			history := directFile(t, req, "corrections.md")
			for _, part := range []string{earlier.Load().(string), "Checked upload identity.", "Missing upload ID."} {
				if !strings.Contains(history, part) {
					t.Errorf("history missing %s: %s", part, history)
				}
			}
		}
		return want.manager(t, req)
	})
	f.handInDirect("uploads-rebuilt")
	f.answer(f.card("work-stuck"), "move:approved", "Accept the new candidate.")
	missing := f.card("checks-missing")
	if !strings.Contains(missing.Detail, "reuse the landed candidate's approval") || strings.Contains(missing.Detail, "final review") {
		t.Fatalf("continuing without CI on direct work: %+v", missing)
	}
	f.post("/decisions/"+missing.ID+"/answer", server.AnswerRequest{Option: "rerun"}, http.StatusConflict)
	if !strings.Contains(missing.Detail, "cannot request a rerun") {
		t.Errorf("the card should explain why rerun is unavailable: %s", missing.Detail)
	}
	f.answer(missing, "continue", "")
	d := want.delivery(f)
	ws, _ := flow.Workstream(findSubject(f.board(), d.Subject))
	if ws.Review.Candidate == earlier.Load() || !ws.Review.Unchecked || ws.Review.Commit == ws.PullRequest.Pushed || strings.Contains(d.Detail, "Checked upload identity.") {
		t.Fatalf("wrong evidence after a rebuild: %+v, %s", ws.Review, d.Detail)
	}
	if pr := f.host.pull(1); pr.Title != "Resumable uploads" || pr.Body != `This branch contains 1 commit for "Resumable uploads".`+builderNotice {
		t.Fatalf("draft after a rebuild: %+v", pr)
	}
	f.answer(d, "ready", "")
	f.eventually("ready after the rebuild", func(server.Board) bool { return !f.host.pull(1).Draft })
}

func TestRestartRefreshesTheOpenDirectChoiceAndKeepsTheAnsweredLabel(t *testing.T) {
	f := newFactory(t, nil)
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	f.agents.on("manage", passReviewDecision)
	ws := f.handInDirect("repeat-approval")
	legacyChoice := func() store.Decision {
		t.Helper()
		d := f.card("final-outcome")
		if len(d.Options) != 3 || d.Options[2].Name != "review" {
			t.Fatalf("delivery options: %+v", d.Options)
		}
		d.Options[2].Label = "Review again"
		if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error { return tx.SaveDecision(d) }); err != nil {
			t.Fatal(err)
		}
		return d
	}
	f.answer(legacyChoice(), "review", "Check CI again.")
	pending := legacyChoice()
	f.stop()
	f.start(journeyConfig(nil))
	d := f.card("final-outcome")
	if d.ID != pending.ID || len(d.Options) != 3 || !strings.Contains(d.Options[2].Label, "Direct work reuses its approval") {
		t.Fatalf("pending choice after restart: %+v", d)
	}
	pending.Options[2].Label = d.Options[2].Label
	if !slices.Equal(pending.Options, d.Options) {
		t.Fatalf("delivery options changed on restart: %+v", d.Options)
	}
	history := string(f.request(http.MethodGet, "/history/"+ws+"?kind=decision-answered", nil, http.StatusOK))
	if !strings.Contains(history, `"label":"Review again"`) {
		t.Fatalf("answered choice after restart: %s", history)
	}
}

func TestDirectDeliveryRoundsLeaveUnreviewedWorkWithTheOwner(t *testing.T) {
	f, ws := reviseDirectApproval(t, 3)
	checkRevisedOutcome(t, f, ws)
}

func reviseDirectApproval(t *testing.T, count int32) (*factory, string) {
	t.Helper()
	f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 0 })
	f.builders("")
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		return "", fmt.Errorf("reviewer unavailable")
	})
	var rounds atomic.Int32
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			if m[2] == "final-outcome" && rounds.Add(1) < count {
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "review", "text": "Check the new CI status."})
				continue
			}
			call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Owner decision.", "recommendation": "Proceed."}})
		}
		return "Passed.", nil
	})
	ws := f.handInDirect("approval-rounds")
	f.answer(f.card("work-stuck"), "move:approved", "Approve this candidate.")
	outcome := f.card("final-outcome")
	if rounds.Load() != count || !strings.Contains(outcome.Question, "without a review") || strings.Contains(outcome.Question, "final reviews") ||
		count > 2 && slices.ContainsFunc(outcome.Options, func(o store.Option) bool { return o.Needs != "owner" }) {
		t.Fatalf("delivery decision %d: %+v", count, outcome)
	}
	if len(outcome.Options) != 3 || outcome.Options[2].Name != "review" || !strings.Contains(outcome.Options[2].Label, "Direct work reuses its approval") {
		t.Fatalf("repeating direct delivery: %+v", outcome.Options)
	}
	data, err := flow.Workstream(findSubject(f.board(), ws))
	if err != nil || data.Reviews != 0 || len(f.agents.turnsOf("review-unit")) != 1 || len(f.agents.turnsOf("review-final")) != 0 {
		t.Fatalf("review count after %d approvals: %+v, %v", count, data, err)
	}
	brief := f.document(ws, "spec.md")
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Prompt, "The owner approved the landed candidate without a review") || strings.Contains(req.Prompt, "last final review") || strings.Contains(req.Prompt, "It has no findings") {
			t.Errorf("revision after owner approval: %s", req.Prompt)
		}
		f.request(http.MethodPut, "/pause", nil, http.StatusOK)
		revised := plan(unitPlan("work", 1, "work.txt"), unitPlan("progress", 1, "progress.txt", "work"))
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": brief, "plan.json": revised}, "reply": "Added progress.", "title": "Report progress"})
		return "Revised.", nil
	})
	f.answer(outcome, "revise", "Report progress.")
	f.eventually("revision applied", func(b server.Board) bool { r, _ := subject(b, "revision", ""); return r.State == "applied" })
	return f, ws
}

func checkRevisedOutcome(t *testing.T, f *factory, ws string) {
	t.Helper()
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	outcome := f.card("final-outcome")
	if !strings.Contains(outcome.Question, "Final review 1 of") || slices.ContainsFunc(outcome.Options, func(o store.Option) bool { return o.Needs != "owner" }) {
		t.Fatalf("first branch review after direct delivery rounds: %+v", outcome)
	}
	data, err := flow.Workstream(findSubject(f.board(), ws))
	if err != nil || data.Direct || data.Reviews != 1 || data.Review.Number != 1 || data.Review.Approval != "" {
		t.Fatalf("branch review: %+v, %v", data, err)
	}
}

func TestRestartDuringARebuildDistinguishesDirectApprovalFromBranchReview(t *testing.T) {
	f, ws := reviseDirectApproval(t, 2)
	work, _ := subject(f.board(), "unit", "work")
	var unit feature.UnitData
	if err := work.Decode(&unit); err != nil {
		t.Fatal(err)
	}
	unit.ApprovalCandidate = ""
	if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.SetData(work, unit); err != nil {
			return err
		}
		s, err := tx.Reader().Subject(ws)
		if err != nil {
			return err
		}
		data, err := flow.Workstream(s)
		if err != nil {
			return err
		}
		data.DeliveryRounds, data.Reviews = 0, 2
		data.Review = &flow.FinalReview{Commit: data.Review.Commit, Number: 2, Summary: "Approved without review."}
		_, err = tx.SetData(s, data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.start(journeyConfig(nil))
	data, err := flow.Workstream(findSubject(f.board(), ws))
	if err != nil || data.Direct || data.Reviews != 0 || data.Review.Approval != flow.ApprovalUnspecified || data.Review.Candidate != unit.Candidate ||
		data.Review.Summary != "" || data.UnattributedReview == nil || data.UnattributedReview.Summary != "Approved without review." {
		t.Fatalf("retained direct approval: %+v, %v", data.Review, err)
	}
	checkRevisedOutcome(t, f, ws)
}

func TestRestartKeepsTheBranchReviewAfterDirectApproval(t *testing.T) {
	f, ws := reviseDirectApproval(t, 2)
	checkRevisedOutcome(t, f, ws)
	before := findSubject(f.board(), ws)
	data, err := flow.Workstream(before)
	if err != nil {
		t.Fatal(err)
	}
	commit := data.Review.Commit
	data.DeliveryRounds, data.Reviews, data.Review.Number = 0, 3, 3
	if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
		reviews, err := tx.Reader().CompletedTurns(ws)
		if err != nil {
			return err
		}
		for _, turn := range reviews {
			if turn.Type == "review-final" {
				turn.Cause = "review-3"
				if err := tx.SaveTurn(turn, store.TurnDone); err != nil {
					return err
				}
			}
		}
		_, err = tx.SetData(before, data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.start(journeyConfig(nil))
	data, err = flow.Workstream(findSubject(f.board(), ws))
	if err != nil || data.Reviews != 1 || data.Review.Number != 1 || data.Review.Approval != "" || data.Review.Commit != commit ||
		data.Review.Summary != "Uploads resume and duplicates are dropped." {
		t.Fatalf("restored branch review: %+v, %v", data.Review, err)
	}
	outcome := f.card("final-outcome")
	if !strings.Contains(outcome.Question, "Final review 1 of") || !strings.Contains(outcome.Detail, data.Review.Summary) {
		t.Fatalf("branch review after restart: %+v", outcome)
	}
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		return directFile(t, req, "corrections.md"), nil
	})
	if history := f.say(before.Workgroup, "What did the reviewer find?"); !strings.Contains(history, "Final review 1: "+data.Review.Summary) {
		t.Fatalf("history after restart: %s", history)
	}
}

func TestDirectDeliveryOnRestartDistinguishesUnattributedEvidence(t *testing.T) {
	f := checkoutProject(t)
	unit := f.candidate()
	unit.Approval = "owner"
	unit.Notes = []string{"Allow partial uploads."}
	unit.Open = []flow.Finding{{What: "Missing upload ID.", Action: "Name the upload."}}
	unit.Verdict = &feature.Verdict{Candidate: f.base, Decision: "findings", Summary: "Checked upload identity.", Findings: unit.Open}
	f.seed("assembled", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		ws.Direct, ws.Reviews = true, 1
		ws.PullRequest = &flow.PullRequest{Number: 1, Base: f.base, Reviewed: unit.Candidate, Pushed: unit.Candidate}
		ws.Review = &flow.FinalReview{Commit: f.base, Number: 1, Summary: unit.Verdict.Summary, Findings: unit.Open, Unchecked: true}
		unit.Merged = ws.Head
		_, err := tx.Create(store.Subject{ID: "u_resume", Name: "resume", Kind: "unit", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "merged"}, unit)
		if err != nil {
			return err
		}
		_, err = tx.OpenDecision(store.Decision{ID: "d_deliver", Subject: "w_widgets", Project: f.project, Workstream: "w_widgets", Workgroup: "g_widgets",
			Kind: "deliver", Question: "Its review found it ready.", Detail: unit.Verdict.Summary, Answerer: "owner", Options: []store.Option{{Name: "ready", Needs: "owner"}}})
		return err
	})
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	f.stop()
	f.start(journeyConfig(nil))
	d := f.card("deliver")
	if d.ID != "d_deliver" || !strings.Contains(d.Question, "does not establish") || strings.Contains(d.Detail, unit.Verdict.Summary) || strings.Contains(d.Detail, unit.Open[0].What) {
		t.Fatalf("restored decision: %+v", d)
	}
	board := f.board()
	ws, err := flow.Workstream(findSubject(board, d.Subject))
	if err != nil || ws.Review == nil || ws.Review.Commit != f.base || !ws.Review.Unchecked || ws.Reviews != 0 || ws.Review.Summary != "" || len(ws.Review.Findings) != 0 ||
		ws.UnattributedReview == nil || ws.UnattributedReview.Summary != unit.Verdict.Summary {
		t.Fatalf("restored delivery: %+v, %v", ws, err)
	}
	var stored feature.UnitData
	if err := findSubject(board, "u_resume").Decode(&stored); err != nil || stored.Verdict == nil || stored.Verdict.Candidate != f.base || !slices.Equal(stored.Notes, unit.Notes) || len(stored.Open) != 1 {
		t.Fatalf("unit evidence: %+v, %v", stored, err)
	}
	refusal := f.request(http.MethodPost, "/decisions/"+d.ID+"/answer", server.AnswerRequest{Option: "ready"}, http.StatusConflict)
	if !strings.Contains(string(refusal), "branch changed") {
		t.Fatalf("approval for another commit: %s", refusal)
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
	want := directOutcome{flow.ReviewLimit, "reached the review limit", "Read the file.", "The file does not name the upload."}
	f.agents.on("manage", want.manager)
	f.handInDirect("uploads-capped")

	deliver := want.delivery(f)
	if builds.Load() != 2 || reviews.Load() != 2 {
		t.Fatalf("%d builds and %d reviews, want the unit to land after its second review", builds.Load(), reviews.Load())
	}
	if !strings.Contains(last, "This is the unit's last review") {
		t.Errorf("the reviewer of the last review was not told it is the last:\n%s", last)
	}
	if !strings.Contains(deliver.Question, "left 1 finding open") || !strings.Contains(deliver.Detail, "The file does not name the upload.") {
		t.Fatalf("the delivery decision does not carry the finding the unit landed with: %q\n%s", deliver.Question, deliver.Detail)
	}
	if unit, _ := subject(f.board(), "unit", "work"); unit.State != "merged" {
		t.Fatalf("the unit that used its reviews is %s", unit.State)
	}
	f.answer(deliver, "ready", "")
	f.eventually("ready at the review limit", func(server.Board) bool { return !f.host.pull(1).Draft })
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
