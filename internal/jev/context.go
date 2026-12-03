package jev

import (
	"fmt"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/decisioncontext"
)

// ComposeDecision builds a request from collected evidence, bounded by full-body
// trace retention. It uses the same legal options and question as Decide,
// including implicit deferral. It neither reads records nor asks Jev. Callers
// retain occurrence lookup and eligibility checks before collecting evidence.
// On error the request is zero; Output holds diagnostics for the existing
// collector-error or owner/manager fallback path. Incomplete evidence is
// distinguishable with decisioncontext.ErrIncomplete from serialization,
// transport and decisioncontext.ErrBudget failures.
func ComposeDecision(model string, req DecisionRequest, in decisioncontext.Input) (DecisionRequest, decisioncontext.Output, error) {
	if !req.Kind.Valid() {
		return DecisionRequest{}, decisioncontext.Output{}, fmt.Errorf("unknown decision kind %q", req.Kind)
	}
	options, err := decisionOptions(req.Options, alwaysDefers[req.Kind])
	if err != nil {
		return DecisionRequest{}, decisioncontext.Output{}, err
	}
	in.Options = make([]decisioncontext.Option, 0, len(options))
	for _, o := range options {
		in.Options = append(in.Options, decisioncontext.Option{Name: o.Name, Description: o.Description})
	}
	out, err := decisioncontext.Build(in, decisioncontext.Budget{
		MaxBytes: maxRecordedRequest,
		RequestBytes: func(state string) (int, error) {
			body, err := decisionPrompt(req.Kind, state, options).Body(model)
			return len(body), err
		},
	})
	if err != nil {
		return DecisionRequest{}, out, err
	}
	req.State = out.State
	req.Sources = make([]Source, 0, len(out.Sources))
	for _, s := range out.Sources {
		req.Sources = append(req.Sources, Source{Kind: s.Kind, ID: s.ID, Revision: s.Revision})
	}
	return req, out, nil
}

func decisionPrompt(kind DecisionKind, state string, options []DecisionOption) systemone.Request {
	choices := make([]systemone.Option, 0, len(options))
	for _, o := range options {
		choices = append(choices, systemone.Option{Name: o.Name, Description: o.Description})
	}
	question := systemone.Choice(kinds[kind].instructions, choices...)
	return systemone.Request{State: state, Questions: map[string]systemone.Question{questionID: question}}
}
