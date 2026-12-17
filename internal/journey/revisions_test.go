package journey

import (
	"encoding/json"
	"maps"
	"net/http"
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
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type workstreamSnapshot struct {
	State     string
	Pins      map[string]int
	Documents map[string]int
	Units     map[string]unitSnapshot
}

type unitSnapshot struct {
	State string
	Data  string
}

func (f *factory) snapshot(workstream string) workstreamSnapshot {
	f.t.Helper()
	b := f.board()
	ws, ok := subjectByID(b, workstream)
	if !ok {
		f.t.Fatalf("no workstream %s on the board", workstream)
	}
	var data flow.WorkstreamData
	if err := json.Unmarshal(ws.Data, &data); err != nil {
		f.t.Fatal(err)
	}
	out := workstreamSnapshot{State: ws.State, Pins: map[string]int{}, Documents: map[string]int{}, Units: map[string]unitSnapshot{}}
	if data.Seal != nil {
		maps.Copy(out.Pins, data.Seal.Pins)
	}
	for _, scope := range []string{workstream, ws.Project} {
		var docs server.Documents
		if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+scope, nil, http.StatusOK), &docs); err != nil {
			f.t.Fatal(err)
		}
		for _, d := range docs.Documents {
			out.Documents[scope+"/"+d.Path] = d.Revision
		}
	}
	for _, s := range b.Subjects {
		if s.Kind == "unit" && s.Workstream == workstream {
			out.Units[s.ID] = unitSnapshot{State: s.State, Data: string(s.Data)}
		}
	}
	return out
}

func subjectByID(b server.Board, id string) (store.Subject, bool) {
	for _, s := range b.Subjects {
		if s.ID == id {
			return s, true
		}
	}
	return store.Subject{}, false
}

func (s workstreamSnapshot) same(o workstreamSnapshot) bool {
	return s.State == o.State && maps.Equal(s.Pins, o.Pins) && maps.Equal(s.Documents, o.Documents) && maps.Equal(s.Units, o.Units)
}

func (f *factory) document(scope, path string) string {
	f.t.Helper()
	var d store.Document
	if err := json.Unmarshal(f.request(http.MethodGet, "/documents/"+scope+"/"+path, nil, http.StatusOK), &d); err != nil {
		f.t.Fatal(err)
	}
	return d.Content
}

func (f *factory) reviseCharter(contents ...string) {
	f.t.Helper()
	for i, content := range contents {
		f.request(http.MethodPut, "/documents/"+f.project+"/charter.md", server.DocumentRequest{Content: content, Revision: i}, http.StatusOK)
	}
}

func (f *factory) laterCardOfKind(kind string, earlier store.Decision) store.Decision {
	f.t.Helper()
	var next store.Decision
	f.eventually("another "+kind+" card", func(server.Board) bool {
		for _, d := range f.inbox() {
			if d.Kind == kind && d.ID != earlier.ID {
				next = d
				return true
			}
		}
		return false
	})
	return next
}

func offersRedraftWithOwnerAuthority(d store.Decision) bool {
	for _, o := range d.Options {
		if o.Name == "redraft" {
			return o.Needs == "owner" && o.Text && o.Optional
		}
	}
	return false
}

var ownersRevision = regexp.MustCompile("- `(d_[a-z0-9]+)` \\(intent-revision\\) on revision `(r_[a-z0-9]+)`")

const (
	firstCharter = "# Widgets\n\nWidgets stores uploads.\n"
	charter      = "# Widgets\n\nWidgets stores uploads and serves them back.\n"
	restartSpec  = "# Resumable uploads\n\nUploads continue after a dropped connection or a restart.\n\n## Acceptance criteria\n\n1. An interrupted upload resumes from the last acknowledged chunk.\n2. A chunk sent twice is stored once.\n"
	redraftSpec  = "# Resumable uploads\n\nUploads continue after a dropped connection or a restart of the server.\n\n## Acceptance criteria\n\n1. An interrupted upload resumes from the last acknowledged chunk.\n2. A chunk sent twice is stored once.\n"
	vagueRestart = "A restart is not defined."
	clientGap    = "A restart of the client is not covered."
)

var restartChanges = []map[string]string{{"change": "Uploads also continue after a restart.", "basis": "owner", "cites": "Say that uploads also survive a restart."}}

