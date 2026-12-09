package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/sandbox"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type host struct {
	sbx  *Sbx
	bin  string
	view string
}

func newHost(t *testing.T, backend string, turn agenttest.Turn) host {
	t.Helper()
	engine := agenttest.Sbx(t, "PWD")
	agent := agenttest.Session(t, backend, turn)
	t.Setenv("PATH", strings.Join([]string{filepath.Dir(engine), agent.Dir, os.Getenv("PATH")}, string(os.PathListSeparator)))
	view := t.TempDir()
	if err := os.WriteFile(filepath.Join(view, "readme.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return host{sbx: New(t.TempDir()), bin: filepath.Dir(engine), view: view}
}

func (h host) request(backend string, kind turns.Type) turns.Request {
	return turns.Request{
		Turn: store.Turn{ID: "turn-1", Attempt: 1}, Type: kind, System: "You review one unit.", Prompt: "Review the unit.", View: h.view,
		Tools:   []turns.Tool{{Name: "verdict", Description: "Record the verdict.", Schema: json.RawMessage(`{"type":"object"}`), Call: func(context.Context, json.RawMessage) (string, error) { return "ok", nil }}},
		Profile: config.Profile{Agent: backend, Timeout: config.Duration(time.Minute)},
		Role:    config.Role{Profile: "default"},
	}
}

func (h host) recorded(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.bin, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestAReadOnlyTurnAsksForTheTemplateAndAReadOnlyViewAndReturnsItsReply(t *testing.T) {
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			h := newHost(t, backend, agenttest.Turn{ResultText: "The unit holds.", SessionID: "session-7", CostUSD: 0.5})
			result, err := h.sbx.Run(context.Background(), h.request(backend, turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err != nil {
				t.Fatal(err)
			}
			if result.Reply != "The unit holds." || result.Session != "session-7" || result.Backend != backend {
				t.Fatalf("result %+v", result)
			}
			view, _ := filepath.EvalSymlinks(h.view)
			create := h.recorded(t, "sbx-create.txt")
			if i := slices.Index(create, "--template"); i < 0 || create[i+1] != sandbox.Template {
				t.Errorf("sbx create does not name the template %s: %q", sandbox.Template, create)
			}
			if !slices.Contains(create, view+":ro") {
				t.Errorf("sbx create does not bind the view read-only: %q", create)
			}
		})
	}
}

func TestABuilderIsGivenTheServicesEngineAndAViewDaggerCanUse(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{ResultText: "Built.", Files: map[string]string{"built.txt": "done\n"}})
	h.sbx.Engine = func(context.Context) (string, string, error) {
		return "docker-container://dagger-engine-v1.2.3", "v1.2.3", nil
	}
	if _, err := h.sbx.Run(context.Background(), h.request("claude", turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.view, "built.txt")); err != nil {
		t.Errorf("the session's file is not in the view: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.view, ".git")); err != nil {
		t.Errorf("the view is not a Dagger workspace: %v", err)
	}
	var engine string
	for _, root := range []string{filepath.Dir(h.sbx.Directory), h.view, h.bin, "."} {
		filepath.WalkDir(root, func(path string, _ os.DirEntry, _ error) error {
			if filepath.Base(path) == "sbx-exec-env.txt" {
				data, _ := os.ReadFile(path)
				for _, line := range strings.Split(string(data), "\n") {
					if value, ok := strings.CutPrefix(line, "DAGGER_ENGINE="); ok {
						engine = value
					}
				}
			}
			return nil
		})
	}
	if engine == "" {
		t.Fatal("the session was started without a Dagger engine")
	}
}

func TestAProvidersUsageLimitIsReportedWithItsResetTime(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	h := newHost(t, "claude", agenttest.Turn{End: agenttest.TurnRateLimited, ResetAt: reset})
	_, err := h.sbx.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	var limited *turns.Limited
	if !errors.As(err, &limited) {
		t.Fatalf("a rate-limited session returned %v, want a limit", err)
	}
	if !limited.Until.Equal(reset) || limited.Profile != "default" {
		t.Fatalf("limit %+v, want profile default until %s", limited, reset)
	}
}

func TestASessionThatEndsInErrorFailsTheTurn(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{End: agenttest.TurnError, ErrorSubtype: "error_during_execution", ExitCode: 1})
	_, err := h.sbx.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	var limited *turns.Limited
	if err == nil || errors.As(err, &limited) {
		t.Fatalf("a session that ended in error returned %v", err)
	}
}

func TestASessionReportsTheTokensAgentcoreCounted(t *testing.T) {
	spent := &agenttest.Usage{Input: 120, CacheRead: 3400, CacheWrite: 560, Output: 78}
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			h := newHost(t, backend, agenttest.Turn{ResultText: "The unit holds.", Usage: spent})
			result, err := h.sbx.Run(context.Background(), h.request(backend, turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err != nil {
				t.Fatal(err)
			}
			u := result.Usage
			if u.Sessions != 1 || u.Unreported != 0 || u.Total() != 120+3400+560+78 || u.CacheRead != 3400 || u.Output != 78 {
				t.Fatalf("usage %+v, want one session reporting %+v", u, *spent)
			}
		})
	}
}

func TestASessionWithoutUsageCountsAsOneUnreportedSession(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{ResultText: "The unit holds."})
	result, err := h.sbx.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
	if err != nil {
		t.Fatal(err)
	}
	if result.Usage != (store.Usage{Sessions: 1, Unreported: 1}) {
		t.Fatalf("usage %+v, want one session of unknown usage", result.Usage)
	}
}

func TestASessionThatEndsInErrorOrAtItsLimitKeepsItsTokens(t *testing.T) {
	spent := &agenttest.Usage{Input: 90, CacheRead: 1000, CacheWrite: 10, Output: 40}
	want := store.Usage{Input: 90, CacheRead: 1000, CacheWrite: 10, Output: 40, Sessions: 1}
	for name, turn := range map[string]agenttest.Turn{
		"error":   {End: agenttest.TurnError, ErrorSubtype: "error_during_execution", ExitCode: 1, Usage: spent},
		"limited": {End: agenttest.TurnRateLimited, ResetAt: time.Now().Add(time.Hour), Usage: spent},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, "claude", turn)
			result, err := h.sbx.Run(context.Background(), h.request("claude", turns.Type{Name: "review-unit", Role: "reviewer"}))
			if err == nil {
				t.Fatal("the session succeeded")
			}
			if result.Usage != want {
				t.Fatalf("usage %+v, want %+v", result.Usage, want)
			}
		})
	}
}

func TestAnAgentThatIsNotRunCountsNoSession(t *testing.T) {
	h := newHost(t, "claude", agenttest.Turn{ResultText: "The unit holds."})
	req := h.request("opencode", turns.Type{Name: "review-unit", Role: "reviewer"})
	result, err := h.sbx.Run(context.Background(), req)
	if err == nil || result.Usage != (store.Usage{}) {
		t.Fatalf("usage %+v and error %v, want no session and an error", result.Usage, err)
	}
}
