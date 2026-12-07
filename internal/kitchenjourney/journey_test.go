package kitchenjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/browsertest"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/kitchen/attention"
	kgithub "github.com/kpenfound/osmia/internal/kitchen/github"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/servicetest/kitchenfixture"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestMain(m *testing.M) { os.Exit(journey.Main(m)) }

func countTurns(view state.OrderView) int {
	return len(slices.DeleteFunc(slices.Clone(view.Conversation), func(e state.Entry) bool {
		return e.Event.Observation == nil || e.Event.Observation.Kind != state.TurnEnded
	}))
}

func awaitTurn(t *testing.T, f *kitchenfixture.Rig, order state.Order, turns int) state.OrderView {
	t.Helper()
	var view state.OrderView
	kitchenfixture.Await(t, fmt.Sprintf("%d observed chef turns", turns), func() bool {
		var err error
		view, err = f.C.KitchenOrder(context.Background(), order.ID)
		return err == nil && countTurns(view) >= turns
	}, func() string {
		b, _ := json.Marshal(view)
		local, _ := json.Marshal(f.Record(t, order.ID))
		return string(b) + "\nLOCAL:" + string(local) + "\n" + f.Output.String()
	})
	return view
}

func pinDesign(t *testing.T, f *kitchenfixture.Rig) state.Order {
	t.Helper()
	ctx := context.Background()
	opened, err := f.C.OpenDesign(ctx, f.Projects[1])
	fixturekit.Must(t, err)
	stream := opened.Design.Workstream
	repo, err := service.InspectForTest(f.S).Repository(f.Projects[1])
	fixturekit.Must(t, err)
	brief, err := json.Marshal(intake.DesignBriefRecord{Content: "Implement inline filters across both applications.", Projects: f.Projects})
	fixturekit.Must(t, err)
	h := intake.OwnerHeader(intake.DesignDraftDocument, repo.Project(), stream, intake.DraftBriefToolName, time.Now().UTC())
	h.Schema, h.Revision = "osmia.trace.document", 1
	fixturekit.Must(t, repo.RecordDocuments(ctx, []trace.Document{{Header: h, Path: intake.DesignDraftPath, Content: string(brief)}}))
	request := api.DesignKitchenRequest{Operation: "pinned-owner-hand-in", Kitchen: kitchenfixture.KitchenID(), BriefRevision: 1}
	out, err := f.C.GiveDesignToKitchen(ctx, stream, request)
	fixturekit.Must(t, err)
	retry, err := f.C.GiveDesignToKitchen(ctx, stream, request)
	fixturekit.Must(t, err)
	if retry.Order.ID != out.Order.ID {
		t.Fatal("owner retry created a second chef")
	}
	fixturekit.Must(t, f.C.Do(ctx, "POST", api.Prefix+"/design/"+string(stream)+"/destroy", nil, &api.SessionDestroyResponse{}))
	return out.Order
}

