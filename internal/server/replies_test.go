package server_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
)

type apiErrorFields struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func TestRepliesEncodeAsAnObjectOfTheirWireKeysInSortedOrder(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 11, 12, 345678900, time.UTC)
	messages := []server.Message{
		{Turn: "t_1", From: "owner", Text: "ship <it> & see", At: at, State: "queued"},
		{Turn: "t_1", From: "manager", Text: "done", At: at},
	}
	events := []store.Event{{Seq: 3, Workstream: "w_1", Kind: "transition", Actor: "owner", Summary: "<moved>", At: at}}
	documents := []store.Document{{Scope: "w_1", Path: "spec/plan.md", Revision: 2, Author: "owner", At: at}}
	clients := []fleet.Status{{Name: "local", Slots: 2, Running: 1}, {Name: "box", Slots: 1, Seen: at}}
	cases := []struct {
		name   string
		object any
		reply  any
	}{
		{"health", map[string]any{"api": "ok", "as_of": at, "age_seconds": 1.25, "paused": true, "dictation": false},
			server.HealthReply{API: "ok", AsOf: at, AgeSeconds: 1.25, Paused: true, Dictation: false}},
		{"health with a zero age", map[string]any{"api": "ok", "as_of": time.Time{}, "age_seconds": 0.0, "paused": false, "dictation": true},
			server.HealthReply{API: "ok", Dictation: true}},
		{"answer", map[string]string{"decision": "d_1", "state": store.DecisionAnswered},
			server.DecisionAck{Decision: "d_1", State: store.DecisionAnswered}},
		{"workgroup message", map[string]string{"workgroup": "g_1"}, server.WorkgroupAck{Workgroup: "g_1"}},
		{"design message and start", map[string]string{"design": "s_<1>"}, server.DesignAck{Design: "s_<1>"}},
		{"rebase", map[string]string{"workstream": "w_1"}, server.WorkstreamAck{Workstream: "w_1"}},
		{"conversation", map[string]any{"messages": messages}, server.Conversation{Messages: messages}},
		{"empty conversation", map[string]any{"messages": []server.Message{}}, server.Conversation{Messages: []server.Message{}}},
		{"history", map[string]any{"events": events}, server.History{Events: events}},
		{"empty history", map[string]any{"events": []store.Event{}}, server.History{Events: []store.Event{}}},
		{"documents", map[string]any{"documents": documents}, server.Documents{Documents: documents}},
		{"no documents", map[string]any{"documents": []store.Document{}}, server.Documents{Documents: []store.Document{}}},
		{"clients", map[string]any{"clients": clients}, server.Clients{Clients: clients}},
		{"no clients", map[string]any{"clients": []fleet.Status(nil)}, server.Clients{}},
		{"client connect", map[string]string{"client": "c_1"}, server.ConnectReply{Client: "c_1"}},
		{"tool", map[string]string{"text": "ran <tool> & \"quoted\""}, server.ToolReply{Text: "ran <tool> & \"quoted\""}},
		{"transcribe", map[string]string{"text": "ship it"}, server.Transcript{Text: "ship it"}},
		{"pause", map[string]bool{"paused": true}, server.PauseReply{Paused: true}},
		{"resume", map[string]bool{"paused": false}, server.PauseReply{Paused: false}},
		{"error", map[string]apiErrorFields{"error": {"refused", "project <a> is already registered"}},
			server.ErrorReply{Error: server.APIError{Code: "refused", Message: "project <a> is already registered"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			object, reply := encode(t, c.object), encode(t, c.reply)
			if !bytes.Equal(object, reply) {
				t.Errorf("the reply encodes to\n%s\nbut an object of its wire keys in sorted order with the same values encodes to\n%s", reply, object)
			}
		})
	}
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(v); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
