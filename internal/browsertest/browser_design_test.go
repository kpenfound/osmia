package browsertest

import (
	"context"
	"fmt"
	"github.com/kpenfound/osmia/internal/service"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBrowserPageOpensADesignSessionConversesAndRefusesAnUndraftedStart(t *testing.T) {
	t.Parallel()
	p := openBrowser(t)
	opts, clone := projectFixture(t)
	path := filepath.Join(opts.Config.Root, "config.toml")
	data, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, append(data, []byte(listenWeb)...), 0600))
	s, c := start(t, opts)
	added, err := c.AddProject(context.Background(), request(clone))
	must(t, err)
	writeCharter(t, c, added.Project.ID, "1. Keep changes small.\n")

	p.Run(chromedp.EmulateViewport(1280, 800), chromedp.Navigate("http://"+s.WebAddr()+"/"))
	p.Await("the live connection", `document.body.dataset.connection === 'live'`)

	p.Click(`[data-project="` + string(added.Project.ID) + `"] [data-project-action="design-add"]`)
	p.Await("the design action selects its project", `document.querySelector('#design-add-form [data-project-select]').value === `+quote(string(added.Project.ID)))
	p.Click("#design-add-form [type=submit]")
	p.AwaitText("#design-add-form .result", "Opened design session")
	p.Await("the design view shown", `!document.querySelector('[data-view="design"]').hidden`)
	listed, err := c.Designs(context.Background(), added.Project.ID)
	must(t, err)
	if len(listed.Designs) != 1 {
		t.Fatalf("designs: %+v", listed)
	}
	stream := listed.Designs[0].Workstream
	assertBrowserDesignSelection(t, p, c, stream, false)

	awaitBrowserDesignBrief(t, p, c, stream)
	p.Click("#design-start")
	p.AwaitText("#design-start-result", "has not drafted a brief yet")
	assertBrowserDesignSelection(t, p, c, stream, false)

	p.TypeInto("#design-form [name=text]", "What should we build?")
	p.Click("#design-form [type=submit]")
	p.AwaitText("#design-result", "the design agent answers in its next turn")
	p.Await("the message shown in the feed", `document.getElementById('design-feed').textContent.includes('What should we build?')`)
	assertBrowserDesignSelection(t, p, c, stream, false)
}