func TestKitchenOwnerConversationThroughAssociatedPRUpdate(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := kitchenfixture.New(t, backend)
			f.Start(t)
			connection := f.Connected(t)
			if connection.Kitchen != kitchenfixture.KitchenID() {
				t.Fatal("client registered in the worker domain")
			}
			response, err := http.Get("http://" + f.S.WebAddr() + "/")
			fixturekit.Must(t, err)
			page, err := io.ReadAll(response.Body)
			response.Body.Close()
			fixturekit.Must(t, err)
			if response.StatusCode != 200 || !strings.Contains(string(page), "Kitchens") {
				t.Fatal("product startup does not expose Kitchens")
			}
			order := pinDesign(t, f)
			if order.Request.Design == nil || order.Request.Design.BriefRevision != 1 || len(order.Request.Projects) != 2 || order.Request.Projects[0].Project != f.Projects[0] {
				t.Fatal("hand-in did not retain its ordered multi-project snapshot")
			}
			kitchenfixture.Await(t, "external synchronization entry", func() bool { _, err := os.Stat(f.Gate); return err == nil }, f.Output.String)
			record := f.Record(t, order.ID)
			if record.Attempt.ID != "" || record.Begun {
				t.Fatal("chef started while skills were only partially synchronized")
			}
			controls, err := f.C.KitchenOrderControls(ctx, order.ID)
			fixturekit.Must(t, err)
			if controls.Reservation != nil {
				t.Fatal("launch reserved capacity before validated complete preparation")
			}
			if files, _ := os.ReadDir(filepath.Join(f.Home, "launch-evidence")); len(files) != 0 {
				t.Fatal("external CLI received unprepared work")
			}
			f.ReleaseSupplier(t)
			view := awaitTurn(t, f, order, 1)
			if !slices.ContainsFunc(view.Conversation, func(e state.Entry) bool {
				return e.Event.Message != nil && strings.Contains(e.Event.Message.Text, "Should the filters stay inline?")
			}) {
				t.Fatal("supplied chef question missing from conversation")
			}
			record = f.Record(t, order.ID)
			if record.Skills == nil || record.Skills.State != "ready" || record.Skills.Identity != f.Identity || record.Skills.Approval.EvidenceRef != "simulated-independent-owner-decision" {
				t.Fatalf("missing acquisition/approval/completion evidence: %+v", record.Skills)
			}
			if record.Skills.Compatibility.Targets["claude"] != "2.1.321" || record.Skills.Compatibility.Targets["codex"] != "0.174.0" {
				t.Fatal("compatibility did not use observed CLI versions")
			}
			if len(record.Skills.Installation.Entries) != 10 {
				t.Fatal("complete controlled catalog/support/attribution/index was not validated")
			}
			for i, clone := range record.Workspace.Clones {
				start := fixturekit.DemoGit(t, filepath.Dir(f.Clones[i]), "-C", f.Clones[i], "rev-parse", "HEAD")
				if clone.StartingCommit != strings.TrimSpace(start) || clone.Directory == f.Clones[i] {
					t.Fatal("chef did not get independent clones with actual starting commits")
				}
			}
			evidencePath := filepath.Join(f.Home, "launch-evidence", record.NativeSession+"-start.json")
			b, err := os.ReadFile(evidencePath)
			fixturekit.Must(t, err)
			var evidence struct {
				Input        string   `json:"input"`
				Home         string   `json:"home"`
				CodexHome    string   `json:"codex_home"`
				ClaudeConfig string   `json:"claude_config"`
				Memory       string   `json:"memory"`
				MCP          string   `json:"mcp"`
				Args         []string `json:"args"`
			}
			fixturekit.Must(t, json.Unmarshal(b, &evidence))
			if !strings.HasPrefix(evidence.Input, order.Request.Text) || evidence.Home != f.Home || evidence.CodexHome != filepath.Join(f.Home, ".codex") || evidence.ClaudeConfig != filepath.Join(f.Home, ".claude") {
				t.Fatalf("chef did not receive pinned neutral request in designated environment: %s", b)
			}
			if backend == "claude" && (!slices.Contains(evidence.Args, "--strict-mcp-config") || !slices.Contains(evidence.Args, `{"autoMemoryEnabled":false}`)) {
				t.Fatal("lead launch lost required Claude controls")
			}
			if backend == "codex" && !slices.Contains(evidence.Args, "mcp_servers={}") {
				t.Fatal("lead launch lost required Codex control")
			}
			if !slices.ContainsFunc(view.Activity, func(e state.Entry) bool {
				return e.Event.Observation != nil && len(e.Event.Observation.StartingCommits) == 2
			}) {
				t.Fatal("starting commits missing from owner Activity")
			}
			for _, forbidden := range []string{string(order.ID), string(order.Conversation), "reporting tool", "factory_context", "osmia_0", "Design transcript"} {
				if strings.Contains(string(b), forbidden) {
					t.Fatalf("factory context leaked to chef: %s", forbidden)
				}
			}
			a, err := f.C.KitchenAttention(ctx, order.ID)
			fixturekit.Must(t, err)
			if a.Unread == 0 || !slices.ContainsFunc(a.Events, func(e attention.Event) bool { return e.Kind == "turn-ended" && e.InApp }) {
				t.Fatal("observed turn end did not produce unread attention")
			}
			ids := []state.EventID{}
			for _, r := range a.Responses {
				ids = append(ids, r.Event)
			}
			a, err = f.C.ReadKitchenResponses(ctx, order.ID, attention.Read{Events: ids})
			fixturekit.Must(t, err)
			if a.Unread != 0 {
				t.Fatal("read responses remain unread")
			}
			_, err = f.C.ChangeKitchenPull(ctx, order.ID, kgithub.Change{Operation: "attach-observed-draft", Pull: kgithub.Identity{Project: f.Projects[0], Repository: "owner/client", Number: 7}, Reason: "Owner confirms this draft belongs to the order."})
			fixturekit.Must(t, err)
			pulls, err := f.C.PollKitchenPulls(ctx, order.ID)
			fixturekit.Must(t, err)
			if len(pulls.Pulls) != 1 || !pulls.Pulls[0].Confirmed || pulls.Pulls[0].Head == "" {
				t.Fatal("associated external PR identity missing")
			}
			firstHead := pulls.Pulls[0].Head
			reply, err := f.C.ReplyToKitchen(ctx, order.ID, recovery.Input{Operation: "owner-inline-reply", Conversation: order.Conversation, Text: "Keep the filters inline.", Kind: "message"})
			fixturekit.Must(t, err)
			view = awaitTurn(t, f, order, 2)
			kitchenfixture.Await(t, "submitted owner reply", func() bool {
				d, err := f.C.KitchenDelivery(ctx, order.ID)
				if err != nil {
					return false
				}
				return slices.ContainsFunc(d.Deliveries, func(d recovery.Delivery) bool {
					return d.Event == reply.Entry.Event.ID && d.ReceivedAt != nil && d.SubmittedAt != nil && d.UncertainAt == nil
				})
			}, f.Output.String)
			after := f.Record(t, order.ID)
			if after.NativeSession != record.NativeSession || after.Workspace.Directory != record.Workspace.Directory || len(after.History) != 1 {
				t.Fatal("owner reply did not continue the same chef")
			}
			pulls, err = f.C.PollKitchenPulls(ctx, order.ID)
			fixturekit.Must(t, err)
			if pulls.Pulls[0].Head == firstHead || pulls.Pulls[0].ObservedAt.IsZero() || pulls.Pulls[0].Association.Source == "" {
				t.Fatal("subsequent associated PR update not observed with provenance")
			}
			a, err = f.C.KitchenAttention(ctx, order.ID)
			fixturekit.Must(t, err)
			if a.Unread == 0 {
				t.Fatal("reply turn lost unread attention")
			}
			direct, err := f.C.SubmitKitchenOrder(ctx, api.KitchenOrderRequest{Operation: "direct-owner-hand-in", Kitchen: order.Kitchen, Projects: f.Projects, Text: "Check https://github.com/owner/client/issues/12 across both applications."})
			fixturekit.Must(t, err)
			_, err = f.C.ReplyToKitchen(ctx, direct.Order.ID, recovery.Input{Operation: "queued-direct-reply", Conversation: direct.Order.Conversation, Text: "Keep the filters inline.", Kind: "message"})
			fixturekit.Must(t, err)
			awaitTurn(t, f, direct.Order, 2)
			directRecord := f.Record(t, direct.Order.ID)
			if directRecord.Backend != backend || len(directRecord.Workspace.Clones) != 2 || directRecord.NativeSession == record.NativeSession {
				t.Fatal("direct owner submission did not reach a separate selected-backend runtime")
			}
			t.Logf("controlled supplier protocol=%s source=%s revision=%s artifact=%s digest=%s approval=%s; no real supplier or installed-machine capability evidence", skills.Protocol, f.Identity.Source.Repository, f.Identity.Source.Revision, f.Identity.ArtifactRef, f.Identity.Digest, f.Identity.ApprovalRef)
		})
	}
}

