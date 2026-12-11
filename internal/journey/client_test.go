package journey

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/server"
)

func TestSessionsRunOnAConnectedClientAndTheirWorkComesBack(t *testing.T) {
	none := 0
	f := newFactory(t, func(c *config.Config) { c.Capacity.LocalSlots = &none })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.handIn("uploads-remote")
	f.eventually("the draft waiting for a client", func(b server.Board) bool { return len(b.Turns) == 1 && b.Turns[0].State == "queued" })
	if ran := f.agents.turnsOf("draft"); len(ran) != 0 {
		t.Fatal("a session ran on the service's machine although it has no slots")
	}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	worker := &fleet.Worker{Server: f.url, Name: "workshop", Slots: 2, Sandbox: "none", Root: t.TempDir(), Sessions: f.agents, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })

	f.answer(f.card("ratify"), "ratify", "")
	f.card("deliver")
	pr := f.host.pull(1)
	for _, file := range []string{"resume.txt", "dedupe.txt"} {
		if out := git(t, "-C", f.upstream, "show", pr.Head+":"+file); !strings.Contains(out, "built by") {
			t.Fatalf("%s, written on the client, is not on the pushed branch: %q", file, out)
		}
	}
	clients := string(f.request(http.MethodGet, "/clients", nil, http.StatusOK))
	if !strings.Contains(clients, `"name":"local","sandbox":"confined"`) || !strings.Contains(clients, `"name":"workshop","sandbox":"none","slots":2`) || !strings.Contains(clients, `"limit":2`) {
		t.Fatalf("the client list: %s", clients)
	}
	for _, req := range f.agents.turnsOf("implement") {
		if strings.HasPrefix(req.View, f.root) {
			t.Fatalf("a builder's session ran in the service's own directory %s", req.View)
		}
	}
}
