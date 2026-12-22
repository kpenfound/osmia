package journey

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func assertDecisionBounds(t *testing.T, span telemetrySpan, start, end time.Time) {
	t.Helper()
	if span.StartTimeUnixNano != strconv.FormatInt(start.UnixNano(), 10) || !spanEnd(span, end) {
		t.Fatalf("decision timing %s has bounds %s to %s, want %s to %s", span.fields()["event"], span.StartTimeUnixNano, span.EndTimeUnixNano, start, end)
	}
}

func (f *factory) decisionSpan(collector *timingCollector, d store.Decision, event, subject string) telemetrySpan {
	f.t.Helper()
	fields := map[string]string{
		"decision": d.ID, "decision_kind": d.Kind, "event": event, "subject": subject,
		"timing_version": "1", "coverage": "complete",
	}
	if span := f.timingSpans(collector, "decision-timing", fields, 1); len(span) == 1 {
		return span[0]
	}
	f.t.Fatalf("more than one observation matched %v", fields)
	return telemetrySpan{}
}

func TestDecisionTimingFollowsJevAndManagerTransfersAndPreservesTheAnswerMetric(t *testing.T) {
	collector := receiveTiming(t, nil)
	jev := &jev{picks: map[string]pick{"ratify": {"ratify", 0.97}}}
	f := newFactoryWith(t, jev, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "shed-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "recommend", "text": "Ready."})
			case "final-outcome":
				call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{
					"why": "Private reason for passing", "recommendation": "Private manager recommendation", "option": "deliver",
				}})
			}
		}
		return "Handled.", nil
	})
	group, ws := f.handIn("decision-transfers")
	d := f.card("final-outcome")
	if len(d.Passed) != 2 || d.Passed[0].By != "jev" || d.Passed[1].By != "manager" || !d.Held.Equal(d.Passed[1].At) {
		t.Fatalf("unexpected holders: %+v", d)
	}
	f.answer(d, "deliver", "Private owner answer")
	legacy := f.timingSpans(collector, "decision-answered", map[string]string{"decision": d.ID, "by": "owner", "option": "deliver"}, 1)[0]
	closed, err := strconv.ParseInt(legacy.EndTimeUnixNano, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Unix(0, closed)
	assertDecisionBounds(t, legacy, d.Opened, end)

	expected := []struct {
		event, holder, previous, answeredBy, bounds string
		start, end                                  time.Time
	}{
		{"opened", "jev", "", "", "event", d.Opened, d.Opened},
		{"transferred", "manager", "jev", "", "interval", d.Opened, d.Passed[0].At},
		{"transferred", "owner", "manager", "", "interval", d.Passed[0].At, d.Held},
		{"answered", "owner", "", "owner", "interval", d.Held, end},
	}
	spans := f.timingSpans(collector, "decision-timing", map[string]string{"decision": d.ID}, len(expected))
	if len(spans) != len(expected) {
		t.Fatalf("unexpected timing for decision %s: %+v", d.ID, spans)
	}
	rows := f.telemetryHistory(ws, "decision-timing")
	for i, want := range expected {
		span := spans[i]
		fields := map[string]string{
			"project": f.project, "workgroup": group, "workstream": ws, "subject": ws, "subject_kind": "workstream",
			"decision": d.ID, "decision_kind": d.Kind, "event": want.event, "holder": want.holder,
			"timing_version": "1", "timing_bounds": want.bounds, "coverage": "complete",
		}
		if want.previous != "" {
			fields["previous_holder"] = want.previous
		}
		if want.answeredBy != "" {
			fields["answered_by"] = want.answeredBy
		}
		if !maps.Equal(span.fields(), fields) {
			t.Fatalf("timing attributes = %v, want %v", span.fields(), fields)
		}
		assertDecisionBounds(t, span, want.start, want.end)
		index := slices.IndexFunc(rows, func(row store.Event) bool { return historySpanID(row.Seq) == span.SpanID })
		if index == -1 {
			t.Fatalf("no timing history for span %s", span.SpanID)
		}
		row := rows[index]
		for _, key := range []string{"project", "workgroup", "workstream", "subject", "timing_version", "timing_bounds", "coverage"} {
			delete(fields, key)
		}
		body := map[string]json.RawMessage{}
		if err := json.Unmarshal(row.Body, &body); err != nil {
			t.Fatal(err)
		}
		var storedFields map[string]string
		if err := json.Unmarshal(body["fields"], &storedFields); err != nil {
			t.Fatal(err)
		}
		delete(body, "fields")
		delete(body, "version")
		delete(body, "coverage")
		if want.bounds == "event" {
			delete(body, "event_at")
		} else {
			delete(body, "start")
			delete(body, "end")
		}
		if row.Actor != "" || row.Summary != "" || row.Blob != "" || len(body) != 0 || !maps.Equal(storedFields, fields) {
			t.Fatalf("unexpected stored decision timing content: %+v %s", row, row.Body)
		}
	}
}

