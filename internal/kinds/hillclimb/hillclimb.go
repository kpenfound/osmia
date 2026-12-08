// Package hillclimb is the workstream kind that improves one measured number
// by repeated attempts. A builder builds an evaluator, the service calibrates
// it, the owner approves it, and then each attempt is kept only when the
// evaluator's number improves by the margin the climb spec sets.
package hillclimb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

// SpecPath is the one document of a Hill Climb workstream.
const SpecPath = "climb-spec.json"

// Climb is the subject kind of a workstream's climb.
const Climb machine.Kind = "climb"

// Climb states.
const (
	Evaluator   machine.State = "evaluator"
	Calibrating machine.State = "calibrating"
	Awaiting    machine.State = "awaiting-approval"
	Climbing    machine.State = "climbing"
	Concluded   machine.State = "concluded"
)

// The decisions of a climb.
const (
	Approval    machine.DecisionKind = "climb-approval"
	MetricFault machine.DecisionKind = "climb-metric"
)

const (
	enterEvaluator machine.Entry = "climb-evaluator"
	enterCalibrate machine.Entry = "climb-calibrate"
	enterAwait     machine.Entry = "climb-await"
	enterAttempt   machine.Entry = "climb-attempt"
	enterConclude  machine.Entry = "climb-conclude"
)

// Spec is the climb spec.
type Spec struct {
	Goal      string `json:"goal"`
	Evaluator string `json:"evaluator"`
	Metric    struct {
		Name           string  `json:"name"`
		Direction      string  `json:"direction"`
		MinImprovement float64 `json:"min_improvement"`
	} `json:"metric"`
	Repeats    int `json:"repeats,omitempty"`
	Guardrails []struct {
		Metric string   `json:"metric"`
		Min    *float64 `json:"min,omitempty"`
		Max    *float64 `json:"max,omitempty"`
	} `json:"guardrails,omitempty"`
	Protected []string `json:"protected,omitempty"`
	Stop      struct {
		MaxAttempts int      `json:"max_attempts"`
		Plateau     int      `json:"plateau,omitempty"`
		Target      *float64 `json:"target,omitempty"`
	} `json:"stop"`
}

// ParseSpec reads and checks a climb spec, reporting every problem.
func ParseSpec(text string) (Spec, error) {
	var s Spec
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return s, fmt.Errorf("climb-spec.json is not a climb spec: %v", err)
	}
	var problems []string
	if strings.TrimSpace(s.Goal) == "" {
		problems = append(problems, "goal is required")
	}
	if strings.TrimSpace(s.Evaluator) == "" {
		problems = append(problems, "evaluator names the function that measures one run")
	}
	if s.Metric.Name == "" || (s.Metric.Direction != "higher" && s.Metric.Direction != "lower") || s.Metric.MinImprovement <= 0 {
		problems = append(problems, "metric needs a name, a direction of higher or lower, and a min_improvement above zero")
	}
	if s.Stop.MaxAttempts < 1 {
		problems = append(problems, "stop.max_attempts must be at least 1")
	}
	for _, g := range s.Guardrails {
		if g.Metric == "" || g.Metric == s.Metric.Name || (g.Min == nil && g.Max == nil) {
			problems = append(problems, "each guardrail limits a secondary metric with a min or a max")
		}
	}
	if len(problems) != 0 {
		return s, errors.New(strings.Join(problems, "; "))
	}
	if s.Repeats < 1 {
		s.Repeats = 1
	}
	return s, nil
}

// Attempt is one recorded attempt.
type Attempt struct {
	Number     int                `json:"number"`
	Hypothesis string             `json:"hypothesis"`
	Scores     map[string]float64 `json:"scores,omitempty"`
	Kept       bool               `json:"kept"`
	Reason     string             `json:"reason"`
	Commit     string             `json:"commit,omitempty"`
}

// Data is what a climb subject holds.
type Data struct {
	Baseline float64   `json:"baseline"`
	Noise    float64   `json:"noise"`
	Best     float64   `json:"best"`
	BestAt   string    `json:"best_at,omitempty"`
	Attempts []Attempt `json:"attempts,omitempty"`
	// Pending is the hypothesis of the attempt being measured.
	Pending string `json:"pending,omitempty"`
}

