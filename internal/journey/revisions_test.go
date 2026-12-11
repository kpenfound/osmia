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

func offersRedraftToTheOwnerOnly(d store.Decision) bool {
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

func TestTheOwnerRedraftsASpecRevisionAgainstTheCommitteesObjectionsAndApprovesTheRedraft(t *testing.T) {
	scripted := &jev{picks: map[string]pick{"intent-revision": {"redraft", 0.99}}}
	f := newFactoryWith(t, scripted, nil)
	units := plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt"))
	f.builders(units)
	release := make(chan struct{})
	var drafts atomic.Int32
	f.agents.on("draft-revision", func(t *testing.T, req turns.Request) (string, error) {
		if drafts.Add(1) == 1 {
			call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": restartSpec, "plan.json": units}, "reply": "Added restarts to the spec."})
			return "Drafted.", nil
		}
		<-release
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": redraftSpec, "plan.json": units}, "reply": "1. Named the server's restarts."})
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
	if !offersRedraftToTheOwnerOnly(proposed) {
		t.Fatalf("the intent-revision card does not offer Redraft with optional text to the owner alone: %+v", proposed.Options)
	}
	if len(proposed.Passed) != 1 || proposed.Passed[0].By != "jev" {
		t.Fatalf("the intent-revision card reached the owner passed by %+v, want Jev's pass", proposed.Passed)
	}
	if !strings.Contains(proposed.Detail, vagueRestart) {
		t.Fatalf("the intent-revision card does not show the committee's objection:\n%s", proposed.Detail)
	}
	if looked := string(f.request(http.MethodGet, "/history/"+revision+"?kind=jev", nil, http.StatusOK)); !strings.Contains(looked, `"outcome":"unoffered"`) {
		t.Fatalf("Jev's pick of Redraft on the intent revision was not refused as an option it is not offered:\n%s", looked)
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
		call(t, req, "submit_draft", map[string]any{"documents": documents, "reply": reply})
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
	if !offersRedraftToTheOwnerOnly(proposed) || proposed.Recommended != "redraft" {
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
