package checkselect

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/kpenfound/agentcore/jev/systemone"
)

const (
	ordinaryQuestion = 32_000
	ordinaryRequest  = 64_000
	longRequest      = 262_000
	maxBody          = 32 << 20
)

// Batch asks part of a stage's questions against the stage's shared state.
type Batch struct {
	Request systemone.Request
	Long    bool
}

// Batches partitions a stage before any questions are sent. It consumes the
// stage's questions and reports any supplementary material it drops.
func Batches(stage systemone.Request, model string, long bool) ([]Batch, []string, error) {
	if len(stage.Questions) == 0 {
		return nil, nil, nil
	}
	if len(stage.Questions) > MaxQuestions {
		return nil, nil, fmt.Errorf("more than %d questions", MaxQuestions)
	}
	state := maps.Clone(stage.State.(map[string]any))
	stage.State = state
	var dropped []string
	for {
		if batches := partition(stage, model, long); batches != nil {
			return batches, dropped, nil
		}
		removed := false
		for _, q := range stage.Questions {
			fields := q.Instructions.(map[string]any)
			if _, ok := fields["descriptions"]; ok {
				delete(fields, "descriptions")
				removed = true
			}
		}
		switch {
		case removed:
			dropped = append(dropped, "descriptions")
		case state["spec"] != nil:
			delete(state, "spec")
			dropped = append(dropped, "spec")
		case state["charter"] != nil:
			delete(state, "charter")
			dropped = append(dropped, "charter")
		default:
			return nil, dropped, fmt.Errorf("content too large")
		}
	}
}

func partition(stage systemone.Request, model string, long bool) []Batch {
	state, err := json.Marshal(stage.State)
	if err != nil || len(state) > longRequest || !long && len(state) > ordinaryQuestion {
		return nil
	}
	batches := []Batch{}
	remaining := 0
	for _, id := range slices.Sorted(maps.Keys(stage.Questions)) {
		q := stage.Questions[id]
		encoded, err := json.Marshal(map[string]systemone.Question{id: q})
		if err != nil {
			return nil
		}
		tokens := len(encoded)
		needsLong := len(state)+tokens > ordinaryQuestion
		if needsLong && (!long || len(state)+tokens > longRequest) {
			return nil
		}
		if len(batches) == 0 || tokens > remaining || batches[len(batches)-1].Long != needsLong {
			remaining = ordinaryRequest - len(state)
			if needsLong {
				remaining = longRequest - len(state)
			}
			batches = append(batches, Batch{Request: systemone.Request{State: stage.State, Questions: map[string]systemone.Question{}}, Long: needsLong})
		}
		batches[len(batches)-1].Request.Questions[id] = q
		remaining -= tokens
	}
	for _, b := range batches {
		body, err := b.Request.Body(model)
		if err != nil || len(body) > maxBody {
			return nil
		}
	}
	return batches
}
