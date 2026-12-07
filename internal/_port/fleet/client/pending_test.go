package client

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/fleet"
)

func TestClientRecoversPendingAttemptsAndLegacyRecords(t *testing.T) {
	t.Parallel()
	r := newRig(t, fleet.Options{})
	seed, err := newClient(r.options())
	must(t, err)
	legacy := &record{Turn: "turn-a", Token: "old-token", State: stateFinished}
	must(t, seed.saveResult(legacy, api.TurnResult{Admission: &admission.Assessment{Disposition: admission.Unknown}}))
	must(t, seed.saveRecord(legacy))
	current := &record{ID: "attempt-retry", Turn: legacy.Turn, Token: "new-token", State: stateFinished, ReturnView: true}
	current.ViewDir = filepath.Join(seed.turnDir(current.key()), "views", "turn-retry")
	put(t, current.ViewDir, "src/kept.txt", "owned retry effect")
	must(t, seed.saveResult(current, api.TurnResult{Result: coreadapter.SessionResult{
		Session: coreadapter.BackendSession{Backend: "claude", ID: "retry-session"}, FinalResponse: "retry finished",
	}}))
	must(t, seed.saveRecord(current))
	r.srv.register(current.Turn, current.Token, "")
	r.srv.reg().SetHooks(fleet.Hooks{Result: func(ctx context.Context, c fleet.Client, turn string, res api.TurnResult) (api.ViewAnswer, error) {
		if res.Token != current.Token {
			return api.ViewSuperseded, nil
		}
		return r.srv.takeResult(ctx, c, turn, res)
	}})
	r.start()
	result := r.waitResult(current.Turn)
	if result.Token != current.Token || result.Admission != nil || result.Result.Session.ID != "retry-session" {
		t.Fatalf("recovered result: %+v", result)
	}
	waitFor(t, "both pending attempts to be acknowledged", func() bool { return len(r.pendingTurns()) == 0 })
	dir, ok := r.srv.uploadedView(current.Turn)
	if !ok || snapshot(t, dir)["src/kept.txt"] != "false:owned retry effect" {
		t.Fatalf("recovered view: %q, uploaded %v", dir, ok)
	}
	entries, err := os.ReadDir(filepath.Join(r.dir, "turns"))
	must(t, err)
	r.srv.mu.Lock()
	uploads := r.srv.viewTries[current.Turn]
	r.srv.mu.Unlock()
	if len(entries) != 0 || len(r.srv.resultsOf(current.Turn)) != 1 || uploads != 1 {
		t.Fatalf("pending cleanup: directories %v, results %d, uploads %d", entries, len(r.srv.resultsOf(current.Turn)), uploads)
	}
	r.stop()
	r.start()
	r.waitConnected()
	r.stop()
	if len(r.srv.resultsOf(current.Turn)) != 1 {
		t.Fatal("acknowledged effects were delivered again after restart")
	}
}
