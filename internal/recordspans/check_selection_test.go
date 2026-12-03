package recordspans

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var checkKeys = []string{"osmia.check.decide_ms", "osmia.check.run_ms", "osmia.check.total", "osmia.check.selection", "osmia.check.selection_reason"}

func checkAttrs(s tracetest.SpanStub) map[string]string {
	got := map[string]string{}
	for _, key := range checkKeys {
		if v, ok := value(s, key); ok {
			got[key] = v.String()
		}
	}
	return got
}

func full(reason string) *api.CheckSelection { return &api.CheckSelection{Mode: "full", Reason: reason} }

func timed(launched, ended time.Duration) *api.CheckExecution {
	return &api.CheckExecution{LaunchedAt: minute(5).Add(launched), EndedAt: minute(5).Add(ended)}
}

func TestTheSelectionWordsAreTheContracts(t *testing.T) {
	if want := []string{"selected", "full"}; !slices.Equal(CheckSelectionModes, want) {
		t.Errorf("modes %q, want %q", CheckSelectionModes, want)
	}
	want := []string{"unconfigured", "unlisted", "no_checks", "too_many_checks", "change_too_large", "refused",
		"declined", "cooling_down", "timeout", "rate_limited", "unavailable", "rejected", "unusable", "interrupted", "unrecorded", "cancelled", "requested"}
	if !slices.Equal(CheckSelectionReasons, want) {
		t.Errorf("reasons %q, want %q", CheckSelectionReasons, want)
	}
}

func TestCheckRunSpansCarryTheSelectionAndTimesTheyKnow(t *testing.T) {
	total, none := 12, 0
	type attrs = map[string]string
	type run struct {
		name      string
		selection *api.CheckSelection
		execution *api.CheckExecution
		want      attrs
	}
	ran := timed(1500*time.Millisecond, time.Minute)
	times := func(more attrs) attrs {
		out := attrs{"osmia.check.decide_ms": "1500", "osmia.check.run_ms": "58500"}
		maps.Copy(out, more)
		return out
	}
	resumed := *ran
	resumed.Resumed = true
	runs := []run{
		{"selected", &api.CheckSelection{Mode: "selected", Total: &total}, ran, times(attrs{"osmia.check.selection": "selected", "osmia.check.total": "12"})},
		{"a selected run's reason", &api.CheckSelection{Mode: "selected", Reason: "refused"}, ran, times(attrs{"osmia.check.selection": "selected"})},
		{"no listed checks", &api.CheckSelection{Mode: "full", Reason: "no_checks", Total: &none}, ran, times(attrs{"osmia.check.selection": "full", "osmia.check.selection_reason": "no_checks", "osmia.check.total": "0"})},
		{"an unknown reason", full("diff_unreadable"), ran, times(attrs{"osmia.check.selection": "full"})},
		{"no reason", full(""), ran, times(attrs{"osmia.check.selection": "full"})},
		{"an unknown mode", &api.CheckSelection{Mode: "partial", Reason: "refused", Total: &total}, ran, times(attrs{"osmia.check.total": "12"})},
		{"no selection", nil, ran, times(nil)},
		{"never launched", &api.CheckSelection{Mode: "full", Reason: "refused", Total: &total}, nil, attrs{"osmia.check.total": "12"}},
		{"no launch time", full("refused"), &api.CheckExecution{EndedAt: minute(6)}, attrs{}},
		{"no end time", full("refused"), &api.CheckExecution{LaunchedAt: minute(6)}, attrs{"osmia.check.decide_ms": "60000", "osmia.check.selection": "full", "osmia.check.selection_reason": "refused"}},
		{"launched at once", full("unconfigured"), timed(0, 0), attrs{"osmia.check.decide_ms": "0", "osmia.check.run_ms": "0", "osmia.check.selection": "full", "osmia.check.selection_reason": "unconfigured"}},
		{"a clock that went back", full("unconfigured"), timed(-time.Second, -2*time.Second), attrs{"osmia.check.selection": "full", "osmia.check.selection_reason": "unconfigured"}},
		{"resumed", full("declined"), &resumed, attrs{"osmia.check.run_ms": "58500", "osmia.check.selection": "full", "osmia.check.selection_reason": "declined"}},
		{"requested", full("requested"), ran, attrs{"osmia.check.run_ms": "58500", "osmia.check.selection": "full", "osmia.check.selection_reason": "requested"}},
	}
	for _, reason := range CheckSelectionReasons {
		if reason != "requested" {
			runs = append(runs, run{"reason " + reason, full(reason), ran, times(attrs{"osmia.check.selection": "full", "osmia.check.selection_reason": reason})})
		}
	}
	for _, kind := range []string{CheckUnit, CheckSession, CheckFinal} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			for i, r := range runs {
				n := i + 1
				id, file := fmt.Sprintf("%s-checks-%d", kind, n), fmt.Sprintf("checks-%d.json", n)
				switch kind {
				case CheckUnit:
					h.document(id, "units/u1/"+file, minute(9), checks, "u1", execution.UnitCheckRun{Unit: "u1", Run: n, Status: "passed", Selection: r.selection, Execution: r.execution, StartedAt: minute(5), FinishedAt: minute(9)})
				case CheckSession:
					h.document(id, "session-checks/"+file, minute(9), owner, "", api.SessionCheckRun{Run: n, Kind: "full", Status: "passed", Selection: r.selection, Execution: r.execution, StartedAt: minute(5), FinishedAt: minute(9)})
				case CheckFinal:
					h.document(id, "final/"+file, minute(9), checks, "", map[string]any{"review": n, "status": "passed", "selection": r.selection, "execution": r.execution, "started_at": minute(5), "finished_at": minute(9)})
				}
			}
			spans := named(h.spans(), "osmia.check.run")
			if len(spans) != len(runs) {
				t.Fatalf("%d check run spans, want %d", len(spans), len(runs))
			}
			for i, r := range runs {
				want := r.want
				if kind == CheckFinal {
					want = attrs{}
				}
				if got := checkAttrs(spans[i]); !maps.Equal(got, want) {
					t.Errorf("%s: sent %v, want %v", r.name, got, want)
				}
			}
		})
	}
}

