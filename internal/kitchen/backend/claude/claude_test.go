package claude_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/backend/claude"
	"github.com/kpenfound/osmia/internal/kitchen/home"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

type fixtureConfig struct {
	Mode    string
	Missing string
	Version string
	Cost    float64
	Reset   float64
	Helpers bool
}

type seenLaunch struct {
	Args       []string
	Directory  string
	Home       string
	CodexHome  string
	ClaudeHome string
	Memory     string
	MCP        string
	SSH        string
	Index      string
	Skill      string
	Repository string
	Factory    string
}

const cliHelp = "--print --verbose --input-format stream-json --output-format --replay-user-messages --session-id --resume --dangerously-skip-permissions --add-dir --strict-mcp-config --mcp-config --settings --config"

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func configure(t *testing.T, dir string, config fixtureConfig) {
	t.Helper()
	b, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, ".fixture.json"), string(b))
}

type capture struct {
	mu     sync.Mutex
	events []kr.Observation
	wake   chan struct{}
}

func (c *capture) observe(o kr.Observation) error {
	c.mu.Lock()
	c.events = append(c.events, o)
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return nil
}

func (c *capture) all() []kr.Observation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func (c *capture) wait(t *testing.T, kind state.ObservationKind) []kr.Observation {
	t.Helper()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		events := c.all()
		if slices.ContainsFunc(events, func(o kr.Observation) bool { return o.Kind == kind }) {
			return events
		}
		select {
		case <-c.wake:
		case <-timer.C:
			t.Fatalf("missing %s; observed %+v", kind, events)
		}
	}
}

func environment(t *testing.T, launcher string) (*home.Environment, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "work")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	for _, name := range []string{"claude", "codex"} {
		put(t, filepath.Join(bin, name), "#!/bin/sh\nexec '"+strings.ReplaceAll(exe, "'", "'\"'\"'")+"' -test.run=^TestClaudeExternalCLI$ -- "+name+" \"$@\"\n")
	}
	if launcher == "" {
		launcher = exe
	}
	e, err := home.Prepare(home.Options{
		Home: filepath.Join(root, "home"), PersonalHome: t.TempDir(), Launcher: launcher,
		Environ: []string{"PATH=" + bin + ":/usr/bin:/bin", "SSH_AUTH_SOCK=/local-agent", "OSMIA_TOKEN=never-in-chef", "CLAUDE_CONFIG_DIR=/personal", "BASH_ENV=/personal/startup"},
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(e.Home, ".claude/CLAUDE.md"), "curated kitchen index")
	put(t, filepath.Join(e.Home, ".claude/skills/check/SKILL.md"), "chef chooses verification")
	put(t, filepath.Join(e.Home, ".codex/AGENTS.md"), "curated kitchen index")
	put(t, filepath.Join(e.Home, ".agents/skills/check/SKILL.md"), "chef chooses verification")
	put(t, filepath.Join(dir, "CLAUDE.md"), "repository instructions")
	return e, dir
}

func launch(t *testing.T, config fixtureConfig, launcher string) (*claude.Backend, kr.Launch, *capture) {
	t.Helper()
	e, dir := environment(t, launcher)
	configure(t, dir, config)
	b := &claude.Backend{Directory: filepath.Join(t.TempDir(), "observations")}
	c := &capture{wake: make(chan struct{}, 1)}
	return b, kr.Launch{Environment: e, Directory: dir, Task: "Inspect both projects; choose checks and maintain a PR.", SessionName: "calm-meadow", Repositories: []kr.Repository{{Directory: dir}}}, c
}

func cleanup(t *testing.T, b *claude.Backend, s kr.Submission) {
	t.Helper()
	if s.Process == nil {
		return
	}
	t.Cleanup(func() {
		if kr.Inspect(*s.Process) == kr.Owned {
			_, err := b.Stop(context.Background(), kr.StopRequest{Processes: []kr.Process{*s.Process}})
			if err != nil {
				t.Error(err)
			}
		}
	})
}

