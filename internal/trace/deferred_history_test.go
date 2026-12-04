package trace

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
)

func TestDeferredClaimCompletesAfterSuccessorAndReopensCaptured(t *testing.T) {
	r, root, p, _ := newThread(t)
	ctx := context.Background()
	enqueue(t, r, "one")
	enqueue(t, r, "two")
	first := claimTurn(t, r, "first-claim")
	if _, err := r.SettleTurnAdmission(ctx, streamID, "mason", "one", first.Claim.Token, admission.Assessment{Disposition: admission.Unknown, Explanation: "authority unavailable"}, at); err != nil {
		t.Fatal(err)
	}
	later := claimTurn(t, r, "later-claim")
	laterResult := threadResponse(later)
	laterResult.Result.Session.ID, laterResult.Result.Client = "later-session", "later-client"
	if err := r.CaptureTurn(ctx, later.Claim.Token, laterResult); err != nil {
		t.Fatal(err)
	}
	if err := r.CompleteTurn(ctx, streamID, "mason", "two", later.Claim.Token, laterResult.At); err != nil {
		t.Fatal(err)
	}
	retried, err := r.ClaimTurnFor(ctx, streamID, "mason", "one", "retry-claim", "/owned/retry", at.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	th := mustThread(t, r)
	if th.Active != "one" || th.Status != "running" || th.Turns[1].Claim.Token != later.Claim.Token || retried.Sequence != first.Sequence || retried.Request.ID != first.Request.ID {
		t.Fatalf("historical and live claims: %+v", th)
	}
	if _, err := r.ClaimTurn(ctx, streamID, "mason", "competing", "/owned/competing", at.Add(2*time.Minute)); !errors.Is(err, ErrClaimed) {
		t.Fatalf("second active invocation allowed: %v", err)
	}
	result := threadResponse(retried)
	result.At = at.Add(2 * time.Minute)
	result.Result.Session.ID, result.Result.Client = "original-session", "original-client"
	result.Result.FinalResponse = "original effects"
	result.Result.ToolCounts = map[string]int{"file_write": 1}
	result.Result.Outcome = nil
	if err := r.CaptureTurn(ctx, retried.Claim.Token, result); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(root, p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { r.Close() }()
	th = mustThread(t, r)
	if th.Active != "one" || th.Status != "captured" || th.Session.ID != "original-session" || !reflect.DeepEqual(th.Turns[0].Response.Result, result.Result) {
		t.Fatalf("captured effects after restart: %+v", th)
	}
	if err := r.CompleteTurn(ctx, streamID, "mason", "one", retried.Claim.Token, result.At); err != nil {
		t.Fatal(err)
	}
	if err := r.CompleteTurn(ctx, streamID, "mason", "one", retried.Claim.Token, result.At); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(root, p)
	if err != nil {
		t.Fatal(err)
	}
	th = mustThread(t, r)
	if th.Active != "" || th.Status != "idle" || th.Session.ID != "original-session" {
		t.Fatalf("completion state: %+v", th)
	}
	if client, ok := th.SessionClient(); !ok || client != "original-client" {
		t.Fatalf("session holder: %q %v", client, ok)
	}
	completed := th.CompletedBefore(0)
	if len(completed) != 2 || completed[0].Sequence != later.Sequence || completed[1].Sequence != first.Sequence {
		t.Fatalf("completed history: %+v", completed)
	}
	th.Epoch = 2
	if completed := th.CompletedBefore(0); len(completed) != 1 || completed[0].Sequence != 2 {
		t.Fatalf("epoch crossed in completed history: %+v", completed)
	}
	responses, err := Read[TurnResponse](r, streamID)
	if err != nil || len(responses) != 2 {
		t.Fatalf("recorded responses: %d %v", len(responses), err)
	}
}

func TestThreadReadsSequenceOrderedHistoryWithoutExplicitOrder(t *testing.T) {
	r, root, p, _ := newThread(t)
	ctx := context.Background()
	for _, id := range []string{"one", "two"} {
		enqueue(t, r, id)
		q := claimTurn(t, r, "claim-"+id)
		result := threadResponse(q)
		result.Result.Session.ID = "session-" + id
		if err := r.CaptureTurn(ctx, q.Claim.Token, result); err != nil {
			t.Fatal(err)
		}
		if err := r.CompleteTurn(ctx, streamID, "mason", id, q.Claim.Token, result.At); err != nil {
			t.Fatal(err)
		}
	}
	s := mustScoped(t, r, streamID)
	stored, _ := storedWorkflowThread(t, s, "mason")
	for i := range stored.Turns {
		stored.Turns[i].HistoryOrder = 0
	}
	body, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	storeExec(t, s, "UPDATE workflow_threads SET body = ? WHERE agent_id = 'mason'", string(body))
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(root, p)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	th := mustThread(t, r)
	if th.Session.ID != "session-two" {
		t.Fatalf("historical session: %+v", th.Session)
	}
	completed := th.CompletedBefore(0)
	if len(completed) != 2 || completed[0].Sequence != 1 || completed[1].Sequence != 2 {
		t.Fatalf("historical owned log: %+v", completed)
	}
	enqueue(t, r, "three")
	q := claimTurn(t, r, "third-claim")
	if got := mustThread(t, r); got.Active != "three" || got.Status != "running" || q.HistoryOrder <= 2 {
		t.Fatalf("continuation of historical thread: %+v", got)
	}
}