func TestCheckTimesAndTotalAreIntegers(t *testing.T) {
	h := newHarness(t)
	total := 3
	h.document("unit-u1-checks-1", "units/u1/checks-1.json", minute(9), checks, "u1", execution.UnitCheckRun{Unit: "u1", Run: 1, Status: "passed", Selection: &execution.CheckSelection{Mode: "full", Reason: "declined", Total: &total}, Execution: timed(time.Second, time.Minute), StartedAt: minute(5), FinishedAt: minute(9)})
	s := named(h.spans(), "osmia.check.run")[0]
	for i, key := range checkKeys {
		want := attribute.INT64
		if i > 2 {
			want = attribute.STRING
		}
		if v, ok := value(s, key); !ok || v.Type() != want {
			t.Errorf("%s is %v, want %v", key, v.Type(), want)
		}
	}
}

func TestTheNewFieldsChangeNothingElseOfACheckRunSpan(t *testing.T) {
	covered, total := 2, 3
	spansOf := func(selection api.CheckSelection, execution *api.CheckExecution) tracetest.SpanStub {
		h := newHarness(t)
		h.document("unit-u1-checks-1", "units/u1/checks-1.json", minute(9), checks, "u1", map[string]any{"unit": "u1", "run": 1, "status": "failed", "selection": selection, "execution": execution, "started_at": minute(5), "finished_at": minute(9)})
		return named(h.spans(), "osmia.check.run")[0]
	}
	before := spansOf(api.CheckSelection{Mode: "full", Reason: "declined", Covered: &covered}, nil)
	after := spansOf(api.CheckSelection{Mode: "full", Reason: "declined", Covered: &covered, Total: &total}, timed(time.Second, time.Minute))
	if got := checkAttrs(before); len(got) != 0 {
		t.Errorf("a record without the new fields sends %v", got)
	}
	if got := checkAttrs(after); len(got) != len(checkKeys) {
		t.Errorf("a record with the new fields sends %v", got)
	}
	kept := slices.DeleteFunc(slices.Clone(after.Attributes), func(kv attribute.KeyValue) bool { return slices.Contains(checkKeys, string(kv.Key)) })
	if !reflect.DeepEqual(kept, before.Attributes) {
		t.Errorf("existing attributes are %v, want %v", kept, before.Attributes)
	}
	if after.Name != before.Name || !after.StartTime.Equal(before.StartTime) || !after.EndTime.Equal(before.EndTime) || after.SpanContext.SpanID() != before.SpanContext.SpanID() || after.SpanContext.TraceID() != before.SpanContext.TraceID() || after.Parent.SpanID() != before.Parent.SpanID() || after.Status != before.Status {
		t.Errorf("span %s, want %s", describe(after), describe(before))
	}
}

func TestRecordsWrittenWithoutTheNewFieldsSendNone(t *testing.T) {
	h := newHarness(t)
	covered := 2
	h.document("unit-u1-checks-1", "units/u1/checks-1.json", minute(9), checks, "u1", execution.UnitCheckRun{Unit: "u1", Run: 1, Status: "passed", Selection: &execution.CheckSelection{Mode: "selected", Links: []string{"dag+check://x"}, Covered: &covered}, StartedAt: minute(5), FinishedAt: minute(9)})
	h.document("session-checks-1", "session-checks/checks-1.json", minute(9), owner, "", api.SessionCheckRun{Run: 1, Kind: "full", Status: "passed", Selection: full("unconfigured"), StartedAt: minute(5), FinishedAt: minute(9)})
	h.document("final-checks-1", "final/checks-1.json", minute(9), checks, "", delivery.FinalCheckRun{Review: 1, Status: "passed", StartedAt: minute(5), FinishedAt: minute(9)})
	spans := named(h.spans(), "osmia.check.run")
	if len(spans) != 3 {
		t.Fatalf("%d check run spans, want 3", len(spans))
	}
	for _, s := range spans {
		if got := checkAttrs(s); len(got) != 0 {
			t.Errorf("%s run sends %v", str(s, telemetry.KeyKind), got)
		}
	}
}