func TestClaudeNativeConversationAndCumulativeCost(t *testing.T) {
	t.Parallel()
	b, l, c := launch(t, fixtureConfig{Cost: 1.25}, "")
	s, err := b.Start(context.Background(), l, c.observe)
	cleanup(t, b, s)
	if err != nil || s.Acceptance != kr.Accepted || s.NativeSession == "" {
		t.Fatalf("start: %+v %v", s, err)
	}
	events := c.wait(t, kr.ProcessExited)
	assertTurn(t, events, "Here is the observed answer.", 1.25)
	var first seenLaunch
	if err := json.Unmarshal([]byte(read(t, filepath.Join(l.Environment.Home, "lead.json"))), &first); err != nil {
		t.Fatal(err)
	}
	if first.Directory != l.Directory || first.Home != l.Environment.Home || first.Factory != "" || !slices.Contains(first.Args, "--session-id") {
		t.Fatalf("ordinary launch context: %+v", first)
	}
	for _, flag := range []string{"--system-prompt", "--append-system-prompt", "--json-schema", "--tools", "--agents", "--max-turns"} {
		if slices.Contains(first.Args, flag) {
			t.Fatalf("factory or turn mechanics in arguments: %v", first.Args)
		}
	}
	l.NativeSession, l.Task = s.NativeSession, "Keep the filters inline."
	configure(t, l.Directory, fixtureConfig{Cost: 1.8})
	resumed := &capture{wake: make(chan struct{}, 1)}
	b = &claude.Backend{Directory: b.Directory}
	next, err := b.Resume(context.Background(), l, resumed.observe)
	cleanup(t, b, next)
	if err != nil || next.Acceptance != kr.Accepted || next.NativeSession != s.NativeSession {
		t.Fatalf("resume: %+v %v", next, err)
	}
	assertTurn(t, resumed.wait(t, kr.ProcessExited), "Here is the observed answer.", 0.55)
	var second seenLaunch
	if err := json.Unmarshal([]byte(read(t, filepath.Join(l.Environment.Home, "lead.json"))), &second); err != nil {
		t.Fatal(err)
	}
	if second.Directory != first.Directory || !slices.Contains(second.Args, "--resume") || slices.Contains(second.Args, "--session-id") {
		t.Fatalf("native continuation changed directory or session: %+v", second)
	}
	if got := read(t, filepath.Join(l.Environment.Home, "received.txt")); got != l.Task {
		t.Fatalf("owner reply was altered: %q", got)
	}
}

func assertTurn(t *testing.T, events []kr.Observation, text string, usd float64) {
	t.Helper()
	narration, ended, spend := 0, 0, 0
	ids := map[string]bool{}
	for _, o := range events {
		if o.ID == "" || o.At.IsZero() || ids[o.ID] {
			t.Fatalf("invalid event identity/time: %+v", o)
		}
		ids[o.ID] = true
		switch o.Kind {
		case kr.Narration:
			narration++
			if o.Text != text {
				t.Fatalf("invented or helper prose: %q", o.Text)
			}
		case state.TurnEnded:
			ended++
		case kr.Spend:
			spend++
			if o.Cost == nil || o.Cost.USD == nil || o.Cost.Coverage != state.Approximate || *o.Cost.USD < usd-0.00001 || *o.Cost.USD > usd+0.00001 || !strings.Contains(o.Cost.Helpers, "external CLI helpers") {
				t.Fatalf("cost coverage: %+v", o.Cost)
			}
		}
	}
	if narration != 1 || ended != 1 || spend != 1 {
		t.Fatalf("observed turn: %+v", events)
	}
}

