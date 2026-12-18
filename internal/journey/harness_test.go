// Package journey holds the journeys: tests that run the built service
// through its HTTP API against a real Git repository, with scripted agents
// and an in-memory repository host in place of the outside world.
package journey

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/systemone"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

// script is what a scripted agent does in one turn of a type. It calls the
// turn's tools and edits its view the way a model would, and returns the
// session's final reply.
type script func(t *testing.T, req turns.Request) (string, error)

type usage func(req turns.Request) (tokens *store.Usage, usd float64)

type agents struct {
	t       *testing.T
	mu      sync.Mutex
	scripts map[string]script
	usages  map[string]usage
	ran     []turns.Request
}

func (a *agents) on(turnType string, s script) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.scripts[turnType] = s
}

func (a *agents) reports(turnType string, u usage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.usages[turnType] = u
}

func (a *agents) Run(ctx context.Context, req turns.Request) (turns.Result, error) {
	a.mu.Lock()
	s, report := a.scripts[req.Turn.Type], a.usages[req.Turn.Type]
	a.ran = append(a.ran, req)
	a.mu.Unlock()
	if s == nil {
		return turns.Result{}, fmt.Errorf("no scripted agent for a %s turn", req.Turn.Type)
	}
	if req.Type.UsesGit() {
		if err := checkGitView(req); err != nil {
			return turns.Result{}, err
		}
	}
	spent := store.Usage{Sessions: 1, Unreported: 1}
	type ended struct {
		reply string
		err   error
	}
	done := make(chan ended, 1)
	go func() {
		reply, err := s(a.t, req)
		done <- ended{reply, err}
	}()
	select {
	case out := <-done:
		var usd float64
		if report != nil {
			var counts *store.Usage
			counts, usd = report(req)
			if counts != nil {
				spent = *counts
				spent.Sessions, spent.Unreported = 1, 0
			}
		}
		return turns.Result{Reply: out.reply, Backend: "scripted", Usage: spent, CostUSD: usd}, out.err
	case <-ctx.Done():
		return turns.Result{Usage: spent}, ctx.Err()
	}
}

func (a *agents) turnsOf(turnType string) []turns.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []turns.Request
	for _, req := range a.ran {
		if req.Turn.Type == turnType {
			out = append(out, req)
		}
	}
	return out
}

// call calls one of the turn's tools the way a session would and returns the
// text the agent reads.
func call(t *testing.T, req turns.Request, name string, input any) string {
	t.Helper()
	for _, tool := range req.Tools {
		if tool.Name != name {
			continue
		}
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		out, err := tool.Call(context.Background(), data)
		if err != nil {
			t.Errorf("tool %s failed: %v", name, err)
		}
		if strings.HasPrefix(out, "Refused: ") {
			t.Logf("%s turn: %s was refused: %s", req.Turn.Type, name, out)
		}
		return out
	}
	t.Errorf("a %s turn has no tool %s", req.Turn.Type, name)
	return ""
}

type host struct {
	mu    sync.Mutex
	pulls map[int]*pulls.PullRequest
}

func (h *host) Find(_ context.Context, _, headRepository, branch string) ([]pulls.PullRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []pulls.PullRequest
	for _, pr := range h.pulls {
		if pr.Head == branch && pr.HeadRepository == headRepository {
			out = append(out, *pr)
		}
	}
	return out, nil
}

func (h *host) Create(_ context.Context, repository string, in pulls.New) (pulls.PullRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	number := len(h.pulls) + 1
	pr := &pulls.PullRequest{Number: number, URL: fmt.Sprintf("https://github.test/%s/pull/%d", repository, number), State: "open", Draft: in.Draft, Head: in.Head, HeadRepository: in.HeadRepository, Base: in.Base, Title: in.Title, Body: in.Body}
	h.pulls[number] = pr
	return *pr, nil
}

func (h *host) Update(_ context.Context, _ string, number int, change pulls.Update) (pulls.PullRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pr := h.pulls[number]
	pr.Base, pr.Title, pr.Body = change.Base, change.Title, change.Body
	return *pr, nil
}

func (h *host) Ready(_ context.Context, _ string, number int) (pulls.PullRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pulls[number].Draft = false
	return *h.pulls[number], nil
}

func (h *host) pull(number int) pulls.PullRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	if pr := h.pulls[number]; pr != nil {
		return *pr
	}
	return pulls.PullRequest{}
}

func (h *host) merge(number int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pulls[number].State, h.pulls[number].Merged = "closed", true
}

type checks struct {
	mu              sync.Mutex
	fail            int
	runs            int
	onRun           func()
	flakySelections []string
}