func TestTheOwnerRedraftsASpecRevisionAgainstTheCommitteesObjectionsAndApprovesTheRedraft(t *testing.T) {
	scripted := &jev{picks: map[string]pick{"intent-revision": {"reject", 0.99}}}
	f := newFactoryWith(t, scripted, nil)
	units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))
	f.builders(units)
	release := make(chan struct{})
	var drafts atomic.Int32
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		if drafts.Add(1) == 1 {
			call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": restartSpec, "plan.json": units}, "reply": "Added restarts to the spec.", "title": "Say that uploads survive a restart", "changes": restartChanges})
			return "Drafted.", nil
		}
		<-release
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": redraftSpec, "plan.json": units}, "reply": "1. Named the server's restarts.", "title": "Say that uploads survive a restart of the server", "changes": restartChanges})
		return "Redrafted.", nil
	})
	var debates atomic.Int32
	f.agents.on("debate-revision", func(t *testing.T, req turns.Request) (string, error) {
		objection := map[string]string{"what": vagueRestart, "cites": "spec.md, first paragraph", "change": "Say which restarts are meant."}
		if debates.Add(1) > 1 {
			objection = map[string]string{"what": clientGap, "cites": "spec.md, first paragraph", "change": "Say what a restarted client does."}
		}
		call(t, req, "object", map[string]any{"objections": []map[string]string{objection}})
		return "Objected.", nil
	})
	var mu sync.Mutex
	var managerRefusals []string
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			case "intent-revision":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "It changes the spec.", "recommendation": "The owner asked for restarts to be covered. Approve.", "option": "approve"}})
			}
		}
		if m := ownersRevision.FindStringSubmatch(req.Prompt); m != nil && strings.Contains(req.Prompt, "Send the revision back.") {
			answered := call(t, req, "answer", map[string]string{"decision": m[1], "option": "redraft", "text": "Name the restarts."})
			moved := call(t, req, "transition", map[string]string{"subject": m[2], "to": "drafting", "note": "Name the restarts."})
			mu.Lock()
			managerRefusals = append(managerRefusals, answered, moved)
			mu.Unlock()
		}
		return "Handled.", nil
	})
	f.reviseCharter(firstCharter, charter)
	group, ws := f.handIn("uploads-intent-redraft")
	f.answer(f.card("ratify"), "ratify", "")
	firstDeliver := f.card("deliver")
	revision := f.post("/workstreams/"+ws+"/revise", server.ReviseRequest{Reason: "Say that uploads also survive a restart."}, http.StatusAccepted)["id"].(string)

	proposed := f.card("intent-revision")
	if !offersRedraftWithOwnerAuthority(proposed) {
		t.Fatalf("the intent-revision card does not offer Redraft with optional text to the owner: %+v", proposed.Options)
	}
	if len(proposed.Passed) != 2 || proposed.Passed[0].By != "jev" || proposed.Passed[1].By != "manager" {
		t.Fatalf("the intent-revision card reached the owner passed by %+v, want Jev then the manager", proposed.Passed)
	}
	if !strings.Contains(proposed.Detail, vagueRestart) {
		t.Fatalf("the intent-revision card does not show the committee's objection:\n%s", proposed.Detail)
	}
	if looked := string(f.request(http.MethodGet, "/history/"+revision+"?kind=jev", nil, http.StatusOK)); !strings.Contains(looked, `"outcome":"unoffered"`) {
		t.Fatalf("Jev's pick of Reject on the intent revision was not refused as an option it is not offered:\n%s", looked)
	}

	f.post("/workgroups/"+group+"/message", server.MessageRequest{Text: "Send the revision back."}, http.StatusAccepted)
	f.eventually("the manager tried to redraft the revision", func(server.Board) bool {
		mu.Lock()
		defer mu.Unlock()
		return len(managerRefusals) == 2
	})
	mu.Lock()
	for _, out := range managerRefusals {
		if !strings.HasPrefix(out, "Refused: ") {
			t.Errorf("the manager's attempt to redraft the intent revision was answered %q", out)
		}
	}
	mu.Unlock()

	before := f.snapshot(ws)
	if before.Documents[f.project+"/charter.md"] != 2 {
		t.Fatalf("the snapshot before the redraft holds documents %v, want the project's charter at revision 2", before.Documents)
	}
	f.answer(proposed, "redraft", "Name the restarts you mean.")
	f.eventually("the redraft turn running", func(b server.Board) bool {
		r, _ := subject(b, "revision", "")
		return r.State == "drafting" && drafts.Load() == 2
	})
	if after := f.snapshot(ws); !after.same(before) {
		t.Fatalf("a redraft changed the workstream:\nbefore %+v\nafter  %+v", before, after)
	}
	close(release)

	redrafts := f.agents.turnsOf("draft-revision")
	prompt := redrafts[len(redrafts)-1].Prompt
	for _, want := range []string{
		"## What this turn is for\n\nName the restarts you mean.",
		"1. (committee-1) " + vagueRestart + " Cites: spec.md, first paragraph. Asked change: Say which restarts are meant.",
		"## Proposed spec.md\n\n" + strings.TrimSpace(restartSpec),
		"Added restarts to the spec.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the redraft prompt lacks %q:\n%s", want, prompt)
		}
	}

	redrafted := f.laterCardOfKind("intent-revision", proposed)
	if debates.Load() != 2 {
		t.Fatalf("%d committee turns on the revision, want the redraft debated again", debates.Load())
	}
	if !strings.Contains(redrafted.Detail, clientGap) || strings.Contains(redrafted.Detail, vagueRestart) || !strings.Contains(redrafted.Detail, "1. Named the server's restarts.") {
		t.Fatalf("the card after the redraft does not show only the new draft's objections with its account:\n%s", redrafted.Detail)
	}
	f.answer(redrafted, "approve", "")
	if got := f.document(ws, "spec.md"); got != redraftSpec {
		t.Fatalf("the approved spec is %q, want the redrafted one", got)
	}
	f.laterCardOfKind("deliver", firstDeliver)
}

