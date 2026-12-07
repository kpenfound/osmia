package kitchenjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/browsertest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/intake"
	kgithub "github.com/kpenfound/osmia/internal/kitchen/github"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/kitchenfixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func comparedRig(t *testing.T, backend string, configure ...func(*service.Options)) (*kitchenfixture.Rig, *servicetest.FakeGitHub) {
	t.Helper()
	github := servicetest.NewFakeGitHub(t, "owner")
	configure = append([]func(*service.Options){func(o *service.Options) {
		o.Repositories = github.Client()
		o.PullRequests = pulls.GitHub{BaseURL: github.Server.URL, Token: "fake-token", HTTP: github.Server.Client()}
	}}, configure...)
	f := kitchenfixture.New(t, backend, configure...)
	ctx := context.Background()
	intakefixture.WriteCharter(t, f.C, f.Projects[0], "1. Keep changes small.\n")
	current, err := f.C.ProjectConfig(ctx, f.Projects[1])
	fixturekit.Must(t, err)
	upstream, fork, policy := "owner/design", "", "jev"
	_, err = f.C.SaveProjectConfig(ctx, f.Projects[1], api.ProjectConfigEdit{Pin: current.Pin, Set: api.ProjectConfigValues{Upstream: &upstream, Fork: &fork, Delivery: &policy}})
	fixturekit.Must(t, err)
	script, err := os.ReadFile(filepath.Join(f.Bin, "git"))
	fixturekit.Must(t, err)
	kitchenfixture.Put(t, filepath.Join(f.Bin, "git"), strings.ReplaceAll(string(script), "dagger/dagger.git", "owner/design.git"), 0700)
	return f, github
}

func comparisonDraft(t *testing.T, f *kitchenfixture.Rig, stream config.WorkstreamID, brief intake.DesignBriefRecord) int {
	t.Helper()
	repo, err := service.InspectForTest(f.S).Repository(f.Projects[1])
	fixturekit.Must(t, err)
	_, revision, err := intake.LatestDesignBrief(repo, stream)
	fixturekit.Must(t, err)
	body, err := json.Marshal(brief)
	fixturekit.Must(t, err)
	h := intake.OwnerHeader(intake.DesignDraftDocument, repo.Project(), stream, intake.DraftBriefToolName, time.Now().UTC())
	h.Schema, h.Revision = "osmia.trace.document", revision+1
	fixturekit.Must(t, repo.RecordDocuments(context.Background(), []trace.Document{{Header: h, Path: intake.DesignDraftPath, Content: string(body)}}))
	return h.Revision
}

func awaitComparedMembers(t *testing.T, f *kitchenfixture.Rig, out api.ComparisonResponse) intake.DesignSelection {
	t.Helper()
	repo, err := service.InspectForTest(f.S).Repository(out.Design.Project)
	fixturekit.Must(t, err)
	var selected intake.DesignSelection
	kitchenfixture.Await(t, "independent workgroup member starts", func() bool {
		var found bool
		selected, found, err = intake.DesignSelectionOf(repo, out.Workstream)
		if err != nil || !found || len(selected.Members) != 2 {
			return false
		}
		for _, member := range selected.Members {
			r, err := service.InspectForTest(f.S).Repository(member.Repo)
			if err != nil {
				return false
			}
			held, err := intake.ComparedWorkstream(r, member.Workstream)
			if err != nil || !held {
				return false
			}
			st, err := r.Workflow(member.Workstream, trace.FeatureSubject)
			if err != nil || st.Value == "" {
				return false
			}
		}
		return true
	}, f.Output.String)
	return selected
}

func comparisonEvidence(out api.ComparisonAttempt, field string) []api.ComparisonEvidence {
	return slices.DeleteFunc(slices.Clone(out.Evidence), func(e api.ComparisonEvidence) bool { return e.Field != field })
}