func TestClaudeSubmissionCertaintyAndUnsupportedResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode, missing string
		resume        bool
		want          kr.Acceptance
		unavailable   bool
	}{
		{"", "--resume", true, kr.NotStarted, true},
		{"", "--replay-user-messages", false, kr.NotStarted, false},
		{"crash", "", true, kr.Unknown, false},
		{"missing-session", "", true, kr.Unknown, false},
		{"wrong-ack", "", false, kr.Unknown, false},
		{"wrong-session", "", false, kr.Unknown, false},
		{"init-only", "", false, kr.Unknown, false},
		{"malformed", "", false, kr.Unknown, false},
		{"result-only", "", false, kr.Accepted, false},
	} {
		t.Run(tc.mode+tc.missing, func(t *testing.T) {
			t.Parallel()
			b, l, c := launch(t, fixtureConfig{Mode: tc.mode, Missing: tc.missing}, "")
			var s kr.Submission
			var err error
			if tc.resume {
				l.NativeSession = "d233a7f3-bacd-45c0-9556-800ab2d178dd"
				s, err = b.Resume(context.Background(), l, c.observe)
			} else {
				s, err = b.Start(context.Background(), l, c.observe)
			}
			cleanup(t, b, s)
			if s.Acceptance != tc.want || s.ResumeUnavailable != tc.unavailable {
				t.Fatalf("submission: %+v %v", s, err)
			}
			if tc.want == kr.NotStarted {
				if _, err := os.Stat(filepath.Join(l.Environment.Home, "lead.json")); !os.IsNotExist(err) {
					t.Fatal("unsupported interface launched work")
				}
			} else {
				c.wait(t, kr.ProcessExited)
				if got := read(t, filepath.Join(l.Environment.Home, "launches.log")); got != "launch\n" {
					t.Fatalf("failure launched a replacement: %q", got)
				}
				if s.Acceptance != kr.Accepted && tc.mode != "result-only" {
					for _, o := range c.all() {
						if o.Kind == state.TurnStarted {
							t.Fatalf("unproven message was acknowledged: %+v", o)
						}
					}
				}
			}
		})
	}
}

func TestClaudeMissingSessionIdentityRequiresReconciliation(t *testing.T) {
	t.Parallel()
	b, l, c := launch(t, fixtureConfig{}, "")
	s, err := b.Resume(context.Background(), l, c.observe)
	if err == nil || s.Acceptance != kr.NotStarted || s.ResumeUnavailable || len(c.all()) != 0 {
		t.Fatalf("missing identity authorized replacement or work: %+v %v", s, err)
	}
}

func TestClaudeInvalidResetEvidenceStaysUnknown(t *testing.T) {
	t.Parallel()
	for _, reset := range []float64{0, -1, float64(time.Now().Add(-time.Hour).Unix()), 253402300800} {
		t.Run(fmt.Sprint(reset), func(t *testing.T) {
			t.Parallel()
			b, l, c := launch(t, fixtureConfig{Mode: "limited", Reset: reset}, "")
			s, err := b.Start(context.Background(), l, c.observe)
			cleanup(t, b, s)
			if err != nil || s.Acceptance != kr.Accepted {
				t.Fatalf("start: %+v %v", s, err)
			}
			limited := false
			for _, o := range c.wait(t, kr.ProcessExited) {
				if o.Kind == state.ProviderLimited {
					limited = true
					if o.ProviderReset != nil {
						t.Fatalf("invented future reset: %+v", o)
					}
				}
			}
			if !limited {
				t.Fatal("usage limit was lost with its invalid reset")
			}
		})
	}
}

func TestClaudeLimitErrorsEmptyTurnsAndAccountingGaps(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"limited", "empty", "error", "cost-missing", "cost-decreased", "rate-warning"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			b, l, c := launch(t, fixtureConfig{Mode: mode, Cost: 0.75, Reset: float64(time.Now().Add(time.Hour).Unix())}, "")
			s, err := b.Start(context.Background(), l, c.observe)
			cleanup(t, b, s)
			if err != nil || s.Acceptance != kr.Accepted {
				t.Fatalf("start: %+v %v", s, err)
			}
			events := c.wait(t, kr.ProcessExited)
			ended, limited := false, false
			for _, o := range events {
				if o.Kind == state.TurnEnded {
					ended = true
					if mode == "error" && o.Error != "provider authentication failed" {
						t.Fatalf("error lost: %+v", o)
					}
				}
				if o.Kind == state.ProviderLimited {
					limited = true
					if o.ProviderReset == nil || !o.ProviderReset.After(o.At) {
						t.Fatalf("future reset lost: %+v", o)
					}
				}
				if mode == "empty" && o.Kind == kr.Narration {
					t.Fatal("empty turn invented prose")
				}
				if mode == "cost-missing" && o.Kind == kr.Spend && (o.Cost.Coverage != state.Unavailable || o.Cost.USD != nil) {
					t.Fatal("missing cost claimed zero")
				}
			}
			if !ended || (mode == "limited") != limited {
				t.Fatalf("end/limit: %+v", events)
			}
			if mode == "cost-decreased" {
				l.NativeSession = s.NativeSession
				configure(t, l.Directory, fixtureConfig{Cost: 0.1})
				next := &capture{wake: make(chan struct{}, 1)}
				sub, err := b.Resume(context.Background(), l, next.observe)
				cleanup(t, b, sub)
				if err != nil {
					t.Fatal(err)
				}
				for _, o := range next.wait(t, kr.ProcessExited) {
					if o.Kind == kr.Spend && (o.Cost.Coverage != state.Unavailable || o.Cost.USD != nil) {
						t.Fatal("reset cumulative ledger produced a negative or invented delta")
					}
				}
			}
		})
	}
}