// Measurer runs a climb's evaluator on an exported commit and returns the
// metrics it reports.
type Measurer interface {
	Measure(ctx context.Context, project flow.ProjectData, dir, evaluator string) (map[string]float64, error)
}

// Kind is the Hill Climb kind.
type Kind struct {
	f       *flow.Factory
	measure Measurer
}

// Register adds the Hill Climb kind to a factory.
func Register(f *flow.Factory, measure Measurer) *Kind {
	k := &Kind{f: f, measure: measure}
	t := f.Core.Table
	one := func(s machine.State) []machine.State { return []machine.State{s} }
	t.Add(Climb,
		machine.Row{From: one(machine.None), To: Evaluator, Who: machine.Service, Entry: enterEvaluator},
		machine.Row{From: []machine.State{Evaluator, Calibrating, Awaiting}, To: Evaluator, Who: machine.Manager, Entry: enterEvaluator},
		machine.Row{From: one(Evaluator), To: Calibrating, Who: machine.Service, Entry: enterCalibrate},
		machine.Row{From: one(Calibrating), To: Calibrating, Who: machine.Manager, Entry: enterCalibrate},
		machine.Row{From: one(Calibrating), To: Awaiting, Who: machine.Service, Entry: enterAwait},
		machine.Row{From: one(Awaiting), To: Climbing, Who: machine.Owner, Entry: enterAttempt},
		machine.Row{From: one(Climbing), To: Climbing, Who: machine.Service, Entry: enterAttempt},
		machine.Row{From: one(Climbing), To: Climbing, Who: machine.Manager, Entry: enterAttempt},
		machine.Row{From: one(Climbing), To: Concluded, Who: machine.Service, Entry: enterConclude},
		machine.Row{From: one(Climbing), To: Concluded, Who: machine.Manager, Entry: enterConclude},
	)
	t.Terminal(Climb, Concluded)
	t.Decide(
		machine.DecisionSpec{Kind: Approval, Subjects: []machine.Kind{Climb}, Chain: []machine.Answerer{machine.AnswerOwner}, Options: []machine.Option{
			{Name: "approve", Label: "Approve the evaluator and start climbing", Needs: machine.Owner, Effect: machine.Effect{Move: Climbing}},
			{Name: "rework", Label: "Rework the evaluator", Needs: machine.Owner, Text: true, Effect: machine.Effect{Move: Evaluator}},
		}},
		machine.DecisionSpec{Kind: MetricFault, Subjects: []machine.Kind{Climb}, Chain: []machine.Answerer{machine.AnswerManager, machine.AnswerOwner}, Moves: true},
	)
	for _, kind := range []machine.DecisionKind{machine.Question, machine.WorkStuck, machine.Stalled} {
		t.Blocks(kind, Climb)
	}
	c := f.Core
	c.On(enterEvaluator, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "climb-evaluator", "builder", in.Subject.Workstream+"/builder/climb", in.Note, "")
		return err
	})
	c.On(enterCalibrate, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Start(tx, in.Subject, "climb-measure", measureInput{Calibrate: true})
		return err
	})
	c.On(enterAwait, func(tx *store.Tx, in core.Entered) error {
		data, err := climbData(in.Subject)
		if err != nil {
			return err
		}
		_, err = f.Core.Open(tx, core.Ask{Kind: Approval, Subject: in.Subject.ID, Question: "The evaluator is built and calibrated. Approve it and start climbing?",
			Detail: fmt.Sprintf("Baseline %.4g. Repeated measurements differ by at most %.4g.", data.Baseline, data.Noise)})
		return err
	})
	c.On(enterAttempt, func(tx *store.Tx, in core.Entered) error {
		_, err := f.Queue(tx, in.Subject, "climb-attempt", "builder", in.Subject.Workstream+"/builder/climb", in.Note, "")
		return err
	})
	c.On(enterConclude, func(tx *store.Tx, in core.Entered) error {
		return f.Advance(tx, in.Subject.Workstream)
	})
	f.Turns.Register(
		turns.Type{Name: "climb-evaluator", Role: "builder", Writable: true, Execute: true, Outcome: true, Prepare: k.prepare},
		turns.Type{Name: "climb-attempt", Role: "builder", Writable: true, Execute: true, Outcome: true, Prepare: k.prepare},
	)
	f.WhenTurnEnds("climb-evaluator", func(tx *store.Tx, turn store.Turn) error {
		if asked, err := f.Asked(tx, turn); asked || err != nil {
			return err
		}
		_, err := f.Core.Transition(tx, turn.Subject, Calibrating, core.ServiceActor("climb"), "")
		return err
	})
	f.WhenTurnEnds("climb-attempt", func(tx *store.Tx, turn store.Turn) error {
		s, err := tx.Reader().Subject(turn.Subject)
		if err != nil {
			return err
		}
		data, err := climbData(s)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(turn.Report, &data.Pending); err != nil {
			return err
		}
		if _, err := tx.SetData(s, data); err != nil {
			return err
		}
		_, err = f.Start(tx, s, "climb-measure", measureInput{})
		return err
	})
	f.Act("climb-measure", k.measureAction, k.measured)
	f.AddKind(k)
	return k
}

