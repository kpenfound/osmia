package trace

import (
	"fmt"

	"github.com/kpenfound/osmia/internal/admission"
)

// TaskOrigin follows completed response and answered-question provenance in one
// thread. It returns whether the request is a continuation. It does not decide
// whether the original task or question is still eligible.
func (r *Repository) TaskOrigin(req TurnRequest) (TurnRequest, bool, error) {
	th, err := r.Thread(req.Workstream, req.AgentID)
	if err != nil {
		return TurnRequest{}, false, err
	}
	asked, err := r.Questions(req.Workstream)
	if err != nil {
		return TurnRequest{}, false, err
	}
	return taskOrigin(th, asked, req)
}

func taskOrigin(th Thread, asked []QuestionState, req TurnRequest) (TurnRequest, bool, error) {
	target := req
	continued := false
	seen := map[string]bool{}
	reference := req.Task
	for {
		if seen[req.ID] {
			return TurnRequest{}, true, fmt.Errorf("task continuation ancestry is cyclic")
		}
		seen[req.ID] = true
		if req.Project != target.Project || req.Workstream != target.Workstream || req.AgentID != target.AgentID ||
			req.ThreadID != target.ThreadID || req.Unit != target.Unit || req.ThreadID != th.Identity.ThreadID {
			return TurnRequest{}, true, fmt.Errorf("task continuation target does not match its origin")
		}
		if req.Task != (admission.Reference{}) {
			if reference != (admission.Reference{}) && reference != req.Task {
				return TurnRequest{}, true, fmt.Errorf("task continuation delivery does not match its origin")
			}
			reference = req.Task
		}
		var parent *QueuedTurn
		for i, q := range th.Turns {
			if q.Response != nil && q.Response.ID == req.Cause {
				parent = &th.Turns[i]
				break
			}
		}
		if parent == nil {
			answer := req.Actor == (Actor{Kind: "service", ID: "questions"})
			for _, q := range asked {
				if req.Cause != QuestionSubject(q.Asked.ID)+"_"+QuestionAnswered {
					continue
				}
				answer = true
				if req.TurnID != "answer_"+q.Asked.ID || q.State != QuestionAnswered || q.Ruling == nil ||
					q.Asked.AskedBy.ID != req.AgentID || q.Asked.Thread != req.ThreadID || q.Asked.Unit != req.Unit {
					return TurnRequest{}, true, fmt.Errorf("question continuation has no matching answered origin")
				}
				for i, turn := range th.Turns {
					if turn.Request.TurnID == q.Asked.Turn && turn.Request.ID == q.Asked.Cause {
						parent = &th.Turns[i]
						break
					}
				}
				break
			}
			if answer && parent == nil {
				return TurnRequest{}, true, fmt.Errorf("question continuation origin is unavailable")
			}
		}
		if req.ParentTurn != "" && (parent == nil || parent.Request.TurnID != req.ParentTurn) {
			return TurnRequest{}, true, fmt.Errorf("task continuation parent is unavailable or mismatched")
		}
		if parent == nil {
			if reference != req.Task {
				return TurnRequest{}, true, fmt.Errorf("task continuation has no original delivery")
			}
			return req, continued, nil
		}
		continued = true
		if parent.CompletedAt.IsZero() || parent.Response == nil {
			return TurnRequest{}, true, fmt.Errorf("task continuation parent effects are not reconciled")
		}
		req = parent.Request
	}
}
