package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestGateWorkerReusesEarlierTaskAnswersBeforeCollectingChangedEvidence(t *testing.T) {
	t.Parallel()
	for _, confidence := range []float64{0.6, 0.97} {
		t.Run(fmt.Sprint(confidence), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			provider := &gateJev{confidence: 0.99}
			f := newGateFixture(t, provider)
			g := f.gate(jev.KindRatification, jev.RatificationKey(1, 1, 1), "ratify")
			id := "judgment_fixture_v1"
			record := jev.Record{Task: g.gate.Kind.Task(), Version: 1, State: jev.StateAccepted, Model: "historical-model",
				Occurrence: &jev.Occurrence{Kind: string(g.gate.Kind), Key: g.gate.Key, Threshold: 0.9},
				Answers:    map[string]systemone.Answer{"decision": jevtest.Choice("ratify", confidence, confidence, jev.Defer)}}
			body, err := json.Marshal(record)
			fixturekit.Must(t, err)
			fixturekit.Must(t, f.repo.RecordDocuments(ctx, []trace.Document{{
				Header: trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1,
					Project: f.repo.Project(), Workstream: fixturekit.Stream, At: f.now(), Actor: trace.Actor{Kind: "service", ID: jev.Role}, Cause: g.gate.Cause},
				Path: jev.Path(id), Content: string(body),
			}}))
			g.gate.State = func(context.Context) (string, []jev.Source, error) {
				t.Error("recorded occurrence tried collecting changed or unavailable evidence")
				return "", nil, decisioncontext.ErrIncomplete
			}
			for range 2 {
				f.restart(provider)
				f.w.handle(ctx, g.gate)
			}
			res := f.result(t, g)
			wantStatus, wantApplied := jev.Nonbinding, int32(0)
			if confidence >= 0.9 {
				wantStatus, wantApplied = jev.Binding, 1
			}
			if res.Status != wantStatus || res.Judgment != id || res.Confidence != confidence || res.Threshold != 0.9 || g.applied.Load() != wantApplied || len(provider.Requests()) != 0 {
				t.Fatalf("reused result %+v, applied %d, requests %d", res, g.applied.Load(), len(provider.Requests()))
			}
		})
	}
}

func TestGateWorkerKeepsEvidenceProviderAndApplicationDiagnosticsDistinct(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"incomplete", "provider failure", "oversize", "defer", "below threshold", "refused"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			provider := &gateJev{confidence: 0.99}
			f := newGateFixture(t, provider)
			var logs bytes.Buffer
			f.s.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			g := f.gate(jev.KindRatification, jev.RatificationKey(1, 1, 1), "ratify")
			status, reason, requests, applied := jev.Nonbinding, jev.Reason(""), 1, int32(0)
			switch scenario {
			case "incomplete":
				status, requests = jev.None, 0
				g.gate.State = func(context.Context) (string, []jev.Source, error) {
					return "", nil, fmt.Errorf("%w: pinned plan revision 3 is missing", decisioncontext.ErrIncomplete)
				}
			case "provider failure":
				status, reason, requests = jev.FallbackOnly, jev.ReasonUnavailable, 2
				provider.wait = func(context.Context, string) error { return errors.New("provider disconnected") }
			case "oversize":
				status, reason, requests = jev.FallbackOnly, jev.ReasonRejected, 0
				g.gate.State = func(context.Context) (string, []jev.Source, error) { return strings.Repeat("x", 80*1024), nil, nil }
			case "defer":
				provider.pick = func(string, []string) string { return jev.Defer }
			case "below threshold":
				provider.confidence = 0.6
			case "refused":
				status, applied = jev.Binding, applyAttempts
				g.refuse = &intake.APIError{Code: intake.Conflict, Message: "pinned proposal changed"}
			}
			f.w.handle(context.Background(), g.gate)
			res := f.result(t, g)
			if res.Status != status || res.Reason != reason || len(provider.Requests()) != requests || g.applied.Load() != applied {
				t.Fatalf("result %+v, requests %d, applied %d, logs %s", res, len(provider.Requests()), g.applied.Load(), logs.String())
			}
			switch scenario {
			case "incomplete":
				if res.Recorded || !strings.Contains(logs.String(), "incomplete-evidence") || !strings.Contains(logs.String(), "pinned plan revision 3") {
					t.Fatalf("missing collection diagnostic: %+v %s", res, logs.String())
				}
			case "provider failure", "oversize":
				if !res.Recorded || res.Detail == "" || res.Deferred || res.Confidence != 0 {
					t.Fatalf("failure presented as an answer: %+v", res)
				}
			case "defer":
				if !res.Deferred || res.Confidence != 0.99 || res.Pick != "" {
					t.Fatalf("explicit defer lost: %+v", res)
				}
			case "below threshold":
				if res.Deferred || res.Pick != "ratify" || res.Confidence != 0.6 || res.Threshold != 0.9 {
					t.Fatalf("below-threshold answer lost: %+v", res)
				}
			case "refused":
				if res.Refused != "pinned proposal changed" || res.Confidence != 0.99 || res.Pick != "ratify" {
					t.Fatalf("application refusal lost: %+v", res)
				}
			}
			_, record, found := decisionJudgment(t, f.repo, fixturekit.Stream, g.gate.Kind, g.gate.Key)
			if scenario != "incomplete" && (!found || record.State == jev.StateStarted) {
				t.Fatalf("final diagnostic not persisted: %+v", record)
			}
		})
	}
}