func climbData(s store.Subject) (Data, error) {
	var d Data
	err := s.Decode(&d)
	return d, err
}

// Name is the kind's name.
func (k *Kind) Name() string { return "hill-climb" }

// SingleProject reports that a Hill Climb works in exactly one project.
func (k *Kind) SingleProject() bool { return true }

// Documents is the climb spec.
func (k *Kind) Documents() []string { return []string{SpecPath} }

// Validate checks a drafted climb spec.
func (k *Kind) Validate(documents map[string]string) error {
	_, err := ParseSpec(documents[SpecPath])
	return err
}

// Guidance tells the architect what the climb spec holds.
func (k *Kind) Guidance() string {
	return "`climb-spec.json` is a JSON object: `goal` (prose), `evaluator` (the name of the dev-module function that measures one run), `metric` (`name`, `direction` of higher or lower, and `min_improvement`, the absolute improvement an attempt must reach to be kept), optional `repeats` (measurements per attempt), optional `guardrails` (each a secondary `metric` with a `min` or `max`), optional `protected` (paths attempts may not change, beside the evaluator) and `stop` (`max_attempts`, required, and optional `plateau` and `target`)."
}

// PlanPath is empty: a climb has no plan.
func (k *Kind) PlanPath() string { return "" }

// Revised does nothing: a running climb reads its spec at each step.
func (k *Kind) Revised(*store.Tx, store.Subject) error { return nil }

// After is empty: a climb has no dependency edges.
func (k *Kind) After(*store.Reader, store.Subject) ([]string, error) { return nil, nil }

func (k *Kind) climb(r *store.Reader, ws string) (store.Subject, bool, error) {
	all, err := r.SubjectsOf(ws)
	if err != nil {
		return store.Subject{}, false, err
	}
	for _, s := range all {
		if s.Kind == string(Climb) {
			return s, true, nil
		}
	}
	return store.Subject{}, false, nil
}

// Step starts the climb and reports the build complete once it concluded.
func (k *Kind) Step(tx *store.Tx, ws store.Subject) (bool, error) {
	s, found, err := k.climb(tx.Reader(), ws.ID)
	if err != nil {
		return false, err
	}
	if !found {
		_, err := k.f.Core.Create(tx, store.Subject{ID: core.NewID("c"), Kind: string(Climb), Project: ws.Project, Workgroup: ws.Workgroup, Workstream: ws.ID, Name: "climb", State: string(Evaluator)}, Data{}, core.ServiceActor("climb"), "")
		return false, err
	}
	return s.State == string(Concluded), nil
}

