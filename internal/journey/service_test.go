package journey

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

var regexpWorkstream = regexp.MustCompile("## Workstream `(w_[a-z0-9]+)`")

func TestStoppingTheServiceMidTurnLosesNoWorkAndOpensOnePullRequest(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	started, killed := make(chan struct{}), make(chan struct{})
	first := true
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		name := req.Turn.Thread[strings.LastIndex(req.Turn.Thread, "/")+1:]
		if name == "dedupe" && first {
			first = false
			close(started)
			<-killed
			return "", fmt.Errorf("the session was killed")
		}
		if err := os.WriteFile(filepath.Join(req.View, name+".txt"), []byte("built\n"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Wrote " + name + ".txt."})
		return "Done.", nil
	})
	f.handIn("uploads-restart")
	f.answer(f.card("ratify"), "ratify", "")
	<-started
	stopped := make(chan struct{})
	go func() { f.stop(); close(stopped) }()
	time.Sleep(50 * time.Millisecond)
	close(killed)
	<-stopped

	cfg := config.Default()
	cfg.Shed.Committee = 1
	cfg.Poll.PullRequest, cfg.Poll.ChecksGrace = config.Duration(30*time.Millisecond), 0
	f.start(cfg)
	deliver := f.card("deliver")
	f.answer(deliver, "ready", "")
	f.eventually("the pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	if extra := f.host.pull(2); extra.Number != 0 {
		t.Fatalf("a second pull request was opened: %+v", extra)
	}
	log := git(t, "-C", f.upstream, "log", "--format=%s", "main.."+f.host.pull(1).Head)
	if log != "Add dedupe\nAdd resume" {
		t.Fatalf("pushed commits after the restart:\n%s", log)
	}
}

func TestReadsAnswerWhileAWriterIsBlockedAndHistoryIsLarge(t *testing.T) {
	f := newFactory(t, nil)
	f.builders(plan(unitPlan("resume", 1, "resume.txt")))
	drafting := make(chan struct{})
	t.Cleanup(func() { close(drafting) })
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) {
		<-drafting
		return "", fmt.Errorf("the session was stopped")
	})
	workgroup, workstream := f.handIn("uploads-load")
	ctx := context.Background()
	if err := f.server.Store.Update(ctx, func(tx *store.Tx) error {
		for i := range 60000 {
			if err := tx.Append(store.Event{Workgroup: workgroup, Workstream: workstream, Kind: "tool", Summary: fmt.Sprintf("tool call %d", i), Body: []byte(`{"input":"` + strings.Repeat("x", 400) + `"}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.eventually("the hand-in on the board", func(b server.Board) bool { _, ok := subject(b, "workstream", ""); return ok })

	holding, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- f.server.Store.Update(ctx, func(tx *store.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	defer func() { close(release); <-done }()

	for _, path := range []string{"/board", "/inbox", "/health"} {
		begin := time.Now()
		body := f.request(http.MethodGet, path, nil, http.StatusOK)
		if took := time.Since(begin); took > 250*time.Millisecond {
			t.Fatalf("GET %s took %s while a writer held the database", path, took)
		}
		if !strings.Contains(string(body), `"as_of"`) {
			t.Fatalf("GET %s does not say how old its answer is: %.200s", path, body)
		}
	}
	begin := time.Now()
	page := string(f.request(http.MethodGet, "/history/"+workstream+"?limit=50", nil, http.StatusOK))
	if took := time.Since(begin); took > time.Second || strings.Count(page, `"seq"`) != 50 {
		t.Fatalf("one page of a 60000-row history took %s and held %d rows", took, strings.Count(page, `"seq"`))
	}
}

func TestThePageIsServedBesideTheAPIAndAnEmptyBoardIsStillLists(t *testing.T) {
	f := newFactory(t, nil)
	resp, err := http.Get(f.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("GET / = %d with policy %q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}
	for _, path := range []string{"/app.js", "/style.css", "/ftlui.js", "/ftlui-tokens.css", "/fonts/Jersey10-Regular.woff2", "/fonts/PixelifySans-Variable.woff2", "/fonts/InstrumentSans-Variable.woff2", "/fonts/JetBrainsMono-Variable.woff2"} {
		asset, err := http.Get(f.url + path)
		if err != nil || asset.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %v %v", path, asset, err)
		}
		asset.Body.Close()
	}
	board := string(f.request(http.MethodGet, "/board", nil, http.StatusOK))
	for _, list := range []string{`"decisions":[]`, `"turns":[]`, `"operations":[]`} {
		if !strings.Contains(board, list) {
			t.Fatalf("the board of a factory with no work holds no %s: %s", list, board)
		}
	}
}

func TestHandingInTheSameKeyAgainReturnsTheSameWorkAndADifferentBriefIsRefused(t *testing.T) {
	f := newFactory(t, nil)
	f.agents.on("draft", func(t *testing.T, req turns.Request) (string, error) { return "", fmt.Errorf("not scripted") })
	workgroup, workstream := f.handIn("uploads-twice")
	again, same := f.handIn("uploads-twice")
	if again != workgroup || same != workstream {
		t.Fatalf("the second hand-in made %s and %s beside %s and %s", again, same, workgroup, workstream)
	}
	refused := string(f.request(http.MethodPost, "/handin", map[string]any{"key": "uploads-twice", "projects": []string{f.project}, "brief": "Something else."}, http.StatusConflict))
	if !strings.Contains(refused, "already used for a different hand-in") {
		t.Fatalf("a different brief under a used key: %s", refused)
	}
	if groups := len(f.board().Subjects); groups != 3 {
		t.Fatalf("the board holds %d subjects, not the project, one workgroup and one workstream", groups)
	}
}
