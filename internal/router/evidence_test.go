package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/decisioncontext"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/jev/jevfixture"
	"github.com/kpenfound/osmia/internal/router"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestTransitionRetainsLateAndFencedConstraintsAndStructuredFacts(t *testing.T) {
	f := newFx(t, &jevfixture.Transitions{})
	f.seed("checking")
	x := f.exit()
	constraint := "OWNER HOLD: validation must remain enabled."
	x.Evidence.Records = []router.Entry{{Kind: "ruling", ID: "owner-ruling", Revision: 7, Text: strings.Repeat("evidence ", 700) + "\n```\n" + constraint + "\n```"}}
	x.Evidence.Facts["rules"] = []string{"budget", "plateau"}
	x.Evidence.Facts["observed_version"] = uint64(18446744073709551615)
	res := route(t, f, x)
	if res.Outcome != router.OutcomeFollowed {
		t.Fatalf("result: %+v", res)
	}
	state, _ := request(t, f.provider, 0)
	body, err := json.Marshal(state)
	if err != nil || !strings.Contains(string(body), constraint) || !strings.Contains(string(body), "```") || !strings.Contains(string(body), `"rules":["budget","plateau"]`) {
		t.Fatalf("retained evidence: %s, %v", body, err)
	}
	sent, err := f.provider.TransitionRequests()[0].Body("jev-test")
	if err != nil || !strings.Contains(string(sent), "18446744073709551615") {
		t.Fatalf("numeric fact changed: %s, %v", sent, err)
	}
	docs, err := trace.Read[trace.Document](f.repo, streamID)
	if err != nil {
		t.Fatal(err)
	}
	var rec jev.Record
	for _, d := range docs {
		if d.ID == res.Judgment {
			if err := json.Unmarshal([]byte(d.Content), &rec); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(rec.Request) != rec.RequestBytes || len(rec.Request) > 64<<10 || rec.Version != jev.TransitionVersion {
		t.Fatalf("retention: %+v", rec)
	}
	found := false
	for _, s := range rec.Sources {
		if s.Kind == "ruling" && s.ID == "owner-ruling" && s.Revision == 7 {
			found = true
		}
	}
	if !found {
		t.Fatalf("sources: %+v", rec.Sources)
	}
}

func TestIncompleteTransitionEvidenceDoesNotAskOrDepart(t *testing.T) {
	for _, availability := range []decisioncontext.Availability{decisioncontext.Missing, decisioncontext.Unreadable, decisioncontext.Stale, decisioncontext.Truncated} {
		t.Run(string(availability), func(t *testing.T) {
			f := newFx(t, departing("checking", 0.99))
			f.seed("checking")
			x := f.exit()
			x.Evidence.Sections = []decisioncontext.Section{{Label: "Binding ruling", Source: decisioncontext.Source{Kind: "ruling", ID: "r1", Revision: 2}, Required: true, Availability: availability, Detail: "Recover the complete ruling at revision 2."}}
			res := route(t, f, x)
			if !res.Committed || res.Target != x.Default || res.Rule != "fallback:incomplete-evidence" || len(f.provider.TransitionRequests()) != 0 {
				t.Fatalf("result: %+v; requests %d", res, len(f.provider.TransitionRequests()))
			}
		})
	}
}

func TestRecordedTransitionAnswersSurviveUnavailableCollectionAfterRestart(t *testing.T) {
	f := newFx(t, departing("checking", 0.95))
	f.seed("checking")
	x := f.exit()
	req := jev.TransitionRequest{Scope: coreadapter.Scope{Project: string(projectID), Workstream: string(streamID), Unit: unitID}, Cause: x.Cause, Occurrence: router.OccurrenceKey(x), State: map[string]any{"default": x.Default},
		Options:   []jev.TransitionOption{{Name: x.Default, Description: "Send back."}, {Name: "checking", Description: "Retry."}},
		Questions: []jev.TransitionQuestion{{Name: "environment", Instructions: "The failure is environmental."}}}
	result := f.judge.DecideTransition(context.Background(), f.repo, req)
	if !result.Answered {
		t.Fatalf("judgment: %+v", result)
	}
	f.restart()
	x = f.exit()
	f.router.Collect = func(context.Context, router.Exit) ([]decisioncontext.Section, error) {
		return nil, errors.New("unreadable after restart")
	}
	res := route(t, f, x)
	if !res.Committed || res.Target != "checking" || res.Outcome != router.OutcomeDeparted || res.Judgment != result.Judgment || len(f.provider.TransitionRequests()) != 1 {
		t.Fatalf("reused result: %+v", res)
	}
}
