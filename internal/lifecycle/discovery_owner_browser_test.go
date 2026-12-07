package lifecycle_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/browsertest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBrowserDiscoveryRulingResumesAssembly(t *testing.T) {
	t.Parallel()
	p := browsertest.OpenBrowser(t)
	ctx := t.Context()
	f, _ := journey.NewMasonFixtureOn(t, config.WorkspacesGit, "masons = 1\n", intakefixture.IndependentPlan)
	j := &briefJourney{PublicationFixture: &journey.PublicationFixture{ShedFixture: f}, manager: newBriefManager()}
	base := strings.TrimSpace(fixturekit.DemoGit(t, j.Clone, "-C", j.Clone, "rev-parse", "HEAD"))
	stream, repo := journey.SeedBuild(t, j.ShedFixture, "discovery-owner", intakefixture.IndependentPlan, config.WorkspacesGit, base)
	j.Stream, j.Repository = stream, repo
	j.host(t)
	j.S.SetSole(journey.RuntimeFor(repo))
	intakefixture.WithWeb(t, j.Opts.Config.Root, "127.0.0.1:0")
	journey.MergeDirectly(t, j.ShedFixture, repo, stream, "resume", map[string]string{"internal/trace/resume.go": "package trace\n"})
	journey.SeedReview(t, j.ShedFixture, repo, stream, "dedupe", "Dedupe is ready.")
	journey.ApproveDirectly(t, j.S, repo, stream, "dedupe", "Approve dedupe.")
	land := make(chan struct{})
	releaseLand := sync.OnceFunc(func() { close(land) })
	j.Opts.Boundary = func(ctx context.Context, step string) error {
		if step == "land-committing" {
			select {
			case <-land:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	discovery := "discovery-" + strings.Repeat("a", 64)
	data, err := json.Marshal(intake.WorkDiscovery{ID: discovery, Description: "Required supplier artifact", Criterion: "spec#1", Disposition: "open"})
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: discovery, Revision: 1, Project: repo.Project(), Workstream: stream, At: fixturekit.DemoStart, Actor: intake.ServiceActor, Cause: "fixture"}
	opened := h
	opened.Schema, opened.ID = "osmia.trace.transition", discovery+"-1"
	_, err = repo.RecordDocumentsWith(ctx, []trace.Document{{Header: h, Path: "discoveries/" + discovery + ".json", Content: string(data)}}, trace.Transaction{Transition: trace.Transition{Header: opened, Subject: discovery, To: "open", Reason: "Required supplier artifact"}})
	fixturekit.Must(t, err)
	scope := intakefixture.ClaimManagerTurn(t, repo, repo.Project(), stream, j.S.Now, intakefixture.ManagerTurnInput{Turn: "status", Prompt: "Summarize progress", Cause: "fixture", Token: "status", Directory: "status", Actor: trace.Actor{Kind: "owner", ID: "local"}})
	_, err = repo.SetStatus(ctx, trace.Manager, scope, trace.StatusContent{Goal: "Ship the consumer", Note: "Units are running", Agents: []string{"The masons are building"}}, j.S.Now(), func(trace.StatusContent, []string, []trace.OwnerGate) error { return nil })
	fixturekit.Must(t, err)
	manager, err := repo.ManagerThread(stream)
	fixturekit.Must(t, err)
	j.SharedTurns().CompleteClaimedTurn(t, repo, stream, trace.Manager, manager.Turns[len(manager.Turns)-1], nil)

	const question = "Should the consumer wait for a real supplier artifact required by spec#1?"
	const conflict = "The sealed spec excludes supplier work; shipping fixtures relaxes spec#1."
	const blocked = "Consumer assembly waits for the supplier decision."
	const recommend = "Add the supplier through an owner-approved amendment to preserve spec#1."
	const decline = "Decline the discovery: explicitly accept fixture coverage for spec#1."
	const add = "Add the supplier project by amendment: wait for its real artifact."
	escalate, resolve := make(chan struct{}), make(chan struct{})
	releaseEscalation := sync.OnceFunc(func() { close(escalate) })
	releaseResolution := sync.OnceFunc(func() { close(resolve) })
	var wakes, rulings, number atomic.Int64
	call := func(ctx context.Context, tools *mcp.ClientSession, name string, in map[string]any) (map[string]any, error) {
		raw, err := fixturekit.CallTool(ctx, tools, name, in)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, err
		}
		if out["recorded"] != true {
			return nil, fmt.Errorf("%s refused: %s", name, raw)
		}
		return out, nil
	}
	j.Engine.Mu.Lock()
	j.Engine.Turns["*"] = func(ctx context.Context, req agent.Request, _ *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		var err error
		prompt := req.Prompt
		if start := strings.LastIndex(prompt, "Required decision:"); start >= 0 {
			prompt = prompt[start:]
		}
		if strings.Contains(prompt, "all units in the current sealed plan have merged") {
			wakes.Add(1)
			if !strings.Contains(prompt, discovery) {
				return nil, fmt.Errorf("wake lost discovery: %s", req.Prompt)
			}
			select {
			case <-escalate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			var out map[string]any
			out, err = call(ctx, tools, "escalate_discovery", map[string]any{"id": discovery, "question": question, "conflict": conflict, "blocked": blocked, "options": []string{add, decline}, "recommendation": recommend})
			if err == nil {
				number.Store(int64(out["number"].(float64)))
			}
		} else if strings.Contains(prompt, "The owner ruled on inbox entry") {
			rulings.Add(1)
			for _, want := range []string{discovery, string(stream), decline, "spec#1"} {
				if !strings.Contains(prompt, want) {
					return nil, fmt.Errorf("ruling lost %q: %s", want, req.Prompt)
				}
			}
			select {
			case <-resolve:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			_, err = call(ctx, tools, "record_discovery", map[string]any{"id": discovery, "revision": 1, "disposition": "declined", "reason": decline, "owner_ruling": number.Load()})
		}
		return intakefixture.QuestionResult(req, "discovery-manager", "The necessary work is awaiting its authorized disposition."), err
	}
	j.Engine.Mu.Unlock()
	j.FinalTurn(1, 1, cleanFinalReport("The consumer follows the owner-authorized scope."))
	j.run(t)
	t.Cleanup(releaseLand)
	t.Cleanup(releaseEscalation)
	t.Cleanup(releaseResolution)
	repo, err = j.S.Repository(j.Project)
	fixturekit.Must(t, err)
	assertManagerHealthy := func() {
		t.Helper()
		th, err := repo.ManagerThread(stream)
		fixturekit.Must(t, err)
		for _, turn := range th.Turns {
			if turn.Response != nil && turn.Response.Failure != "" {
				t.Fatalf("manager failed: %s; prompt: %s", turn.Response.Failure, turn.Request.Prompt)
			}
		}
	}

	p.Run(chromedp.EmulateViewport(1280, 900), chromedp.Navigate("http://"+j.S.WebAddr()+"/#workstream="+string(stream)))
	p.Await("the live connection", `document.body.dataset.connection === 'live'`)
	p.Eval(`window.journeyDocument = 'retained'`, nil)
	p.Await("the approved final unit before landing", `document.querySelector('#workstream-head [data-cell=dedupe]')?.getAttribute('aria-label') === 'Unit dedupe: approved'`)
	if wakes.Load() != 0 {
		t.Fatalf("assembly woke the manager before the last merge: %d", wakes.Load())
	}
	releaseLand()
	p.AwaitText("#workstream-head [data-field=state]", "blocked")
	p.AwaitText("#workstream-wait [data-field=wait]", "Required supplier artifact")
	p.AwaitText("#workstream-wait [data-field=attention]", "necessary work")
	releaseEscalation()
	card := `[data-decision][data-kind="discovery-question"] `
	p.AwaitText(card+"[data-field=question]", question)
	p.AwaitText(card+"[data-field=criterion]", "spec#1")
	p.AwaitText(card+"[data-field=discovery]", discovery)
	p.AwaitText(card+"[data-field=conflict]", conflict)
	p.AwaitText(card+"[data-field=blocked]", blocked)
	p.AwaitText(card+"[data-field=recommendation]", recommend)
	p.AwaitText(card+"[data-field=options]", add)
	p.AwaitText(card+"[data-field=options]", decline)
	intakefixture.Eventually(t, "manager did not stop after escalating", func() bool {
		assertManagerHealthy()
		th, err := repo.ManagerThread(stream)
		fixturekit.Must(t, err)
		return number.Load() != 0 && th.Active == ""
	})
	inbox, err := j.C.Inbox(ctx)
	fixturekit.Must(t, err)
	if len(inbox.Entries) != 1 || inbox.Entries[0].Kind != api.InboxDiscoveryQuestion || inbox.Entries[0].Discovery != discovery || inbox.Entries[0].Question != question {
		t.Fatalf("authoritative inbox: %+v", inbox)
	}
	e := inbox.Entries[0]
	if e.Workstream != stream || e.Criterion != "spec#1" || e.Conflict != conflict || e.Blocked != blocked || e.Recommendation != recommend || len(e.Options) != 2 || e.Options[0] != add || e.Options[1] != decline {
		t.Fatalf("inbox lost decision context: %+v", e)
	}
	p.AwaitText("#workstream-head [data-field=state]", "blocked")
	p.AwaitText("#workstream-wait [data-field=wait]", "Required supplier artifact")
	p.AwaitText("#workstream-wait [data-field=attention]", "necessary work")
	statuses, err := j.C.Statuses(ctx)
	fixturekit.Must(t, err)
	foundStatus := false
	for _, w := range statuses.Workstreams {
		if w.Workstream == stream {
			foundStatus = true
		}
		if w.Workstream == stream && (w.DisplayState != "blocked" || w.Wait == "" || w.Status == nil || w.Status.Note == "Units are running" || len(w.Status.Agents) != 0) {
			t.Fatalf("idle blocked status: %+v", w)
		}
	}
	if !foundStatus {
		t.Fatalf("blocked workstream missing from status: %+v", statuses)
	}
	p.Click("#project-home")
	p.AwaitText(`[data-pane-workstream="`+string(stream)+`"] [data-field=state]`, "blocked")
	p.AwaitText(`[data-pane-workstream="`+string(stream)+`"] [data-field=wait]`, "Required supplier artifact")
	p.AwaitText(`[data-field=needs-you] [data-field=question]`, question)
	p.SelectWorkstream(stream)
	p.Await("merged cells and the persistent blocked header", `document.querySelectorAll('#workstream-head .cell[aria-label$=": merged"]').length === 2 && document.querySelector('#workstream-head [data-field=state]').textContent === 'blocked'`)
	p.Await("current status explains the wait", `!document.querySelector('[data-panel=conversation]').innerText.includes('Units are running') && !document.querySelector('[data-panel=conversation] [data-field=status-agents]')`)
	showCard := `(() => {
  const card = document.querySelector(` + browsertest.Quote(strings.TrimSpace(card)) + `);
  card.scrollIntoView({block: 'start'});
  document.getElementById('main').scrollTop -= document.querySelector('.workstream-top').getBoundingClientRect().bottom - card.getBoundingClientRect().top + 12;
 })()`
	p.Screenshot("discovery-owner-desktop", showCard)
	p.Audit("discovery question desktop", false)
	p.Run(chromedp.EmulateViewport(375, 812))
	p.Screenshot("discovery-owner-phone", showCard)
	p.Audit("discovery question phone", true)
	p.Await("the recommendation is the primary choice", `(() => {
  const card = document.querySelector(`+browsertest.Quote(strings.TrimSpace(card))+`);
  return card.querySelectorAll('button.primary').length === 1 &&
    card.querySelector('[data-field=recommended-option]').matches('button.primary[type=button]') &&
    [...card.querySelectorAll('[data-field=option]')].every(button => button.classList.contains('secondary')) &&
    card.querySelector('button[type=submit]').classList.contains('secondary');
 })()`)
	p.Click(card + "[data-field=recommended-option]")
	p.Await("the recommended answer", `document.querySelector(`+browsertest.Quote(strings.TrimSpace(card)+" textarea")+`).value === `+browsertest.Quote(recommend))
	q, found, err := intake.LatestDiscoveryQuestion(repo, stream, discovery)
	fixturekit.Must(t, err)
	if !found || q.State != intake.DiscoveryQuestionPending || rulings.Load() != 0 {
		t.Fatalf("selecting the recommendation answered the question: %+v; deliveries=%d", q, rulings.Load())
	}
	inbox, err = j.C.Inbox(ctx)
	fixturekit.Must(t, err)
	if len(inbox.Entries) != 1 || inbox.Entries[0].Number != e.Number {
		t.Fatalf("recommendation selection removed the pending inbox entry: %+v", inbox)
	}
	p.Click(card + "[data-field=option]:last-child")
	p.Await("the selected answer", `document.querySelector(`+browsertest.Quote(strings.TrimSpace(card)+" textarea")+`).value === `+browsertest.Quote(decline))
	q, found, err = intake.LatestDiscoveryQuestion(repo, stream, discovery)
	fixturekit.Must(t, err)
	if !found || q.State != intake.DiscoveryQuestionPending {
		t.Fatalf("selecting an option answered the question: %+v", q)
	}
	p.Click(card + "button[type=submit]")
	p.AwaitGone("the answered discovery card", card)
	p.AwaitText("#workstream-head [data-field=state]", "blocked")
	intakefixture.Eventually(t, "ruling never reached the manager", func() bool {
		assertManagerHealthy()
		return rulings.Load() == 1
	})
	q, found, err = intake.LatestDiscoveryQuestion(repo, stream, discovery)
	fixturekit.Must(t, err)
	if !found || q.State != intake.DiscoveryQuestionRuled || q.Ruling != decline {
		t.Fatalf("recorded ruling: %+v", q)
	}
	releaseResolution()
	intakefixture.Eventually(t, "normal assembly did not resume", func() bool {
		assertManagerHealthy()
		state, err := repo.Workflow(stream, trace.FeatureSubject)
		fixturekit.Must(t, err)
		return state.Value == intake.AssembledState
	})
	p.Await("the wait cleared without a reload", `!document.querySelector('#workstream-wait [data-field=wait]') && document.querySelector('#workstream-head [data-field=state]').textContent !== 'building' && document.querySelector('#workstream-head [data-field=state]').textContent !== 'blocked' && window.journeyDocument === 'retained'`)
	docs, err := trace.DocumentRevisions(repo, stream, "discoveries/"+discovery+".json")
	fixturekit.Must(t, err)
	var disposition intake.WorkDiscovery
	fixturekit.Must(t, json.Unmarshal([]byte(docs[len(docs)-1].Content), &disposition))
	if disposition.Disposition != "declined" || disposition.DecidedBy != trace.DecidedByOwner || disposition.OwnerRuling != int(number.Load()) {
		t.Fatalf("authorized disposition: %+v", disposition)
	}
	inbox, err = j.C.Inbox(ctx)
	fixturekit.Must(t, err)
	for _, e := range inbox.Entries {
		if e.Discovery == discovery {
			t.Fatalf("question still requests an answer: %+v", e)
		}
	}
	if wakes.Load() != 1 || rulings.Load() != 1 {
		t.Fatalf("manager deliveries: wakes=%d rulings=%d", wakes.Load(), rulings.Load())
	}
}
