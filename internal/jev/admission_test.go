package jev_test

import (
	"context"
	"testing"

	corejev "github.com/kpenfound/agentcore/jev"
	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/jev"
)

type admissionProvider struct {
	calls      int
	current    admission.Disposition
	alwaysFail bool
}

func (p *admissionProvider) Evaluate(context.Context, systemone.Request) (systemone.Response, error) {
	p.calls++
	if p.calls == 1 || p.alwaysFail {
		p.current = admission.Unknown
		return systemone.Response{}, &systemone.Error{Kind: systemone.KindUnavailable, Message: "temporary transport failure"}
	}
	return answer(0.9).Response, nil
}

func TestJudgmentRetryRefreshesAuthorityAndKeepsOccurrenceAcrossRestart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	settings := testSettings()
	p := &admissionProvider{current: admission.Actionable}
	makeJudge := func() *jev.Judge {
		return &jev.Judge{Config: func() config.Jev { return settings }, Provider: func(corejev.Settings, string) corejev.Provider { return p }, Getenv: func(string) string { return "key" }}
	}
	j := makeJudge()
	ctx := jev.WithAdmission(context.Background(), admission.Reference{}, func(context.Context, admission.Reference) error {
		if p.current != admission.Actionable {
			return &admission.Blocked{Assessment: admission.Assessment{Disposition: p.current, Complete: p.current != admission.Unknown, Explanation: "current judgment task"}}
		}
		return nil
	})
	first := j.Evaluate(ctx, f.repo, judgment("Done."))
	if first.Blocked == nil || first.Blocked.Assessment.Disposition != admission.Unknown || p.calls != 1 {
		t.Fatalf("unknown retry invoked model or became fallback: %+v calls=%d", first, p.calls)
	}
	records := f.records(t, first.ID)
	if last := records[len(records)-1]; last.State != jev.StateDeferred || last.Attempt != 1 {
		t.Fatalf("interrupted actual invocation lost accounting: %+v", last)
	}
	for range 3 {
		f.reopen(t)
		held := makeJudge().Evaluate(ctx, f.repo, judgment("Done."))
		if held.Blocked == nil || held.ID != first.ID || p.calls != 1 {
			t.Fatalf("unknown consumed retries or identity: %+v calls=%d", held, p.calls)
		}
	}
	p.current = admission.Actionable
	next := makeJudge().Evaluate(ctx, f.repo, judgment("Done."))
	if next.Outcome != jev.Accepted || next.ID != first.ID || p.calls != 2 {
		t.Fatalf("original judgment did not resume: %+v calls=%d", next, p.calls)
	}
	p.current = admission.Obsolete
	replay := makeJudge().Evaluate(ctx, f.repo, judgment("Done."))
	if !replay.Recovered || replay.ID != first.ID || p.calls != 2 {
		t.Fatalf("recorded result was not reused before admission: %+v", replay)
	}
}

func TestJudgmentOccurrenceKeepsInterruptionBoundWhenRequestDetailsChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	settings := testSettings()
	p := &admissionProvider{current: admission.Actionable, alwaysFail: true}
	makeJudge := func() *jev.Judge {
		return &jev.Judge{Config: func() config.Jev { return settings }, Provider: func(corejev.Settings, string) corejev.Provider { return p }, Getenv: func(string) string { return "key" }}
	}
	ctx := jev.WithAdmission(context.Background(), admission.Reference{}, func(context.Context, admission.Reference) error {
		if p.current != admission.Actionable {
			return &admission.Blocked{Assessment: admission.Assessment{Disposition: p.current, Explanation: "current occurrence is unavailable"}}
		}
		return nil
	})
	for _, state := range []string{"first snapshot", "later snapshot"} {
		p.current = admission.Actionable
		req := judgment(state)
		req.Occurrence = &jev.Occurrence{Kind: string(jev.KindRatification), Key: jev.RatificationKey(1, 1, 1)}
		d := makeJudge().Evaluate(ctx, f.repo, req)
		if d.Blocked == nil {
			t.Fatalf("deferred invocation was not retained: %+v", d)
		}
		f.reopen(t)
	}
	p.current = admission.Actionable
	req := judgment("another snapshot")
	req.Occurrence = &jev.Occurrence{Kind: string(jev.KindRatification), Key: jev.RatificationKey(1, 1, 1)}
	d := makeJudge().Evaluate(ctx, f.repo, req)
	if d.Reason != jev.ReasonInterrupted || p.calls != 2 {
		t.Fatalf("new request reset occurrence bound: %+v calls=%d", d, p.calls)
	}
}
