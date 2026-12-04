package events

import (
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestHandledFollowsTheTurnsThatClaimedTheEvent(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	entry := trace.OutboxEntry{History: []trace.DeliveryAction{{Kind: "claim", Token: "delivery_one"}}}
	turn := func(token string, response *trace.TurnResponse) trace.QueuedTurn {
		q := trace.QueuedTurn{Request: trace.TurnRequest{TurnID: TurnID(token)}, Response: response}
		if response != nil {
			q.CompletedAt = at
		}
		return q
	}
	for name, tc := range map[string]struct {
		entry trace.OutboxEntry
		turns []trace.QueuedTurn
		want  bool
	}{
		"no turn yet":          {entry, nil, false},
		"turn of another":      {entry, []trace.QueuedTurn{turn("delivery_other", &trace.TurnResponse{})}, false},
		"running":              {entry, []trace.QueuedTurn{turn("delivery_one", nil)}, false},
		"completed":            {entry, []trace.QueuedTurn{turn("delivery_one", &trace.TurnResponse{})}, true},
		"failed":               {entry, []trace.QueuedTurn{turn("delivery_one", &trace.TurnResponse{Failure: "model error"})}, true},
		"failed then retrying": {trace.OutboxEntry{History: []trace.DeliveryAction{{Kind: "claim", Token: "delivery_one"}, {Kind: "claim", Token: "delivery_two"}}}, []trace.QueuedTurn{turn("delivery_one", &trace.TurnResponse{Failure: "model error"}), turn("delivery_two", nil)}, true},
		"acknowledged":         {trace.OutboxEntry{Acknowledged: true}, nil, true},
	} {
		if got := Handled(tc.entry, trace.Thread{Turns: tc.turns}); got != tc.want {
			t.Errorf("%s: handled %v, want %v", name, got, tc.want)
		}
	}
}

func TestHandledKeepsAnEndedTurnWhileItsDeliveryIsRetried(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const delivery = "admission-one"
	claim := func(tokens ...string) trace.OutboxEntry {
		e := trace.OutboxEntry{}
		for _, token := range tokens {
			e.History = append(e.History, trace.DeliveryAction{Kind: "claim", Token: token})
		}
		return e
	}
	attempt := func(id string, response *trace.TurnResponse) trace.QueuedTurn {
		q := trace.QueuedTurn{Request: trace.TurnRequest{Header: trace.Header{Actor: Actor}, TurnID: id, Task: admission.Reference{Delivery: delivery}}, Response: response}
		if response != nil {
			q.CompletedAt = at
		}
		return q
	}
	ended := func(id string) *trace.TurnResponse { return &trace.TurnResponse{Header: trace.Header{ID: id}} }
	failed := &trace.TurnResponse{Header: trace.Header{ID: "response_root"}, Failure: "model error"}
	recovery := attempt("manager-recover-1", nil)
	recovery.Request.Actor, recovery.Request.Cause = trace.Actor{Kind: "service", ID: "thread-recovery"}, failed.ID
	deferred := attempt(TurnID(delivery+"-retry-1"), nil)
	deferred.Admission = &admission.Settlement{Assessment: admission.Assessment{Disposition: admission.Unknown}}
	retried := claim(delivery, delivery+"-retry-1")
	for name, tc := range map[string]struct {
		entry trace.OutboxEntry
		turns []trace.QueuedTurn
		want  bool
	}{
		"running":                {claim(delivery), []trace.QueuedTurn{attempt(delivery, nil)}, false},
		"completed":              {claim(delivery), []trace.QueuedTurn{attempt(delivery, ended("response_root"))}, true},
		"failed":                 {claim(delivery), []trace.QueuedTurn{attempt(delivery, failed)}, true},
		"failed then retrying":   {retried, []trace.QueuedTurn{attempt(delivery, failed), attempt(TurnID(delivery+"-retry-1"), nil)}, true},
		"failed then deferred":   {retried, []trace.QueuedTurn{attempt(delivery, failed), deferred}, true},
		"retry completed":        {retried, []trace.QueuedTurn{attempt(delivery, failed), attempt(TurnID(delivery+"-retry-1"), ended("response_retry"))}, true},
		"recovery still running": {claim(delivery), []trace.QueuedTurn{attempt(delivery, failed), recovery}, false},
	} {
		if got := Handled(tc.entry, trace.Thread{Turns: tc.turns}); got != tc.want {
			t.Errorf("%s: handled %v, want %v", name, got, tc.want)
		}
	}
}