func TestTheOwnerAloneRedraftsAPlanRevisionThatJevAndTheManagerCannot(t *testing.T) {
	scripted := &jev{picks: map[string]pick{"revision": {"redraft", 0.99}}}
	f := newFactoryWith(t, scripted, nil)
	units := []map[string]any{unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")}
	f.builders(plan(units...))
	withCleanup := plan(append(units, unitPlan("cleanup", 2, "cleanup.txt"))...)
	withProgress := plan(append(units, unitPlan("progress", 1, "progress.txt"))...)
	release := make(chan struct{})
	var drafts atomic.Int32
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		documents := map[string]string{"spec.md": spec, "plan.json": withCleanup}
		reply := "Added a cleanup unit."
		if drafts.Add(1) > 1 {
			<-release
			documents["plan.json"], reply = withProgress, "Added a progress unit instead."
		}
		call(t, req, "submit_draft", map[string]any{"documents": documents, "reply": reply, "title": "Add a unit for the remaining work"})
		return "Drafted.", nil
	})
	var revisions atomic.Int32
	seen := make(chan struct{})
	var mu sync.Mutex
	var refusals []string
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			case "revision":
				if revisions.Add(1) > 1 {
					<-seen
					call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve", "text": "It adds one unit."})
					continue
				}
				revision := regexp.MustCompile("### Decision `" + m[1] + "` \\(revision\\) on revision `(r_[a-z0-9]+)`").FindStringSubmatch(req.Prompt)[1]
				answered := call(t, req, "answer", map[string]string{"decision": m[1], "option": "redraft", "text": "Rename the unit."})
				moved := call(t, req, "transition", map[string]string{"subject": revision, "to": "drafting", "note": "Rename the unit."})
				mu.Lock()
				refusals = append(refusals, answered, moved)
				mu.Unlock()
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The unit is misnamed.", "recommendation": "Redraft it as a progress unit.", "option": "redraft"}})
			}
		}
		return "Handled.", nil
	})
	f.reviseCharter(firstCharter, charter)
	_, ws := f.handIn("uploads-plan-redraft")
	f.answer(f.card("ratify"), "ratify", "")
	firstDeliver := f.card("deliver")
	revision := f.post("/workstreams/"+ws+"/revise", server.ReviseRequest{Reason: "Add a unit for the remaining work."}, http.StatusAccepted)["id"].(string)

	proposed := f.card("revision")
	if !offersRedraftWithOwnerAuthority(proposed) || proposed.Recommended != "redraft" {
		t.Fatalf("the revision card offers %+v and recommends %q, want Redraft for the owner alone, recommended", proposed.Options, proposed.Recommended)
	}
	if len(proposed.Passed) != 2 || proposed.Passed[0].By != "jev" || proposed.Passed[1].By != "manager" {
		t.Fatalf("the revision card reached the owner passed by %+v, want Jev then the manager", proposed.Passed)
	}
	if looked := string(f.request(http.MethodGet, "/history/"+revision+"?kind=jev", nil, http.StatusOK)); !strings.Contains(looked, `"outcome":"unoffered"`) {
		t.Fatalf("Jev's pick of Redraft on the plan revision was not refused as an option it is not offered:\n%s", looked)
	}
	mu.Lock()
	refused := slices.Clone(refusals)
	mu.Unlock()
	if len(refused) != 2 || !strings.Contains(refused[0], `option "redraft" of the revision decision is the owner's to pick`) || !strings.Contains(refused[1], "moving a revision from proposed to drafting is not open to the manager") {
		t.Fatalf("the manager's redraft and move to drafting were answered %q", refused)
	}

	before := f.snapshot(ws)
	if before.Documents[f.project+"/charter.md"] != 2 {
		t.Fatalf("the snapshot before the redraft holds documents %v, want the project's charter at revision 2", before.Documents)
	}
	f.answer(proposed, "redraft", "Call the new unit progress.")
	f.eventually("the redraft turn running", func(b server.Board) bool {
		r, _ := subjectByID(b, revision)
		return r.State == "drafting" && drafts.Load() == 2
	})
	if after := f.snapshot(ws); !after.same(before) {
		t.Fatalf("a redraft changed the workstream:\nbefore %+v\nafter  %+v", before, after)
	}
	close(release)

	var replacement store.Decision
	f.eventually("the redrafted revision proposed", func(b server.Board) bool {
		for _, d := range b.Decisions {
			if d.Kind == "revision" && d.ID != proposed.ID {
				replacement = d
				return true
			}
		}
		return false
	})
	close(seen)
	if strings.Contains(replacement.Detail, "The committee objected") || strings.Contains(replacement.Detail, "(committee-") || !strings.Contains(replacement.Detail, "Added a progress unit instead.") {
		t.Fatalf("the revision card after the redraft shows committee objections or lacks the new account:\n%s", replacement.Detail)
	}
	f.laterCardOfKind("deliver", firstDeliver)
	if revisions.Load() != 2 {
		t.Fatalf("the manager saw %d revision decisions, want the redraft proposed again", revisions.Load())
	}
	if debated := len(f.agents.turnsOf("debate-revision")); debated != 0 {
		t.Fatalf("%d committee turns on a plan-only revision", debated)
	}
	redrafts := f.agents.turnsOf("draft-revision")
	prompt := redrafts[len(redrafts)-1].Prompt
	for _, want := range []string{"## What this turn is for\n\nCall the new unit progress.", "## Proposed plan.json\n\n" + withCleanup, "Added a cleanup unit."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the redraft prompt lacks %q:\n%s", want, prompt)
		}
	}
	if got := f.document(ws, "plan.json"); got != withProgress {
		t.Fatalf("the approved plan is %q, want the redrafted one", got)
	}
	if _, ok := unitOf(f.board(), ws, "cleanup"); ok {
		t.Fatal("the unit of the draft that was sent back was added")
	}
	if built, _ := unitOf(f.board(), ws, "progress"); built.State != "merged" {
		t.Fatalf("the redrafted plan's unit is %q, want merged", built.State)
	}
}