func TestClaudeDetachedInterruptionPreservesResume(t *testing.T) {
	t.Parallel()
	b, l, c := launch(t, fixtureConfig{Mode: "wait"}, "")
	ctx, cancel := context.WithCancel(context.Background())
	s, err := b.Start(ctx, l, c.observe)
	cleanup(t, b, s)
	if err != nil || s.Acceptance != kr.Accepted {
		t.Fatalf("start: %+v %v", s, err)
	}
	cancel()
	if kr.Inspect(*s.Process) != kr.Owned {
		t.Fatal("caller cancellation stopped active chef")
	}
	stop, err := b.Stop(context.Background(), kr.StopRequest{NativeSession: s.NativeSession, Processes: []kr.Process{*s.Process}})
	if err != nil || stop.Stage != "requested" {
		t.Fatalf("stop: %+v %v", stop, err)
	}
	c.wait(t, kr.ProcessExited)
	if kr.Inspect(*s.Process) != kr.Gone {
		t.Fatal("lead exit was not observed")
	}
	if got := read(t, filepath.Join(l.Environment.Home, ".claude/sessions", s.NativeSession)); got != "retained" {
		t.Fatal("native session removed")
	}
	l.NativeSession, l.Task = s.NativeSession, "Continue after interruption."
	configure(t, l.Directory, fixtureConfig{Cost: 0.3})
	resumed := &capture{wake: make(chan struct{}, 1)}
	next, err := b.Resume(context.Background(), l, resumed.observe)
	cleanup(t, b, next)
	if err != nil || next.Acceptance != kr.Accepted {
		t.Fatalf("interrupted resume: %+v %v", next, err)
	}
	for _, o := range resumed.wait(t, kr.ProcessExited) {
		if o.Kind == kr.Spend && (o.Cost.Coverage != state.Unavailable || o.Cost.USD != nil) {
			t.Fatal("interrupted accounting gap claimed a complete estimate")
		}
	}
}

func TestClaudeSubmissionWaitCancellationDoesNotAuthorizeReplay(t *testing.T) {
	t.Parallel()
	b, l, c := launch(t, fixtureConfig{Mode: "wait-before-ack"}, "")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	type result struct {
		s   kr.Submission
		err error
	}
	reply := make(chan result, 1)
	go func() { s, err := b.Start(ctx, l, c.observe); reply <- result{s, err} }()
	c.wait(t, kr.ProcessStarted)
	cancel()
	got := <-reply
	cleanup(t, b, got.s)
	if got.err == nil || got.s.Acceptance != kr.Unknown || got.s.ResumeUnavailable {
		t.Fatalf("cancel uncertainty: %+v %v", got.s, got.err)
	}
	if kr.Inspect(*got.s.Process) != kr.Owned {
		t.Fatal("cancel killed potentially accepted work")
	}
	_, err := b.Stop(context.Background(), kr.StopRequest{Processes: []kr.Process{*got.s.Process}})
	if err != nil {
		t.Fatal(err)
	}
	c.wait(t, kr.ProcessExited)
}