func (c *checks) Run(_ context.Context, dir string, _ flow.CheckInput) (flow.CheckResult, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runs++
	if c.onRun != nil {
		c.onRun()
	}
	if _, err := os.Stat(filepath.Join(dir, "README")); err != nil {
		return flow.CheckResult{}, "", fmt.Errorf("the checks ran on a directory that is not the candidate: %w", err)
	}
	if c.fail > 0 {
		c.fail--
		return flow.CheckResult{State: "failed", Failed: []string{"go:test"}}, "FAIL: TestResume", nil
	}
	if c.runs <= len(c.flakySelections) {
		return flow.CheckResult{State: "passed", Flaky: []string{"dagger check"}, Selection: c.flakySelections[c.runs-1]}, "FAIL: TestResume", nil
	}
	return flow.CheckResult{State: "passed"}, "ok", nil
}

// scoreFile is an evaluator: it reads score.txt of the measured commit and
// returns a schema 1 result that reports the number as the metric latency.
// A score.txt that holds no number is a wrong candidate, reported as not
// valid. It remembers every run value it was called with.
type scoreFile struct {
	mu   sync.Mutex
	runs []string
}

func (s *scoreFile) Measure(_ context.Context, _ flow.ProjectData, dir, _, run string) (string, error) {
	s.mu.Lock()
	s.runs = append(s.runs, run)
	s.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(dir, "score.txt"))
	if err != nil {
		return "", err
	}
	var score float64
	if _, err := fmt.Sscan(string(data), &score); err != nil {
		return `{"schema":1,"valid":false,"reason":"the output does not match the oracle","metrics":{"latency":{"value":0,"unit":"ms","direction":"lower"}}}`, nil
	}
	return fmt.Sprintf(`{"schema":1,"valid":true,"reason":"measured","metrics":{"latency":{"value":%g,"unit":"ms","direction":"lower"}}}`, score), nil
}

const provider = "scripted"

type statuses struct{}

func (statuses) Statuses(context.Context, string, string) (flow.CheckResult, error) {
	return flow.CheckResult{State: "passed"}, nil
}

// jev is a scripted Jev: for each decision kind, the option it picks and
// how confident it is. A kind it has no pick for is deferred.
type jev struct {
	mu    sync.Mutex
	picks map[string]pick
	fail  bool
	asked []string
}

type pick struct {
	option     string
	confidence float64
}

func (j *jev) Evaluate(_ context.Context, r systemone.Request) (systemone.Response, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	data, _ := json.Marshal(r.State)
	var asked struct{ Decision string }
	json.Unmarshal(data, &asked)
	j.asked = append(j.asked, asked.Decision)
	if j.fail {
		return systemone.Response{}, &systemone.Error{Kind: systemone.ErrorKind("unavailable"), Message: "Jev is down"}
	}
	chosen, ok := j.picks[asked.Decision]
	if !ok {
		chosen = pick{"defer", 0.99}
	}
	return systemone.Response{Model: "jev-scripted", Answers: map[string]systemone.Answer{"decision": {Kind: systemone.KindChoice, Choice: chosen.option, Confidence: chosen.confidence, Probabilities: map[string]float64{chosen.option: chosen.confidence}}}}, nil
}

type factory struct {
	jev       *jev
	t         *testing.T
	root      string
	upstream  string
	remotes   string
	gitHost   workspace.Host
	sign      flow.Signer
	url       string
	server    *server.Server
	agents    *agents
	host      *host
	issues    issues.GitHub
	checks    *checks
	project   string
	stop      func()
	evaluator *scoreFile
	scratch   string
	http      *http.Client
	now       func() time.Time
	ahead     atomic.Int64
	// sweep is how often the service removes the files of deleted work;
	// zero is every 60 milliseconds.
	sweep time.Duration
}

// upstreamCommit commits a file to the upstream base branch, as someone
// else's merged work would.
func (f *factory) upstreamCommit(name, content string) {
	f.t.Helper()
	git(f.t, "-C", f.scratch, "pull", "--quiet", "origin", "main")
	if err := os.WriteFile(filepath.Join(f.scratch, name), []byte(content), 0600); err != nil {
		f.t.Fatal(err)
	}
	git(f.t, "-C", f.scratch, "add", name)
	git(f.t, "-C", f.scratch, "commit", "--quiet", "-m", "upstream: "+name)
	git(f.t, "-C", f.scratch, "push", "--quiet", "origin", "main")
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	return gitWithInput(t, "", args...)
}