const revisionTitle = "接続の切断で中断したアップロードを再開するときは、最後に受信を確認したチャンクまでのデータを保持し、受信途中のチャンクだけを破棄してその先頭から送信を再開し、破棄するチャンクの上限を四メビバイトとする"

const revisionBrief = "## The workgroup's brief\n\n# Resumable uploads\n\nUploads should survive a dropped connection."

func (f *factory) checkRevisionDraft(opener string) {
	f.t.Helper()
	drafts := f.agents.turnsOf("draft-revision")
	if len(drafts) != 1 {
		f.t.Fatalf("got %d revision drafts, want one", len(drafts))
	}
	for _, want := range []string{revisionBrief, "The " + opener + " opened this revision"} {
		if !strings.Contains(drafts[0].Prompt, want) {
			f.t.Fatalf("the draft-revision task lacks %q:\n%s", want, drafts[0].Prompt)
		}
	}
}

var revisionOnDecision = regexp.MustCompile("\\(intent-revision\\) on revision `(r_[a-z0-9]+)`")

func (f *factory) specRevision() {
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		board := f.board()
		revision, _ := subjectByID(board, req.Turn.Subject)
		workstream, _ := subjectByID(board, req.Turn.Workstream)
		if want := "Revision of " + workstream.Name; revision.Name != want {
			t.Errorf("before its first draft the revision was named %q, want %q", revision.Name, want)
		}
		documents := map[string]string{
			"spec.md":   strings.Replace(spec, "from the last acknowledged chunk", "from the last acknowledged chunk, discarding a partial one of at most 4 MiB", 1),
			"plan.json": plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")),
		}
		reply := "Criterion 1 now discards a partial chunk."
		if untitled := call(t, req, "submit_draft", map[string]any{"documents": documents, "reply": reply}); !strings.Contains(untitled, "the draft needs a title") {
			t.Errorf("a draft without a title was answered %q", untitled)
		}
		if long := call(t, req, "submit_draft", map[string]any{"documents": documents, "reply": reply, "title": strings.Repeat("é", 121)}); !strings.Contains(long, "at most 120 characters") {
			t.Errorf("a title of 121 characters was answered %q", long)
		}
		if unlisted := call(t, req, "submit_draft", map[string]any{"documents": documents, "reply": reply, "title": revisionTitle}); !strings.Contains(unlisted, "the list of spec changes is missing") {
			t.Errorf("a draft that changes the spec without its list of changes was answered %q", unlisted)
		}
		call(t, req, "submit_draft", map[string]any{"documents": documents, "reply": reply, "title": revisionTitle, "changes": []map[string]string{
			{"change": "Criterion 1 discards a partial chunk.", "basis": "brief", "cites": "Uploads should survive a dropped connection."},
			{"change": "Criterion 1 caps a partial chunk at 4 MiB.", "basis": "neither"},
		}})
		return "Revised.", nil
	})
	f.agents.on("debate-revision", func(t *testing.T, req turns.Request) (string, error) {
		if strings.HasSuffix(req.Turn.Thread, "/committee-2") {
			call(t, req, "concede", map[string]string{"reason": "Discarding partial chunks fits the brief."})
			return "Conceded.", nil
		}
		call(t, req, "object", map[string]any{"objections": []map[string]any{{"what": "The 4 MiB cap is a limit the brief never asked for.", "cites": "The brief: uploads should survive a dropped connection.", "change": "Drop the cap.", "brief": true}}})
		return "Objected.", nil
	})
}

