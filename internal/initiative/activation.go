package initiative

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/memory"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/traces"
	"github.com/kpenfound/osmia/internal/turns"
)

type reviewReader interface {
	RecentReviews(context.Context, string) ([]pulls.ReviewedPull, error)
}

type service struct {
	factory *flow.Factory
	traces  traces.Reader
}

// Register binds the initiative turn to the advocate role and the project's
// readers. The advocate's issues and reviews are read only through the clients
// of the project's own repository host.
func Register(factory *flow.Factory, telemetry traces.Reader) {
	svc := service{factory: factory, traces: telemetry}
	factory.Turns.Register(turns.Type{Name: "initiative", Role: "advocate", Outcome: true, Started: svc.start, Prepare: svc.prepare, Failure: failure})
	factory.WhenTurnEnds("initiative", func(tx *store.Tx, turn store.Turn) error {
		var result conclusion
		if err := json.Unmarshal(turn.Report, &result); err != nil {
			return err
		}
		return result.end(tx, turn)
	})
}

type event struct {
	Initiative string    `json:"initiative"`
	Activation string    `json:"activation"`
	Event      string    `json:"event"`
	Input      string    `json:"input,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	Started    time.Time `json:"started,omitzero"`
	Design     string    `json:"design,omitempty"`
	Work       string    `json:"work,omitempty"`
	Suggestion string    `json:"suggestion,omitempty"`
}

func (entry event) record(tx *store.Tx, turn store.Turn, summary string) error {
	entry.Initiative, entry.Activation = turn.Subject, turn.ID
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return tx.AppendActivity(store.Event{Subject: turn.Subject, Project: turn.Project, Actor: turn.Role, Summary: summary, Body: body})
}

func (svc service) unavailable(input string, project flow.ProjectData) string {
	switch input {
	case "telemetry":
		if err := svc.traces.Available(project.TelemetryServices); err != nil {
			return err.Error()
		}
	case "issues":
		if _, ok := svc.factory.IssuesOf(project); !ok {
			return "issues need a service credential"
		}
	case "reviews":
		_, why := svc.reviews(project)
		return why
	}
	return ""
}

func (svc service) reviews(project flow.ProjectData) (reviewReader, string) {
	host := cmp.Or(project.Host, flow.GitHubHost)
	client := svc.factory.PullsOf(project)
	reader, reads := client.(reviewReader)
	switch {
	case reads && pulls.Credentialed(client):
		return reader, ""
	case host == flow.GitHubHost:
		return nil, "GitHub reviews need a credentialed reader"
	case client != nil && !reads:
		return nil, fmt.Sprintf("reading reviews from the repository host %s is not supported", host)
	default:
		return nil, fmt.Sprintf("the repository host %s has no credentialed client to read reviews with", host)
	}
}

func (svc service) start(tx *store.Tx, turn *store.Turn) error {
	if turn.Note != "" {
		return nil
	}
	def, err := tx.Reader().Initiative(turn.Subject)
	if err != nil {
		return err
	}
	snapshot, err := json.Marshal(def)
	if err != nil {
		return err
	}
	turn.Note = string(snapshot)
	interval, err := time.ParseDuration(def.Interval)
	if err != nil {
		return err
	}
	def.Last, def.Next = tx.Now(), tx.Now().Add(interval)
	if err := tx.SaveInitiative(def); err != nil {
		return err
	}
	if err := (event{Event: "started"}).record(tx, *turn, def.Name); err != nil {
		return err
	}
	_, project, err := svc.factory.Project(tx.Reader(), def.Project)
	if err != nil {
		return err
	}
	for _, input := range def.Inputs {
		if why := svc.unavailable(input, project); why != "" {
			if err := (event{Event: "unavailable", Input: input}).record(tx, *turn, why); err != nil {
				return err
			}
		}
	}
	return nil
}

func failure(tx *store.Tx, turn store.Turn, final bool) error {
	if err := (event{Event: "attempt-failed"}).record(tx, turn, fmt.Sprintf("Attempt %d: %s", turn.Attempt, turn.Error)); err != nil {
		return err
	}
	if !final {
		return nil
	}
	return (conclusion{Outcome: "failed", Reason: turn.Error}).end(tx, turn)
}

type conclusion struct {
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason"`
	Findings   string `json:"findings"`
	Work       string `json:"work,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
	Design     string `json:"design,omitempty"`
}

func (result conclusion) end(tx *store.Tx, turn store.Turn) error {
	def, err := tx.Reader().Initiative(turn.Subject)
	if err != nil {
		return err
	}
	if result.Findings != "" {
		if err := (event{Event: "finding"}).record(tx, turn, result.Findings); err != nil {
			return err
		}
	}
	return (event{Event: "ended", Outcome: result.Outcome, Started: def.Last, Design: result.Design, Work: result.Work, Suggestion: result.Suggestion}).record(tx, turn, result.Reason)
}

type activation struct {
	service
	turn         store.Turn
	def          store.Initiative
	project      flow.ProjectData
	charter      string
	view         string
	listed       map[string]bool
	suggestions  map[string]bool
	observations map[string]observation
}

func (svc service) prepare(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
	run := &activation{service: svc, turn: turn, observations: map[string]observation{}}
	if err := json.Unmarshal([]byte(turn.Note), &run.def); err != nil {
		return turns.Prepared{}, err
	}
	var project store.Subject
	err := svc.factory.Store.View(ctx, func(reader *store.Reader) (err error) {
		project, run.project, err = svc.factory.Project(reader, turn.Project)
		if err != nil {
			return err
		}
		charter, err := reader.Document(turn.Project, "charter.md", 0)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		run.charter = charter.Content
		return nil
	})
	if err != nil {
		return turns.Prepared{}, err
	}
	view, release, err := svc.factory.BaseView(ctx, turn, run.project)
	if err != nil {
		return turns.Prepared{}, err
	}
	run.view = view
	last := "never"
	if !run.def.Last.IsZero() {
		last = run.def.Last.Format(time.RFC3339Nano)
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Project: %s (%s), %s\nInitiative: %s\nConcern: %s\nInterval: %s\nLast activation: %s\nInputs: %d selected\n", project.Name, project.ID, svc.factory.ProjectFacts(run.project), run.def.Name, run.def.Concern, run.def.Interval, last, len(run.def.Inputs))
	tools := run.tools()
	for _, input := range run.def.Inputs {
		status := "available"
		if why := svc.unavailable(input, run.project); why != "" {
			status = "unavailable: " + why
		}
		fmt.Fprintf(&prompt, "- %s: %s\n", input, status)
		tools = append(tools, run.input(input))
	}
	fmt.Fprintf(&prompt, "\n%s## Project charter\n\n%s", svc.factory.RunningFactory(), run.charter)
	for _, tool := range svc.factory.MemoryTools(turn.Project) {
		tools = append(tools, run.memoryTool(tool))
	}
	var mu sync.Mutex
	for index, tool := range tools {
		tools[index].Call = func(ctx context.Context, data json.RawMessage) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return tool.Call(ctx, data)
		}
	}
	return turns.Prepared{Prompt: prompt.String(), View: view, Release: release, Tools: tools}, nil
}

func (run *activation) memoryTool(tool turns.Tool) turns.Tool {
	name, call := tool.Name, tool.Call
	tool.Call = func(ctx context.Context, data json.RawMessage) (string, error) {
		bounded, cancel := context.WithTimeout(ctx, readLimit(ctx))
		defer cancel()
		answer, err := call(bounded, data)
		kind, summary := "input", fmt.Sprintf("%s returned %d bytes", name, len(answer))
		if err != nil {
			kind, summary = "unavailable", name+": "+memory.FailureReason(err)
		}
		if logErr := run.log(ctx, kind, "memory", summary); logErr != nil {
			slog.ErrorContext(ctx, "record project memory activity", "activation", run.turn.ID, "error", logErr)
		}
		return answer, err
	}
	return tool
}