func TestBrowserDesignReadinessAssumptionsAndStartWorkgroup(t *testing.T) {
	t.Parallel()
	p := openBrowser(t)
	s, c, project, engine := newDesignEnforcementFixture(t, true)
	const brief = "Decisions: keep the existing endpoint.\nIntent and tradeoffs: favor compatibility over flexibility.\nRejected options: a breaking replacement."
	const readiness = "Readiness: Should the public endpoint stay compatible?\nRecommended answer: Yes.\n<details><summary>Assumptions</summary>Use existing naming conventions. Reply to override.</details>\n\n"
	allowReply := make(chan struct{})
	engine.Turns["*"] = func(ctx context.Context, req agent.Request, _ *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		if req.SystemPrompt != intake.DesignRolePrompt {
			return &agent.Result{ClaudeID: "manager-session", ResultText: "The workgroup is open."}, nil
		}
		out, err := callTool(ctx, tools, draftBriefToolName, map[string]any{"content": brief})
		if err != nil || !strings.Contains(out, `"recorded":true`) {
			return nil, fmt.Errorf("draft: %s %v", out, err)
		}
		select {
		case <-allowReply:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &agent.Result{ClaudeID: "design-session", ResultText: readiness + brief}, nil
	}
	p.Run(chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := cdppage.AddScriptToEvaluateOnNewDocument(`
          const fetchDesign = window.fetch.bind(window);
          window.designSnapshots = [];
          let opening = false;
          let release;
          window.fetch = async (url, init) => {
            const post = url === '/v1/design' && init?.method === 'POST';
            if (post) opening = true;
            const response = await fetchDesign(url, init);
            if (url === '/v1/status' && opening) {
              const status = await response.json();
              for (const w of status.workstreams) {
                if (w.kind === 'design') {
                  w.kind = '';
                  delete w.state;
                  window.designSnapshots.push({id: w.workstream, kind: w.kind, state: w.state,
                    selected: localStorage.getItem('osmia.selected')});
                }
              }
              return new Response(JSON.stringify(status), {status: response.status});
            }
            if (post) await new Promise(resolve => {
              release = resolve;
              window.releaseDesignOpen = () => { opening = false; release(); };
            });
            return response;
          };`).Do(ctx)
		return err
	}), chromedp.EmulateViewport(1280, 800), chromedp.Navigate("http://"+s.WebAddr()+"/"))
	p.Await("the live connection", `document.body.dataset.connection === 'live'`)
	p.OpenNewItem("#sidebar-new-design")
	p.Choose("#design-add-form [data-project-select]", string(project))
	p.Click("#design-add-form [type=submit]")
	p.Await("the older status snapshot rendered before open completes", `window.designSnapshots.length &&
      document.querySelector('[data-select="' + window.designSnapshots.at(-1).id + '"] [data-field="kind"]')?.hidden &&
      typeof window.releaseDesignOpen === 'function'`)
	p.Run(chromedp.Evaluate(`window.releaseDesignOpen()`, nil))
	p.Await("the design view", `!document.querySelector('[data-view="design"]').hidden`)
	listed, err := c.Designs(context.Background(), project)
	must(t, err)
	if len(listed.Designs) != 1 {
		t.Fatalf("designs: %+v", listed)
	}
	stream := listed.Designs[0].Workstream
	assertBrowserDesignSelection(t, p, c, stream, false)
	p.TypeInto("#design-form [name=text]", "Preserve compatibility. Infer the naming conventions.")
	p.Click("#design-form [type=submit]")
	p.AwaitText("#design-result", "the design agent answers in its next turn")
	p.AwaitText("#design-feed", "Preserve compatibility. Infer the naming conventions.")
	assertBrowserDesignSelection(t, p, c, stream, false)
	close(allowReply)
	p.AwaitText("#design-feed", "Recommended answer: Yes.")
	p.Await("collapsed assumptions", `document.querySelector('#design-feed details') && !document.querySelector('#design-feed details').open`)
	p.Click("#design-feed summary")
	p.AwaitText("#design-feed details", "Use existing naming conventions.")
	p.AwaitText("#design-feed", "Rejected options: a breaking replacement.")
	assertBrowserDesignSelection(t, p, c, stream, false)
	awaitBrowserDesignBrief(t, p, c, stream)
	p.Click("#design-start")
	target := intake.DesignWorkgroupStream(project, stream)
	p.Await("the separate workgroup selected", fmt.Sprintf(`JSON.parse(localStorage.getItem('osmia.selected')) === %q`, target))
	assertBrowserDesignSelection(t, p, c, target, true)
	conversation, err := c.DesignConversation(context.Background(), stream)
	must(t, err)
	if len(conversation.Entries) != 2 || !strings.Contains(conversation.Entries[1].Text, "Recommended answer: Yes.") {
		t.Fatalf("original design conversation: %+v", conversation)
	}
	p.Click(`[data-select="` + string(stream) + `"]`)
	assertBrowserDesignSelection(t, p, c, stream, false)
	p.AwaitText("#design-feed", "Recommended answer: Yes.")
	p.TypeInto("#design-form [name=text]", "Keep discussing the design here.")
	p.Click("#design-form [type=submit]")
	p.AwaitText("#design-feed", "Keep discussing the design here.")

}

func awaitBrowserDesignBrief(t *testing.T, p *page, c *service.Client, stream config.WorkstreamID) {
	t.Helper()
	brief, err := c.Design(context.Background(), stream)
	must(t, err)
	p.Await("the current brief displayed and Start enabled", fmt.Sprintf(`document.querySelector('#design-brief').dataset.revision === %q && !document.querySelector('#design-start').disabled`, fmt.Sprint(brief.Design.BriefRevision)))
	for _, project := range brief.Design.Projects {
		p.Await("the brief project displayed", `document.querySelector('#design-brief [data-field=projects] [data-project="`+string(project)+`"]') !== null`)
	}
}

func assertBrowserDesignSelection(t *testing.T, p *page, c *service.Client, stream config.WorkstreamID, started bool) {
	t.Helper()
	w, err := c.Status(context.Background(), stream)
	must(t, err)
	view := "design"
	if started {
		view = "workstream"
		if w.Kind == "design" || w.State == nil || *w.State == "" {
			t.Fatalf("started design status: %+v", w)
		}
	} else if w.Kind != "design" || w.State != nil {
		t.Fatalf("unstarted design status: %+v", w)
	}
	p.Await("selected chat after refresh", fmt.Sprintf(`JSON.parse(localStorage.getItem('osmia.selected')) === %q &&
      !document.querySelector('[data-view=%q]').hidden`, stream, view))
	var selection string
	p.Eval(`JSON.stringify({selected: JSON.parse(localStorage.getItem('osmia.selected')),
      view: document.querySelector('#main > .view:not([hidden])').dataset.view})`, &selection)
	state := ""
	if w.State != nil {
		state = *w.State
	}
	t.Logf("API kind=%q state=%q; browser %s", w.Kind, state, selection)
}