func revisionNamed(b server.Board, id string) (store.Subject, flow.RevisionData) {
	for _, s := range b.Subjects {
		if s.ID == id {
			var data flow.RevisionData
			s.Decode(&data)
			return s, data
		}
	}
	return store.Subject{}, flow.RevisionData{}
}

func checkDepartures(t *testing.T, d store.Decision) {
	t.Helper()
	if len(d.Departures) != 2 || !strings.Contains(d.Departures[0], "Criterion 1 caps a partial chunk at 4 MiB. (the architect's change, resting on neither the brief nor the owner)") ||
		!strings.Contains(d.Departures[1], "The 4 MiB cap is a limit the brief never asked for. (an objection on the brief's grounds by committee-1, citing The brief: uploads should survive a dropped connection.)") {
		t.Fatalf("the intent-revision decision's departures are %q, want the change that rests on neither and the objection on the brief's grounds", d.Departures)
	}
	for _, want := range []string{"1. Criterion 1 discards a partial chunk. Rests on the brief. Cites: Uploads should survive a dropped connection.", "2. Criterion 1 caps a partial chunk at 4 MiB. A departure: rests on neither the brief nor the owner.", "An objection on the brief's grounds."} {
		if !strings.Contains(d.Detail, want) {
			t.Fatalf("the intent-revision decision's detail lacks %q:\n%s", want, d.Detail)
		}
	}
}