func gitWithInput(t *testing.T, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Owner", "GIT_AUTHOR_EMAIL=owner@example.test", "GIT_COMMITTER_NAME=Owner", "GIT_COMMITTER_EMAIL=owner@example.test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func checkGitView(req turns.Request) error {
	if !req.Type.Writable && !req.Type.Commands {
		return fmt.Errorf("%s has a Git view without command access", req.Type.Name)
	}
	refs := []string{workspace.ViewBase}
	if !req.Type.Writable {
		refs = append(refs, workspace.ViewReviewed)
	}
	for _, ref := range refs {
		if out, err := gitTry("-C", req.View, "rev-parse", "--verify", ref+"^{commit}"); err != nil {
			return fmt.Errorf("%s lacks %s: %w: %s", req.Type.Name, ref, err, out)
		}
	}
	return nil
}

func gitTry(args ...string) (string, error) {
	out, err := exec.Command("git", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// newFactory starts a service on a fresh root with one registered project
// whose repository is a local upstream the service delivers through.
func newFactory(t *testing.T, tune func(*config.Config)) *factory {
	t.Helper()
	return newFactoryWith(t, nil, tune)
}

func emptyFactory(t *testing.T) *factory {
	t.Helper()
	home, err := os.MkdirTemp("", "journey-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	f := &factory{t: t, root: filepath.Join(home, "root"), upstream: filepath.Join(home, "remotes", "acme", "widgets.git"), remotes: filepath.Join(home, "remotes"),
		evaluator: &scoreFile{}, agents: &agents{t: t, scripts: map[string]script{}, usages: map[string]usage{}}, host: &host{pulls: map[int]*pulls.PullRequest{}}, checks: &checks{}}
	f.gitHost.BaseURL = f.remotes
	f.sign = func(_ context.Context, _ *workspace.Git, _, _, head string, _ []workspace.DeliveryMessage) (string, error) {
		return head, nil
	}
	f.now = func() time.Time { return time.Now().Add(time.Duration(f.ahead.Load())) }
	if err := os.MkdirAll(filepath.Dir(f.upstream), 0700); err != nil {
		t.Fatal(err)
	}
	return f
}

// newFactoryWith starts a service that asks the scripted Jev, when one is
// given.
func newFactoryWith(t *testing.T, scripted *jev, tune func(*config.Config)) *factory {
	t.Helper()
	f := emptyFactory(t)
	f.jev = scripted
	scratch := filepath.Join(filepath.Dir(f.root), "scratch")
	f.scratch = scratch
	git(t, "init", "--quiet", "-b", "main", scratch)
	if err := os.WriteFile(filepath.Join(scratch, "README"), []byte("widgets\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", scratch, "add", "README")
	git(t, "-C", scratch, "commit", "--quiet", "-m", "base")
	git(t, "clone", "--quiet", "--bare", scratch, f.upstream)
	git(t, "-C", scratch, "remote", "add", "origin", f.upstream)

	f.start(journeyConfig(tune))
	f.project = f.post("/projects", server.ProjectRequest{Name: "widgets", ProjectData: flow.ProjectData{Upstream: "acme/widgets", BaseBranch: "main", Checks: provider, CI: provider}}, http.StatusCreated)["id"].(string)
	return f
}

func journeyConfig(tune func(*config.Config)) *config.Config {
	cfg := config.Default()
	cfg.Shed.Committee = 1
	cfg.Poll.PullRequest, cfg.Poll.ChecksGrace = config.Duration(30*time.Millisecond), 0
	if tune != nil {
		tune(cfg)
	}
	return cfg
}

func (f *factory) start(cfg *config.Config) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	options := server.Options{Root: f.root, GitHost: f.gitHost, Config: cfg, Sessions: f.agents, Pulls: f.host, Checks: map[string]flow.Checks{provider: f.checks}, Statuses: map[string]flow.Statuses{provider: statuses{}},
		Sign: f.sign,
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)), Tick: 10 * time.Millisecond, Sweep: cmp.Or(f.sweep, 60*time.Millisecond)}
	if f.jev != nil {
		options.Jev = f.jev
	}
	options.HTTP = f.http
	options.Issues = f.issues
	options.Now = f.now
	options.Measure = f.evaluator
	srv, err := server.New(ctx, options)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	web := httptest.NewServer(srv.Handler())
	done := make(chan struct{})
	go func() { defer close(done); srv.Run(ctx) }()
	f.server, f.url = srv, web.URL
	var once sync.Once
	f.stop = func() {
		once.Do(func() {
			cancel()
			<-done
			web.Close()
			srv.Close()
		})
	}
	f.t.Cleanup(f.stop)
}

func (f *factory) request(method, path string, body any, want int) []byte {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, f.url+server.Prefix+path, reader)
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		f.t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, data)
	}
	return data
}

