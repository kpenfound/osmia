package lifecycle_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDesignProductionSharedManagerRaisesAMemberDiscoveryAndCarriesOutTheOwnersRuling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := journey.NewConfiguredProductionDesignFixture(t, journey.ProductionDesignConfiguration{Wait: journey.LifecycleAwait})
	defer f.Stop(t)
	f.StartOwner(t)
	packet := f.AwaitPacket(t)
	_, err := f.C.Ratify(ctx, f.Stream1, packet.Packet.Revision.Spec, packet.Packet.Revision.Plan, packet.ProjectSpecRevision)
	fixturekit.Must(t, err)
	f.AwaitApproved(t)
	repo, err := f.S.Repository(f.Project2)
	fixturekit.Must(t, err)
	f.Wait(t, "member building", func() bool {
		feature, err := repo.Workflow(f.Stream2, trace.FeatureSubject)
		fixturekit.Must(t, err)
		return feature.Value == intake.BuildingState
	})

	member := string(f.Stream2)
	const marker = "The client needs the supplier's real artifact."
	const ruling = "Decline it: the supplier stays outside this feature and the client ships against fixtures."
	escalation := func(id, workstream string) map[string]any {
		return map[string]any{"workstream": workstream, "id": id,
			"question":       "Should the client wait for the supplier's real artifact, which spec#1 needs and no member builds?",
			"conflict":       "spec#1 needs the supplier's real artifact, and the ratified spec excludes supplier work.",
			"blocked":        "Assembly of the client workstream.",
			"options":        []string{"Add the supplier project by an owner-approved amendment: the client waits for its artifact.", "Decline the discovery: the client ships against fixtures and spec#1 holds only in tests."},
			"recommendation": "Add the supplier project, because declining relaxes spec#1."}
	}
	var mu sync.Mutex
	var discovery string
	var raised, repeated, outside, carried string
	f.Engine.Mu.Lock()
	fallback := f.Engine.Turns["*"]
	f.Engine.Turns["*"] = func(ctx context.Context, req agent.Request, verified *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		call := func(tool string, input map[string]any) string {
			result, err := fixturekit.CallTool(ctx, tools, tool, input)
			if err != nil {
				return fmt.Sprintf("%s failed: %v", tool, err)
			}
			return result
		}
		switch {
		case strings.HasPrefix(req.Name, "message_") && strings.HasSuffix(strings.TrimSpace(req.Prompt), marker):
			recorded := call("record_discovery", map[string]any{"workstream": member, "key": "supplier-artifact", "description": "The client needs the supplier's real artifact", "criterion": "spec#1"})
			var out struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(recorded), &out)
			mu.Lock()
			discovery = out.ID
			mu.Unlock()
			first := call("escalate_discovery", escalation(out.ID, member))
			second := call("escalate_discovery", escalation(out.ID, member))
			third := call("escalate_discovery", escalation(out.ID, "w_00000000000000000000000000000099"))
			mu.Lock()
			raised, repeated, outside = first, second, third
			mu.Unlock()
			return intakefixture.QuestionResult(req, "session-manager", "Raised the supplier question to the owner."), nil
		case strings.Contains(req.Prompt, ruling):
			mu.Lock()
			if carried != "" {
				mu.Unlock()
				return fallback(ctx, req, verified, tools)
			}
			id := discovery
			var number struct {
				Number int `json:"number"`
			}
			_ = json.Unmarshal([]byte(raised), &number)
			mu.Unlock()
			result := call("record_discovery", map[string]any{"workstream": member, "id": id, "revision": 1, "disposition": "declined", "reason": "The owner ruled: " + ruling, "owner_ruling": number.Number})
			mu.Lock()
			carried = result
			mu.Unlock()
			return intakefixture.QuestionResult(req, "session-manager", "Declined the supplier discovery as the owner ruled."), nil
		}
		return fallback(ctx, req, verified, tools)
	}
	f.Engine.Mu.Unlock()

	sent, err := f.C.Send(ctx, f.Stream1, marker)
	fixturekit.Must(t, err)
	f.Wait(t, "shared manager raises the member discovery", func() bool {
		entries, err := f.C.Conversation(ctx, f.Stream1)
		fixturekit.Must(t, err)
		for _, e := range entries.Entries {
			if e.Turn == sent.Turn && e.State == api.TurnDone {
				return true
			}
		}
		return false
	})
	mu.Lock()
	id, first, second, third := discovery, raised, repeated, outside
	mu.Unlock()
	var result struct {
		Recorded bool `json:"recorded"`
		Number   int  `json:"number"`
		Reused   bool `json:"reused"`
	}
	fixturekit.Must(t, json.Unmarshal([]byte(first), &result))
	if !result.Recorded || result.Reused || result.Number < 1 || id == "" {
		t.Fatalf("escalate_discovery on the member: %s", first)
	}
	number := result.Number
	fixturekit.Must(t, json.Unmarshal([]byte(second), &result))
	if !result.Reused || result.Number != number {
		t.Fatalf("a repeated escalation raised another owner question: %s", second)
	}
	if !strings.Contains(third, "does not share this manager") {
		t.Fatalf("a workstream outside the workgroup raised an owner question: %s", third)
	}

	inbox, err := f.C.Inbox(ctx)
	fixturekit.Must(t, err)
	var entry api.InboxEntry
	found := 0
	for _, e := range inbox.Entries {
		if e.Kind == api.InboxDiscoveryQuestion {
			entry = e
			found++
		}
	}
	if found != 1 || entry.Number != number || entry.Project != f.Project2 || entry.Workstream != f.Stream2 || entry.Discovery != id || entry.Criterion != "spec#1" ||
		!strings.Contains(entry.Conflict, "excludes supplier work") || entry.Blocked != "Assembly of the client workstream." || len(entry.Options) != 2 || !strings.Contains(entry.Recommendation, "declining relaxes spec#1") ||
		entry.Answer.Path != fmt.Sprintf("%s/inbox/%d", api.Prefix, number) || entry.Answer.Body["project"] != string(f.Project2) {
		t.Fatalf("inbox entries %+v", inbox.Entries)
	}

	answered, err := f.C.Answer(ctx, number, ruling, entry.Project)
	fixturekit.Must(t, err)
	if answered.Number != number || answered.Workstream != f.Stream2 || answered.Discovery != id || answered.Ruling != ruling {
		t.Fatalf("answer %+v", answered)
	}
	f.Wait(t, "shared manager carries out the owner's ruling", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return carried != ""
	})
	mu.Lock()
	outcome := carried
	mu.Unlock()
	if !strings.Contains(outcome, `"recorded":true`) {
		t.Fatalf("the shared manager could not carry out the owner's ruling: %s", outcome)
	}
	docs, err := trace.Documents(repo, f.Stream2, false, "discoveries/")
	fixturekit.Must(t, err)
	var latest trace.Document
	for _, d := range docs {
		if d.ID == id && d.Revision > latest.Revision {
			latest = d
		}
	}
	var settled intake.WorkDiscovery
	fixturekit.Must(t, json.Unmarshal([]byte(latest.Content), &settled))
	if settled.Disposition != "declined" || settled.DecidedBy != trace.DecidedByOwner || settled.OwnerRuling != number {
		t.Fatalf("member discovery %+v", settled)
	}
	q, _, err := intake.LatestDiscoveryQuestion(repo, f.Stream2, id)
	fixturekit.Must(t, err)
	if q.State != intake.DiscoveryQuestionSettled || q.Ruling != ruling {
		t.Fatalf("owner question %+v", q)
	}
	inbox, err = f.C.Inbox(ctx)
	fixturekit.Must(t, err)
	for _, e := range inbox.Entries {
		if e.Kind == api.InboxDiscoveryQuestion {
			t.Fatalf("a settled owner question still waits: %+v", e)
		}
	}
}