func TestAnOwnersSpecRevisionIsDraftedAndDebatedAgainstTheBriefAndReachesTheOwnerWithTheManagersSummaryAndItsDepartures(t *testing.T) {
	scripted := &jev{picks: map[string]pick{}}
	f := newFactoryWith(t, scripted, func(c *config.Config) { c.Shed.Committee = 2 })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.specRevision()
	const summary = "The owner asked for partial chunks to be dropped; the architect also caps them at 4 MiB, which nobody asked for. Approve without the cap."
	var refusals atomic.Value
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "The plan covers both criteria."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			case "intent-revision":
				if !strings.Contains(req.Prompt, "What departs from the brief:\n- Criterion 1 caps a partial chunk at 4 MiB.") {
					t.Errorf("the manager was not shown the revision's departures:\n%s", req.Prompt)
				}
				revision := revisionOnDecision.FindStringSubmatch(req.Prompt)[1]
				refusals.Store([]string{
					call(t, req, "answer", map[string]string{"decision": m[1], "option": "approve", "text": "Fine."}),
					call(t, req, "answer", map[string]string{"decision": m[1], "option": "reject", "text": "No."}),
					call(t, req, "transition", map[string]string{"subject": revision, "to": "applied", "note": "Fine."}),
					call(t, req, "transition", map[string]string{"subject": revision, "to": "rejected", "note": "No."}),
					call(t, req, "transition", map[string]string{"subject": revision, "to": "withdrawn", "note": "Not needed."}),
					call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "It changes the spec.", "recommendation": " "}}),
				})
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "It changes the spec.", "recommendation": summary, "option": "approve"}})
			}
		}
		return "Handled.", nil
	})
	_, workstream := f.handIn("uploads-intent")
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	opened := f.post("/workstreams/"+workstream+"/revise", server.ReviseRequest{Reason: "Drop a partial chunk when an upload resumes."}, http.StatusAccepted)
	revision := opened["id"].(string)

	card := f.card("intent-revision")
	f.checkRevisionDraft("owner")
	debates := f.agents.turnsOf("debate-revision")
	if len(debates) != 2 {
		t.Fatalf("got %d revision debates, want one for each of two committee members", len(debates))
	}
	for _, debate := range debates {
		for _, want := range []string{revisionBrief, "2. Criterion 1 caps a partial chunk at 4 MiB. A departure: rests on neither the brief nor the owner."} {
			if !strings.Contains(debate.Prompt, want) {
				t.Fatalf("the debate-revision task for %s lacks %q:\n%s", debate.Turn.Thread, want, debate.Prompt)
			}
		}
	}
	refused, _ := refusals.Load().([]string)
	if len(refused) != 6 {
		t.Fatal("the manager was never given the intent-revision decision")
	}
	for i, want := range []string{"is the owner's to pick", "is the owner's to pick", "is the owner's: every option is theirs", "is the owner's: every option is theirs", "is the owner's: every option is theirs", "a summary is needed"} {
		if !strings.HasPrefix(refused[i], "Refused: ") || !strings.Contains(refused[i], want) {
			t.Fatalf("manager attempt %d on the open intent-revision was answered %q, want a refusal saying %q", i+1, refused[i], want)
		}
	}

	if len(card.Passed) != 2 || card.Passed[0].By != "jev" || card.Passed[1].By != "manager" || card.Answerer != "owner" {
		t.Fatalf("the intent-revision reached the owner through %+v, want Jev and then the manager", card.Passed)
	}
	if card.Recommendation != summary || card.RecommendationBy != "manager" {
		t.Fatalf("the owner's card carries the summary %q by %q, want the manager's", card.Recommendation, card.RecommendationBy)
	}
	if !strings.Contains(card.Question, revisionTitle) {
		t.Fatalf("the decision's question %q does not name the revision's title", card.Question)
	}
	checkDepartures(t, card)
	s, data := revisionNamed(f.board(), revision)
	if s.Name != revisionTitle || s.State != "proposed" {
		t.Fatalf("the drafted revision is %q in %s, want %q in proposed", s.Name, s.State, revisionTitle)
	}
	if len(data.Objections) != 1 || !data.Objections[0].Brief || data.Opener != "owner" {
		t.Fatalf("the revision holds objections %+v opened by %q, want one on the brief's grounds opened by the owner", data.Objections, data.Opener)
	}

	f.answer(card, "approve", "")
	f.eventually("the revision applied", func(b server.Board) bool { return state(b, revision) == "applied" })
}