func TestBothOwnerEntryRecoversIndependentQueuedAttempts(t *testing.T) {
	for _, scenario := range []struct{ queue, backend string }{{"offline", "claude"}, {"busy", "codex"}} {
		t.Run(scenario.queue, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var clock atomic.Int64
			clock.Store(time.Now().Unix())
			f, github := comparedRig(t, scenario.backend, func(o *service.Options) {
				o.Fleet.Now = func() time.Time { return time.Unix(clock.Load(), 0) }
			})
			f.Start(t)
			f.Connected(t)
			f.ReleaseSupplier(t)
			var busy state.Order
			gate := filepath.Join(f.Home, "occupied-chef")
			if scenario.queue == "offline" {
				f.Stop(t)
				clock.Add(90)
			} else {
				cliMode(t, f, "after-ack", gate)
				t.Cleanup(func() { kitchenfixture.Put(t, gate+".release", "release", 0600) })
				accepted, err := f.C.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "occupied", Kitchen: kitchenfixture.KitchenID(), Projects: f.Projects, Text: "Existing independent order."})
				fixturekit.Must(t, err)
				busy = accepted.Order
				awaitFile(t, f, gate)
			}
			opened, err := f.C.OpenDesign(ctx, f.Projects[1])
			fixturekit.Must(t, err)
			stream := opened.Design.Workstream
			brief := "Implement inline filters across both applications."
			revision := comparisonDraft(t, f, stream, intake.DesignBriefRecord{Content: brief, Projects: f.Projects})
			p := browsertest.OpenBrowser(t)
			p.Run(chromedp.Navigate("http://" + f.S.WebAddr() + "/#workstream=" + string(stream)))
			p.AwaitText("#design-brief", brief)
			p.Await("registered kitchen", fmt.Sprintf("document.querySelector('#design-kitchen option[value=%s]')", kitchenfixture.KitchenID()))
			p.Run(chromedp.SetValue("#design-kitchen", string(kitchenfixture.KitchenID()), chromedp.ByQuery))
			p.Eval(`(() => {
				const original = window.fetch.bind(window);
				window.fetch = async (...args) => {
					const response = await original(...args);
					if (String(args[0]).endsWith('/both') && args[1]?.method === 'POST') {
						await response.text();
						window.fetch = original;
						throw new TypeError('Controlled lost Both response');
					}
					return response;
				};
			})()`, nil)
			p.Click("#design-both")
			p.AwaitText("#design-kitchen-result", "Osmia cannot be reached")
			index, err := f.C.Comparisons(ctx)
			fixturekit.Must(t, err)
			if len(index.Comparisons) != 1 {
				t.Fatalf("lost response did not retain one comparison: %+v", index)
			}
			id := index.Comparisons[0].ID
			out, err := f.C.Comparison(ctx, id)
			fixturekit.Must(t, err)
			selected := awaitComparedMembers(t, f, out)
			repo, err := service.InspectForTest(f.S).Repository(out.Design.Project)
			fixturekit.Must(t, err)
			intent, found, err := intake.DesignStartIntentOf(repo, out.Workstream)
			fixturekit.Must(t, err)
			if !found || intent.Comparison != id || intent.BriefRevision != revision || !reflect.DeepEqual(intent.Projects, f.Projects) || !strings.HasPrefix(intent.Handed.Content, brief) {
				t.Fatal("workgroup did not start from the common pinned brief")
			}
			design, err := f.C.Design(ctx, stream)
			fixturekit.Must(t, err)
			if design.Design.Comparison != id {
				t.Fatal("open design lost the comparison link")
			}
			if out.Design.BriefRevision != revision || out.Request.Text != brief || len(out.Request.Projects) != 2 || out.Request.Projects[0].Project != f.Projects[0] {
				t.Fatalf("common brief or ordered selection changed: %+v", out.Request)
			}
			orderView, err := f.C.KitchenOrder(ctx, out.Order)
			fixturekit.Must(t, err)
			order := orderView.Order
			if !reflect.DeepEqual(order.Request, out.Request) || orderView.Comparison != id || countTurns(orderView) != 0 {
				t.Fatal("queued kitchen lost the pin or started before eligibility")
			}
			status, err := f.C.KitchenOrderControls(ctx, order.ID)
			fixturekit.Must(t, err)
			if status.Reservation != nil {
				t.Fatal("queued attempt reserved active execution")
			}
			if scenario.queue == "offline" {
				if launches(t, f) != 0 || !slices.ContainsFunc(comparisonEvidence(out.KitchenAttempt, "Connection"), func(e api.ComparisonEvidence) bool { return strings.Contains(e.Value, "Offline") }) {
					t.Fatal("offline kitchen did not remain honestly queued")
				}
			} else if launches(t, f) != 1 {
				t.Fatal("busy kitchen started a duplicate lead")
			}
			for _, member := range selected.Members {
				r, err := service.InspectForTest(f.S).Repository(member.Repo)
				fixturekit.Must(t, err)
				controller := service.InspectForTest(f.S).DeliveryController()
				g, err := controller.DeliveryRouteGate(ctx, r, member.Workstream)
				fixturekit.Must(t, err)
				if g != nil {
					t.Fatal("compared member offered automatic Jev delivery")
				}
				result, err := controller.LandWorkstream(ctx, r, member.Workstream, delivery.LandRequest{Decider: delivery.LandDecider{By: trace.DecidedByJev, Judgment: "controlled-land-choice"}})
				fixturekit.Must(t, err)
				if result.Outcome != delivery.LandingRefusedBeforePush || !strings.Contains(result.Reason, "explicit owner review") {
					t.Fatalf("compared landing bypassed owner: %+v", result)
				}
			}
			p.Run(chromedp.Reload())
			p.AwaitText("#design-brief", brief)
			p.Await("kitchen after reload", fmt.Sprintf("document.querySelector('#design-kitchen option[value=%s]')", kitchenfixture.KitchenID()))
			p.Run(chromedp.SetValue("#design-kitchen", string(kitchenfixture.KitchenID()), chromedp.ByQuery))
			p.Click("#design-both")
			p.Await("comparison recovered", "location.hash === '#comparison="+id+"'")
			recovered, err := f.C.Comparison(ctx, id)
			fixturekit.Must(t, err)
			if recovered.Order != order.ID || recovered.Workstream != out.Workstream {
				t.Fatal("browser recovery created another attempt")
			}
			comparisonDraft(t, f, stream, intake.DesignBriefRecord{Content: "Later design edit.", Projects: []config.ProjectID{f.Projects[1]}})
			_, err = f.C.DestroyDesign(ctx, stream)
			fixturekit.Must(t, err)
			if scenario.queue == "busy" {
				cliMode(t, f, "", "")
				kitchenfixture.Put(t, gate+".release", "release", 0600)
				awaitTurn(t, f, busy, 1)
			} else {
				f.RestartService(t)
				out, err = f.C.RetryComparison(ctx, id)
				fixturekit.Must(t, err)
				if out.Order != order.ID || !reflect.DeepEqual(out.Request, order.Request) {
					t.Fatal("restart or design deletion rewrote immutable attempts")
				}
				clock.Store(time.Now().Unix())
				f.Start(t)
				f.Connected(t)
			}
			awaitTurn(t, f, order, 1)
			record := f.Record(t, order.ID)
			data, err := os.ReadFile(filepath.Join(f.Home, "launch-evidence", record.NativeSession+"-start.json"))
			fixturekit.Must(t, err)
			if !strings.Contains(string(data), brief) || strings.Contains(string(data), "Later design edit") || strings.Contains(string(data), "Design transcript") {
				t.Fatal("execution did not receive the pinned neutral brief")
			}
			var orders api.KitchenOrdersResponse
			err = f.C.Do(ctx, "GET", api.Prefix+"/kitchens/"+string(kitchenfixture.KitchenID())+"/orders", nil, &orders)
			fixturekit.Must(t, err)
			want := 1
			if scenario.queue == "busy" {
				want++
			}
			if len(orders.Orders) != want {
				t.Fatalf("recovery duplicated kitchen acceptance: %+v", orders)
			}
			checkComparedConversations(t, f, out, order)
			p.Run(chromedp.Navigate("http://" + f.S.WebAddr() + "/#comparison=" + id))
			p.AwaitText("#comparison-content", "Skills provenance")
			p.AwaitText("#comparison-content", "Unavailable")
			f.Stop(t)
			f.RestartService(t)
			retained, err := f.C.Comparison(ctx, id)
			fixturekit.Must(t, err)
			if retained.Order != order.ID || retained.Workstream != out.Workstream || retained.Decision.Preference != "workgroup" || retained.Decision.Revision != 1 {
				t.Fatal("restart lost attempts or the owner's recorded decision")
			}
			awaitComparedMembers(t, f, retained)
			for _, call := range github.Calls() {
				if call.Method != "GET" {
					t.Fatalf("comparison attempted external publication or PR resolution: %+v", call)
				}
			}
		})
	}
}

