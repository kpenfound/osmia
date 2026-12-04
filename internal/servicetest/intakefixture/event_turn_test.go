package intakefixture

import (
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/events"
)

func TestServiceEventTurnUsesCurrentEvidence(t *testing.T) {
	t.Parallel()
	evidence := "Required decision: answer question 1.\nSource member: project/workstream.\nCurrent evidence: question 1.\n\n" + events.Preamble + "\n\nQuestion 1 is open."
	history := `{"source":"osmia-owned-log","exchanges":[{"prompt":"` + events.Preamble + `"}]}` + "\n\n"
	for _, tc := range []struct {
		name string
		req  agent.Request
		want bool
	}{
		{name: "current evidence", req: agent.Request{Name: "admission-question", Prompt: evidence}, want: true},
		{name: "evidence after replay", req: agent.Request{Name: "admission-question", Prompt: history + evidence}, want: true},
		{name: "event preamble", req: agent.Request{Name: "notification", Prompt: events.Preamble}, want: true},
		{name: "legacy event name", req: agent.Request{Name: "events_question"}, want: true},
		{name: "owner message", req: agent.Request{Name: "message-owner", Prompt: "Owner message: Where do we stand?"}},
		{name: "owner after event replay", req: agent.Request{Name: "message-owner", Prompt: history + "Owner message: What is waiting on me?"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ServiceEventTurn(tc.req); got != tc.want {
				t.Fatalf("service event = %v, want %v for %q", got, tc.want, tc.req.Prompt)
			}
		})
	}
}