func TestADocumentDecisionTheManagerDoesNotPassReachesTheOwnerWithItsDeparturesAndNoSummary(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Budget.StallAfter = config.Duration(2 * time.Second) })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "The plan covers both criteria."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Uploads resume."})
			}
		}
		return "Left the revision.", nil
	})
	_, workstream := f.handIn("uploads-unsummarised")
	f.specRevision()
	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	f.post("/workstreams/"+workstream+"/revise", server.ReviseRequest{Reason: "Drop a partial chunk when an upload resumes."}, http.StatusAccepted)

	card := f.card("intent-revision")
	if len(card.Passed) != 1 || card.Passed[0].By != "manager" || !strings.Contains(card.Passed[0].Why, "the manager did not answer within 2s") {
		t.Fatalf("the intent-revision reached the owner through %+v, want the sweep's pass", card.Passed)
	}
	if card.Recommendation != "" || card.RecommendationBy != "" {
		t.Fatalf("the unsummarised card carries %q by %q", card.Recommendation, card.RecommendationBy)
	}
	checkDepartures(t, card)
}

func TestTheManagersRecommendationOfRatificationIsTheRatifyCardsSummaryBesideWhatRatifyingSpends(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Shed.MaxRounds = 1 })
	units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))
	f.builders(units)
	const objection = "Criterion 1 leaves partial chunks unspecified."
	const reply = "Only acknowledged chunks count, so a partial chunk must be resent."
	f.agents.on("debate", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "object", map[string]any{"objections": []map[string]string{{"what": objection, "cites": "criterion 1", "change": "Say whether partial chunks are resent."}}})
		return "Objected.", nil
	})
	f.agents.on("debate-reply", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": units}, "reply": reply})
		return "Replied.", nil
	})
	const summary = "The spec asks for resumable uploads and nothing more. Ratify it."
	var refusals atomic.Value
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			if m[2] != "shed-outcome" {
				continue
			}
			if !strings.Contains(req.Prompt, "Ratifying gives each workstream 8 hours of run time and 60.00 USD") {
				t.Errorf("the manager was not shown what ratifying spends:\n%s", req.Prompt)
			}
			refusals.Store([]string{
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend"}),
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The owner should see it.", "recommendation": ""}}),
			})
			call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": summary})
		}
		return "Handled.", nil
	})
	f.handIn("uploads-summary")

	ratify := f.card("ratify")
	refused, _ := refusals.Load().([]string)
	if len(refused) != 2 {
		t.Fatal("the manager was never given the shed-outcome decision")
	}
	for i, r := range refused {
		if !strings.HasPrefix(r, "Refused: ") || !strings.Contains(r, "a summary is needed") {
			t.Fatalf("manager attempt %d without a summary was answered %q", i+1, r)
		}
	}
	if ratify.Recommendation != summary || ratify.RecommendationBy != "manager" {
		t.Fatalf("the ratify card carries %q by %q, want the manager's summary", ratify.Recommendation, ratify.RecommendationBy)
	}
	if !strings.Contains(ratify.Detail, objection) || !strings.Contains(ratify.Detail, reply) {
		t.Fatalf("the ratify card's detail lacks the standing objection or the architect's reply:\n%s", ratify.Detail)
	}
	if !strings.Contains(ratify.Spend, "Ratifying gives each workstream 8 hours of run time and 60.00 USD") || strings.Contains(ratify.Detail, "Ratifying gives") {
		t.Fatalf("the ratify card's spend is %q and its detail %q, want what ratifying spends apart from the detail", ratify.Spend, ratify.Detail)
	}
}

func TestTheOwnersRecommendationOfRatificationWithoutWordsOpensRatifyWithoutTheManagersPassingSummary(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			if m[2] == "shed-outcome" {
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The owner should weigh it.", "recommendation": "Debate another round: the retry limit is unsettled."}})
			}
		}
		return "Handled.", nil
	})
	f.handIn("uploads-owner-recommends")

	outcome := f.card("shed-outcome")
	if outcome.RecommendationBy != "manager" {
		t.Fatalf("the shed-outcome card carries %q by %q, want the manager's summary", outcome.Recommendation, outcome.RecommendationBy)
	}
	f.answer(outcome, "recommend", "")

	ratify := f.card("ratify")
	if ratify.Recommendation != "" || ratify.RecommendationBy != "" {
		t.Fatalf("the ratify card carries %q by %q, want no summary", ratify.Recommendation, ratify.RecommendationBy)
	}
	if ratify.Spend != outcome.Spend || !strings.Contains(ratify.Spend, "Ratifying gives each workstream") || ratify.Detail != outcome.Detail {
		t.Fatalf("the ratify card's spend is %q and its detail %q, want the shed-outcome's %q and %q", ratify.Spend, ratify.Detail, outcome.Spend, outcome.Detail)
	}
}