func checkComparedConversations(t *testing.T, f *kitchenfixture.Rig, pin api.ComparisonResponse, order state.Order) {
	t.Helper()
	ctx := context.Background()
	_, err := f.C.Send(ctx, pin.Workstream, "Workgroup reply: retain the compact layout. See https://github.com/owner/client/pull/7")
	fixturekit.Must(t, err)
	_, err = f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "compared-reply", Conversation: order.Conversation, Kind: "message", Text: "Kitchen reply: keep the filters inline."})
	fixturekit.Must(t, err)
	awaitTurn(t, f, order, 2)
	_, err = f.C.ChangeKitchenPull(ctx, order.ID, kgithub.Change{Operation: "compared-pr", Pull: kgithub.Identity{Project: f.Projects[0], Repository: "owner/client", Number: 7}, Reason: "Owner confirms the compared kitchen draft."})
	fixturekit.Must(t, err)
	_, err = f.C.PollKitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	out, err := f.C.Comparison(ctx, pin.ID)
	fixturekit.Must(t, err)
	if !slices.ContainsFunc(out.KitchenConversation, func(e state.Entry) bool {
		return e.Event.Message != nil && strings.Contains(e.Event.Message.Text, "Kitchen reply:")
	}) ||
		!slices.ContainsFunc(out.WorkgroupConversation, func(e api.ConversationEntry) bool { return strings.Contains(e.Text, "Workgroup reply:") }) {
		t.Fatal("selected conversations lost their owner replies")
	}
	for _, e := range out.WorkgroupConversation {
		if strings.Contains(e.Text, "Kitchen reply:") || strings.Contains(e.Text, "Should the filters stay inline?") {
			t.Fatal("kitchen answer crossed into workgroup")
		}
	}
	for _, e := range out.KitchenConversation {
		if e.Event.Message != nil && strings.Contains(e.Event.Message.Text, "Workgroup reply:") {
			t.Fatal("workgroup reply crossed into kitchen")
		}
	}
	for _, field := range []string{"Queue time", "Skills provenance", "Starting commits", "Cost and coverage"} {
		if !slices.ContainsFunc(comparisonEvidence(out.KitchenAttempt, field), func(e api.ComparisonEvidence) bool { return e.Value != "" && e.Source != "" && e.At != nil }) {
			t.Fatalf("observed %s missing provenance: %+v", field, out.KitchenAttempt)
		}
	}
	model := comparisonEvidence(out.KitchenAttempt, "Model")
	if before := f.Record(t, order.ID); before.Backend == "codex" {
		if len(model) != 1 || model[0].Value != "" {
			t.Fatal("unobserved Codex model reported as known")
		}
	} else if !slices.ContainsFunc(model, func(e api.ComparisonEvidence) bool {
		return e.Value == "controlled-cli" && e.Source != "" && e.At != nil
	}) {
		t.Fatal("observed Claude model lost provenance")
	}
	for _, field := range []string{"First CI", "Merge", "Owner waiting", "Diff size"} {
		if !slices.ContainsFunc(comparisonEvidence(out.KitchenAttempt, field), func(e api.ComparisonEvidence) bool { return e.Value == "" }) {
			t.Fatalf("missing %s represented as observed", field)
		}
	}
	if !strings.Contains(out.Limitations, "Starting commits may differ") || !strings.Contains(out.Limitations, "isolation is not promised") {
		t.Fatal("comparison claims controlled equal or isolated attempts")
	}
	if !slices.ContainsFunc(comparisonEvidence(out.WorkgroupAttempt, "Cross-references"), func(e api.ComparisonEvidence) bool {
		return strings.Contains(e.Value, "https://github.com/owner/client/pull/7") && e.Source != "" && e.At != nil
	}) {
		t.Fatal("explicit owner cross-reference was not disclosed")
	}
	before := f.Record(t, order.ID)
	choice := api.ComparisonDecisionRequest{Operation: "compared-preference", Preference: "workgroup", Reason: "The workgroup keeps a compact layout.", Synthesis: "Use the compact layout with inline filters.", Target: "kitchen"}
	out, err = f.C.DecideComparison(ctx, pin.ID, choice)
	fixturekit.Must(t, err)
	if out.Decision.Revision != 1 || out.Decision.Preference != choice.Preference || out.Decision.Reason != choice.Reason {
		t.Fatal("owner preference was not recorded")
	}
	messages := len(out.KitchenConversation)
	out, err = f.C.DecideComparison(ctx, pin.ID, choice)
	fixturekit.Must(t, err)
	if len(out.KitchenConversation) != messages {
		t.Fatal("saving a preference automatically forwarded synthesis")
	}
	for range 2 {
		out, err = f.C.SendComparisonSynthesis(ctx, pin.ID, api.ComparisonSynthesisRequest{Revision: 1})
		fixturekit.Must(t, err)
	}
	awaitTurn(t, f, order, 3)
	after := f.Record(t, order.ID)
	if before.NativeSession != after.NativeSession || before.Workspace.Directory != after.Workspace.Directory {
		t.Fatal("synthesis replaced the selected attempt")
	}
	out, err = f.C.Comparison(ctx, pin.ID)
	fixturekit.Must(t, err)
	sent := 0
	for _, e := range out.KitchenConversation {
		if e.Event.Message != nil && e.Event.Message.Text == choice.Synthesis {
			sent++
		}
	}
	for _, e := range out.WorkgroupConversation {
		if strings.Contains(e.Text, choice.Synthesis) {
			t.Fatal("synthesis crossed into unselected attempt")
		}
	}
	if sent != 1 {
		t.Fatalf("synthesis accepted %d times", sent)
	}
	pulls, err := f.C.PollKitchenPulls(ctx, order.ID)
	fixturekit.Must(t, err)
	if len(pulls.Pulls) != 1 || pulls.Pulls[0].State != "open" || pulls.Pulls[0].Details == nil || pulls.Pulls[0].Details.Pull.Merged {
		t.Fatal("preference or synthesis resolved a PR")
	}
}