func TestOwnerOverrideClosesTheManagersHoldAndADirectOwnerHoldCanBeVoided(t *testing.T) {
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	f.agents.on("manage", func(*testing.T, turns.Request) (string, error) { return "Left for the owner.", nil })
	group, _ := f.handIn("decision-override")
	var managerHold store.Decision
	f.eventually("the manager holds the shed outcome", func(b server.Board) bool {
		for _, d := range b.Decisions {
			if d.Kind == "shed-outcome" && d.Subject == group && d.Answerer == "manager" {
				managerHold = d
				return true
			}
		}
		return false
	})
	f.answer(managerHold, "recommend", "Owner recommends ratification.")
	ratify := f.card("ratify")
	override := f.decisionSpan(collector, managerHold, "answered", group)
	if !override.matches("decision-timing", map[string]string{"holder": "manager", "answered_by": "owner", "timing_bounds": "interval"}) {
		t.Fatalf("owner override attributed to the wrong holder: %v", override.fields())
	}
	assertDecisionBounds(t, override, managerHold.Held, ratify.Opened)
	if spans := collector.matching("decision-timing", map[string]string{"decision": managerHold.ID}); len(spans) != 2 {
		t.Fatalf("override supplied a transfer or gate: %+v", spans)
	}

	f.agents.on("manage", manager(map[string][2]string{"final-outcome": {"deliver", "Ready."}}))
	f.answer(ratify, "ratify", "")
	deliver := f.card("deliver")
	f.post("/transition", server.TransitionRequest{Subject: deliver.Subject, To: "delivered"}, http.StatusOK)
	move := f.timingSpans(collector, "transition", map[string]string{"subject": deliver.Subject, "to": "delivered"}, 1)[0]
	opened := f.decisionSpan(collector, deliver, "opened", deliver.Subject)
	voided := f.decisionSpan(collector, deliver, "voided", deliver.Subject)
	assertDecisionBounds(t, opened, deliver.Opened, deliver.Opened)
	if !voided.matches("decision-timing", map[string]string{"holder": "owner", "timing_bounds": "interval"}) ||
		voided.StartTimeUnixNano != opened.EndTimeUnixNano || voided.EndTimeUnixNano != move.EndTimeUnixNano {
		t.Fatalf("move did not close the direct owner hold: %+v", voided)
	}
}

func TestSharedRatificationTimingEndsSeparatelyForEachMember(t *testing.T) {
	collector := receiveTiming(t, nil)
	jev := &jev{picks: map[string]pick{"ratify": {"ratify", 0.62}}}
	f := newFactoryWith(t, jev, func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	group, first, second := f.sibling("ratification-gates")
	ratify := f.card("ratify")
	if len(ratify.Passed) != 1 || !ratify.Opened.Before(ratify.Held) {
		t.Fatalf("ratification did not wait on Jev before the owner: %+v", ratify)
	}
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		if strings.Contains(req.Turn.Note, "Ask the widgets question") {
			call(t, req, "ask", map[string]string{"workstream": first, "question": "Private widgets question?", "recommendation": "Private widgets recommendation"})
		}
		return "Handled.", nil
	})
	f.say(group, "Ask the widgets question")
	private := f.card("owner-question")
	f.post("/transition", server.TransitionRequest{Subject: first, To: "ratified"}, http.StatusOK)
	f.answer(ratify, "ratify", "")
	f.answer(private, "answer", "Private widgets answer.")

	hold := f.decisionSpan(collector, ratify, "answered", group)
	var earlierEnd string
	for _, member := range []string{first, second} {
		start := f.decisionSpan(collector, ratify, "gate-start", member)
		end := f.decisionSpan(collector, ratify, "gate-end", member)
		move := f.timingSpans(collector, "transition", map[string]string{"subject": member, "to": "ratified"}, 1)[0]
		for _, span := range []telemetrySpan{start, end} {
			if !span.matches("decision-timing", map[string]string{
				"gate": ratify.ID, "gate_kind": "ratification", "holder": "owner", "timing_bounds": "event",
				"workgroup": group, "workstream": member, "subject_kind": "workstream",
			}) || span.TraceID != move.TraceID {
				t.Fatalf("incorrect gate scope or fields for %s: %+v", member, span)
			}
		}
		assertDecisionBounds(t, start, ratify.Held, ratify.Held)
		if end.StartTimeUnixNano != end.EndTimeUnixNano || end.EndTimeUnixNano != move.EndTimeUnixNano {
			t.Fatalf("%s gate end does not match its transition: %+v", member, end)
		}
		if member == first {
			earlierEnd = end.EndTimeUnixNano
		} else if earlierEnd >= end.EndTimeUnixNano || end.EndTimeUnixNano != hold.EndTimeUnixNano {
			t.Fatalf("the two gate ends and closure were %s, %s, %s", earlierEnd, end.EndTimeUnixNano, hold.EndTimeUnixNano)
		}
	}
	privateHold := f.decisionSpan(collector, private, "answered", first)
	if privateHold.fields()["workstream"] != first || privateHold.fields()["gate"] != "" ||
		len(collector.matching("decision-timing", map[string]string{"decision": private.ID})) != 2 {
		t.Fatalf("private hold escaped its workstream: %+v", privateHold)
	}
}