// Settled reports whether the climb concluded.
func (k *Kind) Settled(r *store.Reader, ws store.Subject) (bool, string, error) {
	s, found, err := k.climb(r, ws.ID)
	if err != nil || !found || s.State != string(Concluded) {
		return false, "its climb has not concluded; move the climb to concluded first", err
	}
	return true, "", nil
}

// Summary lists the baseline, the best score and every attempt.
func (k *Kind) Summary(r *store.Reader, ws store.Subject) (string, error) {
	s, found, err := k.climb(r, ws.ID)
	if err != nil || !found {
		return "", err
	}
	data, err := climbData(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Baseline %.4g, best %.4g after %d attempts.\n\n", data.Baseline, data.Best, len(data.Attempts))
	for _, a := range data.Attempts {
		verdict := "discarded"
		if a.Kept {
			verdict = "kept"
		}
		fmt.Fprintf(&b, "- Attempt %d %s: %s (%s)\n", a.Number, verdict, a.Hypothesis, a.Reason)
	}
	return b.String(), nil
}

type climbContext struct {
	climb   store.Subject
	data    Data
	ws      store.Subject
	wsData  flow.WorkstreamData
	project flow.ProjectData
	spec    Spec
	git     *workspace.Git
	feature workspace.Worktree
}

func (k *Kind) context(ctx context.Context, id string) (climbContext, error) {
	var c climbContext
	err := k.f.Store.View(ctx, func(r *store.Reader) (err error) {
		if c.climb, err = r.Subject(id); err != nil {
			return err
		}
		if c.data, err = climbData(c.climb); err != nil {
			return err
		}
		if c.ws, err = r.Subject(c.climb.Workstream); err != nil {
			return err
		}
		if c.wsData, err = flow.Workstream(c.ws); err != nil {
			return err
		}
		if _, c.project, err = k.f.Project(r, c.ws.Project); err != nil {
			return err
		}
		doc, err := r.Document(c.ws.ID, SpecPath, 0)
		if err != nil {
			return err
		}
		c.spec, err = ParseSpec(doc.Content)
		return err
	})
	if err != nil {
		return c, err
	}
	c.git = k.f.Git(c.ws.Project, c.project)
	feature, found, err := c.git.Workspace(ctx, c.ws.ID)
	if err != nil || !found {
		return c, fmt.Errorf("find the climb's workspace: %w", err)
	}
	c.feature = feature
	return c, nil
}

func (k *Kind) prepare(ctx context.Context, turn store.Turn) (turns.Prepared, error) {
	c, err := k.context(ctx, turn.Subject)
	if err != nil {
		return turns.Prepared{}, err
	}
	view, capture, release, err := k.f.WritableView(turn, c.feature)
	if err != nil {
		return turns.Prepared{}, err
	}
	specText, _ := json.MarshalIndent(c.spec, "", "  ")
	var b strings.Builder
	fmt.Fprintf(&b, "## The climb spec\n\n%s\n\n", specText)
	if turn.Type == "climb-attempt" {
		fmt.Fprintf(&b, "## Where the climb stands\n\nBaseline %.4g. Best so far %.4g. The metric %s should go %s by at least %.4g.\n\n", c.data.Baseline, c.data.Best, c.spec.Metric.Name, c.spec.Metric.Direction, c.spec.Metric.MinImprovement)
		for _, a := range c.data.Attempts {
			fmt.Fprintf(&b, "- Attempt %d scored %.4g: %s (%s)\n", a.Number, a.Scores[c.spec.Metric.Name], a.Hypothesis, a.Reason)
		}
		fmt.Fprintf(&b, "\nProtected paths: %s\n\n", strings.Join(append([]string{"dagger.toml", "dagger.lock", ".dagger"}, c.spec.Protected...), ", "))
	}
	fmt.Fprintf(&b, "## What this turn is for\n\n%s\n", firstNonEmpty(turn.Note, "Do this turn's work on the climb."))
	head, _, err := c.git.Branch(ctx, c.wsData.Branch)
	if err != nil {
		release()
		return turns.Prepared{}, err
	}
	done := turns.Tool{
		Name:        "done",
		Description: "End your work. summary says what you changed and, for an attempt, why you expect it to move the metric.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string"}},"required":["summary"]}`),
		Call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in struct{ Summary string }
			if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Summary) == "" {
				return "", &core.Refused{Reason: "done needs a summary"}
			}
			if err := k.f.Store.Update(ctx, func(tx *store.Tx) error { return turns.Record(tx, turn.ID, "done", in.Summary) }); err != nil {
				return "", err
			}
			return "Recorded. End your turn now.", nil
		},
	}
	return turns.Prepared{Prompt: b.String(), View: view, Release: release, Tools: []turns.Tool{done, k.f.AskTool(turn)}, Capture: func(ctx context.Context) error {
		if err := capture(); err != nil {
			return err
		}
		_, err := c.git.Snapshot(ctx, c.feature, head)
		return err
	}}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

type measureInput struct {
	Calibrate bool `json:"calibrate,omitempty"`
}

type measureResult struct {
	Calibrate bool                 `json:"calibrate,omitempty"`
	Runs      []map[string]float64 `json:"runs"`
	Commit    string               `json:"commit"`
	Kept      bool                 `json:"kept"`
	Reason    string               `json:"reason"`
	Score     float64              `json:"score"`
}

func protectedPath(path string, protected []string) bool {
	for _, p := range append([]string{"dagger.toml", "dagger.lock", ".dagger"}, protected...) {
		if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
		if ok, _ := filepath.Match(p, path); ok {
			return true
		}
	}
	return false
}

func (k *Kind) measureAction(ctx context.Context, op store.Operation) (any, error) {
	var in measureInput
	if err := json.Unmarshal(op.Input, &in); err != nil {
		return nil, err
	}
	c, err := k.context(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	commit, _, err := c.git.Branch(ctx, c.wsData.Branch)
	if err != nil {
		return nil, err
	}
	out := measureResult{Calibrate: in.Calibrate, Commit: commit}
	discard := func(reason string) (any, error) {
		out.Reason = reason
		if c.data.BestAt != "" && commit != c.data.BestAt {
			if err := c.git.Move(ctx, c.feature, commit, c.data.BestAt); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	if !in.Calibrate {
		changed, err := c.git.ChangedPaths(ctx, c.data.BestAt, commit)
		if err != nil {
			return nil, err
		}
		if len(changed) == 0 {
			return discard("the attempt changed nothing")
		}
		for _, path := range changed {
			if protectedPath(path, c.spec.Protected) {
				return discard("the attempt changed the protected path " + path)
			}
		}
	}
	if k.measure == nil {
		return nil, errors.New("this service has no evaluator runner")
	}
	dir, err := os.MkdirTemp("", "osmia-climb-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := c.git.Export(ctx, commit, dir); err != nil {
		return nil, err
	}
	repeats := c.spec.Repeats
	if in.Calibrate && repeats < 2 {
		repeats = 2
	}
	var sum float64
	for range repeats {
		metrics, err := k.measure.Measure(ctx, c.project, dir, c.spec.Evaluator)
		if err != nil {
			return nil, err
		}
		score, ok := metrics[c.spec.Metric.Name]
		if !ok || math.IsNaN(score) {
			if in.Calibrate {
				return nil, fmt.Errorf("the evaluator does not report the metric %s", c.spec.Metric.Name)
			}
			return discard("the evaluator did not report the metric " + c.spec.Metric.Name)
		}
		sum += score
		out.Runs = append(out.Runs, metrics)
	}
	out.Score = sum / float64(repeats)
	if in.Calibrate {
		return out, nil
	}
	for _, g := range c.spec.Guardrails {
		value, ok := out.Runs[len(out.Runs)-1][g.Metric]
		if !ok || (g.Min != nil && value < *g.Min) || (g.Max != nil && value > *g.Max) {
			return discard(fmt.Sprintf("the guardrail on %s does not hold", g.Metric))
		}
	}
	gain := out.Score - c.data.Best
	if c.spec.Metric.Direction == "lower" {
		gain = -gain
	}
	if gain < c.spec.Metric.MinImprovement {
		return discard(fmt.Sprintf("it scored %.4g against a best of %.4g, short of the %.4g it needs", out.Score, c.data.Best, c.spec.Metric.MinImprovement))
	}
	out.Kept, out.Reason = true, fmt.Sprintf("it scored %.4g against a best of %.4g", out.Score, c.data.Best)
	return out, nil
}

func (k *Kind) measured(tx *store.Tx, op store.Operation) error {
	var result measureResult
	if err := json.Unmarshal(op.Result, &result); err != nil {
		return err
	}
	r := tx.Reader()
	s, err := r.Subject(op.Subject)
	if err != nil {
		return err
	}
	data, err := climbData(s)
	if err != nil {
		return err
	}
	ws, err := r.Subject(s.Workstream)
	if err != nil {
		return err
	}
	doc, err := r.Document(ws.ID, SpecPath, 0)
	if err != nil {
		return err
	}
	spec, err := ParseSpec(doc.Content)
	if err != nil {
		return err
	}
	service := core.ServiceActor("climb")
	setHead := func(commit string) error {
		wsData, err := flow.Workstream(ws)
		if err != nil {
			return err
		}
		wsData.Head = commit
		_, err = tx.SetData(ws, wsData)
		return err
	}
	if result.Calibrate {
		if s.State != string(Calibrating) {
			return nil
		}
		low, high := math.Inf(1), math.Inf(-1)
		for _, run := range result.Runs {
			low, high = math.Min(low, run[spec.Metric.Name]), math.Max(high, run[spec.Metric.Name])
		}
		data.Baseline, data.Best, data.BestAt, data.Noise = result.Score, result.Score, result.Commit, high-low
		if s, err = tx.SetData(s, data); err != nil {
			return err
		}
		if err := setHead(result.Commit); err != nil {
			return err
		}
		if data.Noise >= spec.Metric.MinImprovement {
			_, err := k.f.Core.Open(tx, core.Ask{Kind: MetricFault, Subject: s.ID,
				Question: fmt.Sprintf("Repeated measurements of %s differ by %.4g, which is not below the %.4g an attempt must improve by. The metric is too noisy to climb.", spec.Metric.Name, data.Noise, spec.Metric.MinImprovement)})
			return err
		}
		_, err = k.f.Core.Transition(tx, s.ID, Awaiting, service, "")
		return err
	}
	if s.State != string(Climbing) {
		return nil
	}
	attempt := Attempt{Number: len(data.Attempts) + 1, Hypothesis: data.Pending, Kept: result.Kept, Reason: result.Reason}
	if len(result.Runs) != 0 {
		attempt.Scores = result.Runs[len(result.Runs)-1]
	}
	if result.Kept {
		attempt.Commit = result.Commit
		data.Best, data.BestAt = result.Score, result.Commit
		if err := setHead(result.Commit); err != nil {
			return err
		}
	}
	data.Attempts, data.Pending = append(data.Attempts, attempt), ""
	if s, err = tx.SetData(s, data); err != nil {
		return err
	}
	stop := ""
	sinceKept := 0
	for i := len(data.Attempts) - 1; i >= 0 && !data.Attempts[i].Kept; i-- {
		sinceKept++
	}
	reached := spec.Stop.Target != nil && ((spec.Metric.Direction == "higher" && data.Best >= *spec.Stop.Target) || (spec.Metric.Direction == "lower" && data.Best <= *spec.Stop.Target))
	switch {
	case reached:
		stop = "the target was reached"
	case len(data.Attempts) >= spec.Stop.MaxAttempts:
		stop = fmt.Sprintf("all %d attempts are spent", spec.Stop.MaxAttempts)
	case spec.Stop.Plateau > 0 && sinceKept >= spec.Stop.Plateau:
		stop = fmt.Sprintf("%d attempts in a row did not improve", sinceKept)
	}
	if stop != "" {
		_, err = k.f.Core.Transition(tx, s.ID, Concluded, service, stop)
		return err
	}
	_, err = k.f.Core.Transition(tx, s.ID, Climbing, service, "")
	return err
}