func (f *factory) post(path string, body any, want int) map[string]any {
	f.t.Helper()
	var out map[string]any
	if err := json.Unmarshal(f.request(http.MethodPost, path, body, want), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *factory) board() server.Board {
	f.t.Helper()
	var b server.Board
	if err := json.Unmarshal(f.request(http.MethodGet, "/board", nil, http.StatusOK), &b); err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f *factory) inbox() []store.Decision {
	f.t.Helper()
	var in server.Inbox
	if err := json.Unmarshal(f.request(http.MethodGet, "/inbox", nil, http.StatusOK), &in); err != nil {
		f.t.Fatal(err)
	}
	return in.Decisions
}

func (f *factory) describe() string {
	b := f.board()
	var out strings.Builder
	for _, s := range b.Subjects {
		fmt.Fprintf(&out, "%s %s (%s): %s\n", s.Kind, s.ID, s.Name, s.State)
	}
	for _, d := range b.Decisions {
		fmt.Fprintf(&out, "decision %s on %s waits on %s: %s %s\n", d.Kind, d.Subject, d.Answerer, d.Question, d.Detail)
	}
	for _, turn := range b.Turns {
		fmt.Fprintf(&out, "turn %s on %s: %s %s\n", turn.Type, turn.Subject, turn.State, turn.Error)
	}
	for _, op := range b.Operations {
		fmt.Fprintf(&out, "operation %s on %s: %s %s\n", op.Action, op.Subject, op.State, op.Error)
	}
	return out.String()
}

// eventually waits until what holds of the board.
func (f *factory) eventually(what string, holds func(server.Board) bool) server.Board {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		b := f.board()
		if holds(b) {
			return b
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("never saw: %s\n%s", what, f.describe())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// card waits for a decision of a kind to reach the owner's inbox.
func (f *factory) card(kind string) store.Decision {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		for _, d := range f.inbox() {
			if d.Kind == kind {
				return d
			}
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("no %s card reached the owner\n%s", kind, f.describe())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *factory) answer(d store.Decision, option, text string) {
	f.t.Helper()
	f.post("/decisions/"+d.ID+"/answer", server.AnswerRequest{Option: option, Text: text}, http.StatusOK)
}

func subject(b server.Board, kind, name string) (store.Subject, bool) {
	for _, s := range b.Subjects {
		if s.Kind == kind && (name == "" || s.Name == name) {
			return s, true
		}
	}
	return store.Subject{}, false
}

var waitingDecision = regexp.MustCompile("### Decision `(d_[a-z0-9]+)` \\(([a-z-]+)\\)")

// manager scripts a manager that answers each decision waiting on it with
// the option answers gives for the decision's kind.
func manager(answers map[string][2]string) script {
	return func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			choice, ok := answers[m[2]]
			if !ok {
				t.Errorf("the manager was asked a %s decision the journey did not script", m[2])
				continue
			}
			call(t, req, "answer", map[string]string{"decision": m[1], "option": choice[0], "text": choice[1]})
		}
		return "Handled.", nil
	}
}

const spec = `# Resumable uploads

Uploads continue after a dropped connection.

## Acceptance criteria

1. An interrupted upload resumes from the last acknowledged chunk.
2. A chunk sent twice is stored once.
`

func plan(units ...map[string]any) string {
	data, _ := json.Marshal(map[string]any{"units": units})
	return string(data)
}

func unitPlan(id string, criterion int, footprint string, dependsOn ...string) map[string]any {
	return map[string]any{"id": id, "title": "Add " + id, "task": "Write " + footprint + ".", "acceptance": []string{footprint + " exists"}, "criteria": []int{criterion}, "depends_on": dependsOn, "footprint": []string{footprint}}
}

// builders scripts the roles of an ordinary feature: an architect that
// drafts the given plan, a committee that concedes, builders that write the
// file their unit's footprint names, and reviewers that approve.
func (f *factory) builders(planText string) {
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "submit_draft", map[string]any{"documents": map[string]string{"spec.md": spec, "plan.json": planText}})
		return "Drafted.", nil
	})
	f.agents.on("debate", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "concede", map[string]string{"reason": "The criteria are checkable and the units cover them."})
		return "Conceded.", nil
	})
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:] + ".txt"
		if err := os.WriteFile(filepath.Join(req.View, name), []byte("built by "+req.Turn.Thread+"\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + "."})
		return "Done.", nil
	})
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "verdict", map[string]any{"decision": "satisfactory", "summary": "The file exists in the candidate."})
		return "Approved.", nil
	})
	f.agents.on("review-final", func(t *testing.T, req turns.Request) (string, error) {
		call(t, req, "final_report", map[string]any{"summary": "Uploads resume and duplicates are dropped.", "title": "Resume interrupted uploads", "body": "An interrupted upload resumes from its last acknowledged chunk."})
		return "Reviewed.", nil
	})
	f.agents.on("manage", manager(map[string][2]string{
		"shed-outcome":  {"recommend", "The plan covers both criteria."},
		"final-outcome": {"deliver", "Uploads resume after a dropped connection. Nothing to configure before shipping."},
	}))
}
