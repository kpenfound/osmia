package intakefixture

import (
	"strings"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/events"
)

// ServiceEventTurn identifies the current service evidence in a scripted turn.
func ServiceEventTurn(req agent.Request) bool {
	return strings.HasPrefix(req.Name, "events_") || strings.Contains(OwnPrompt(req.Prompt), events.Preamble)
}
