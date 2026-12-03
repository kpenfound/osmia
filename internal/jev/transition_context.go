package jev

import (
	"bytes"
	"encoding/json"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/decisioncontext"
)

// ComposeTransition retains structured state and all transition questions while
// composing collected evidence within full-request trace retention.
func ComposeTransition(model string, req TransitionRequest, in decisioncontext.Input) (TransitionRequest, decisioncontext.Output, error) {
	questions, _, err := transitionQuestions(req)
	if err != nil {
		return TransitionRequest{}, decisioncontext.Output{}, err
	}
	raw, err := json.Marshal(req.State)
	if err != nil {
		return TransitionRequest{}, decisioncontext.Output{}, err
	}
	var state map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&state); err != nil {
		return TransitionRequest{}, decisioncontext.Output{}, err
	}
	if state == nil {
		state = map[string]any{}
	}
	in.Options = nil
	for _, o := range req.Options {
		in.Options = append(in.Options, decisioncontext.Option{Name: o.Name, Description: o.Description})
	}
	out, err := decisioncontext.Build(in, decisioncontext.Budget{MaxBytes: maxRecordedRequest, RequestBytes: func(context string) (int, error) {
		state["context"] = context
		body, err := (systemone.Request{State: state, Questions: questions}).Body(model)
		return len(body), err
	}})
	if err != nil {
		return TransitionRequest{}, out, err
	}
	state["context"] = out.State
	req.State = state
	req.Sources = nil
	for _, s := range out.Sources {
		req.Sources = append(req.Sources, Source{Kind: s.Kind, ID: s.ID, Revision: s.Revision})
	}
	return req, out, nil
}