func TestBothProductionEntryRefusesUnsupportedSelections(t *testing.T) {
	ctx := context.Background()
	f, _ := comparedRig(t, "claude")
	f.Start(t)
	f.Connected(t)
	opened, err := f.C.OpenDesign(ctx, f.Projects[1])
	fixturekit.Must(t, err)
	stream := opened.Design.Workstream
	for _, scenario := range []string{"non-owner", "fork", "new repository", "stale preview"} {
		t.Run(scenario, func(t *testing.T) {
			current, err := f.C.ProjectConfig(ctx, f.Projects[0])
			fixturekit.Must(t, err)
			upstream, fork := "owner/client", ""
			if scenario == "non-owner" {
				upstream = "contributor/client"
			}
			if scenario == "fork" {
				fork = "contributor/client"
			}
			_, err = f.C.SaveProjectConfig(ctx, f.Projects[0], api.ProjectConfigEdit{Pin: current.Pin, Set: api.ProjectConfigValues{Upstream: &upstream, Fork: &fork}})
			fixturekit.Must(t, err)
			brief := intake.DesignBriefRecord{Content: "Implement inline filters.", Projects: f.Projects}
			if scenario == "new repository" {
				brief.NewProject = &api.NewProject{Name: "New app", Repo: "new-app", Charter: "1. Keep it small."}
			}
			revision := comparisonDraft(t, f, stream, brief)
			if scenario == "stale preview" {
				revision--
			}
			_, err = f.C.StartBoth(ctx, string(stream), api.DesignKitchenRequest{Operation: state.OperationID(scenario), Kitchen: kitchenfixture.KitchenID(), BriefRevision: revision})
			code := api.Validation
			if scenario == "stale preview" {
				code = api.Conflict
			}
			if !intakefixture.Failed(err, code) {
				t.Fatalf("unsupported selection accepted or wrong refusal: %v", err)
			}
			index, err := f.C.Comparisons(ctx)
			fixturekit.Must(t, err)
			var orders api.KitchenOrdersResponse
			fixturekit.Must(t, f.C.Do(ctx, "GET", api.Prefix+"/kitchens/"+string(kitchenfixture.KitchenID())+"/orders", nil, &orders))
			if len(index.Comparisons) != 0 || len(orders.Orders) != 0 || launches(t, f) != 0 {
				t.Fatal("refused Both selection started an attempt")
			}
			repo, err := service.InspectForTest(f.S).Repository(f.Projects[1])
			fixturekit.Must(t, err)
			streams, err := repo.Workstreams()
			fixturekit.Must(t, err)
			if slices.Contains(streams, intake.DesignWorkgroupStream(f.Projects[1], stream)) {
				t.Fatal("refused Both selection started a workgroup")
			}
		})
	}
}