func TestKitchenMissingSupplierKeepsAcceptedOrderPending(t *testing.T) {
	f := kitchenfixture.New(t, "claude")
	p := browsertest.OpenBrowser(t)
	p.Run(chromedp.Navigate("http://" + f.S.WebAddr() + "/#kitchens"))
	p.Click("#kitchen-preparation summary")
	p.Run(chromedp.SetValue("#kitchen-home", f.Home, chromedp.ByQuery), chromedp.SetValue("#kitchen-server", f.Network.Address(), chromedp.ByQuery))
	p.Eval(`document.querySelector('#kitchen-home').dispatchEvent(new Event('input'))`, nil)
	var commands string
	p.Run(chromedp.Text("#kitchen-commands", &commands, chromedp.ByQuery))
	lines := strings.Split(commands, "\n")
	if len(lines) != 3 {
		t.Fatalf("missing preparation/repair/client commands: %s", commands)
	}
	prep := exec.Command("/bin/sh", "-c", lines[0])
	prep.Env = f.Environment
	if out, err := prep.CombinedOutput(); err != nil {
		t.Fatalf("page preparation command failed: %v\n%s", err, out)
	}
	f.Directory = f.Home + "-client"
	f.StartCommand(t, lines[2])
	connection := f.Connected(t)
	if !slices.ContainsFunc(connection.Capabilities, func(c transport.Capability) bool { return c.Name == "skills" && !c.Available && c.Repair != "" }) {
		t.Fatal("missing supplier not exposed as pending preparation")
	}
	out, err := f.C.SubmitKitchenOrder(context.Background(), api.KitchenOrderRequest{Operation: "pending-supplier", Kitchen: connection.Kitchen, Projects: f.Projects, Text: "Build filters."})
	fixturekit.Must(t, err)
	kitchenfixture.Await(t, "pending preparation observation", func() bool {
		j, err := skills.Open(filepath.Join(f.LocalDirectory(), "skills"), nil, nil)
		if err != nil {
			return false
		}
		status, err := j.Status(f.Home)
		return err == nil && status.Current.State == "unavailable"
	}, f.Output.String)
	record := f.Record(t, out.Order.ID)
	if record.Attempt.ID != "" || record.Begun {
		t.Fatal("missing supplier admitted a chef")
	}
	if _, err := os.Stat(f.Gate); !os.IsNotExist(err) {
		t.Fatal("ordinary operation invoked the controlled supplier as fallback")
	}
}
