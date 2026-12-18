package journey

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestAcceptedReportAtCapacityLimit(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, fallback := range []string{"", "backup"} {
			for _, direct := range []bool{false, true} {
				t.Run(fmt.Sprintf("remote=%t/fallback=%s/direct=%t", remote, fallback, direct), func(t *testing.T) {
					f := limitedFactory(t, remote, fallback, config.Sandbox{Provider: config.SandboxNone})
					f.checkLimitedReports(remote, direct)
				})
			}
		}
	}
}

func (f *factory) checkLimitedReports(remote, direct bool) {
	t := f.t
	unit := unitPlan("resume", 1, "resume")
	unit["criteria"] = []int{1, 2}
	f.builders(plan(unit))
	cli := agenttest.Session(t, "claude", agenttest.Turn{
		Outcome: &agenttest.SessionOutcome{Status: "done"}, ResultText: "Done.",
		End: agenttest.TurnRateLimited, ResetAt: time.Now().Add(time.Hour),
	})
	t.Setenv("PATH", cli.Dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	runner, err := sessions.New(t.TempDir(), config.Sandbox{Provider: config.SandboxNone}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		putFile(t, filepath.Join(req.View, "resume"), req.Role.Profile)
		if req.Role.Profile == "backup" {
			return "Done.", nil
		}
		call(t, req, "done", map[string]string{"summary": "Checked default."})
		result, err := runner.Run(t.Context(), req)
		if _, ok := err.(*turns.Limited); !ok {
			t.Errorf("provider returned %v, want a capacity limit", err)
		}
		return result.Reply, err
	})
	review, tool := "review-final", "final_report"
	if direct {
		review, tool = "review-unit", "verdict"
	}
	f.agents.on(review, func(t *testing.T, req turns.Request) (string, error) {
		file := filepath.Join(req.View, "resume")
		if data, err := os.ReadFile(file); err != nil || string(data) != "default" {
			t.Errorf("reviewed %q, %v", data, err)
		}
		putFile(t, file, "reviewer's edits")
		git(t, "-C", req.View, "tag", "private")
		report := map[string]string{"summary": "Verified default.", "title": "Resume uploads", "body": "Uploads resume."}
		if direct {
			report["decision"] = "satisfactory"
		}
		call(t, req, tool, report)
		return "Reviewed.", &turns.Limited{Profile: req.Role.Profile, Why: "quota"}
	})
	for _, kind := range []string{"implement", review} {
		f.agents.reports(kind, func(turns.Request) (*store.Usage, float64) { return tokens(20, 0, 0, 5), 0.25 })
	}
	client := "local"
	if remote {
		client = "workshop"
		f.startWorker(1, "none", nil)
	}
	if direct {
		f.handInDirect("limit")
	} else {
		f.handIn("limit")
		f.answer(f.card("ratify"), "ratify", "")
	}
	board := f.eventually("delivery after both reports", func(b server.Board) bool {
		for _, turn := range b.Turns {
			if !turn.NotBefore.IsZero() {
				t.Fatalf("%s waited after reporting: %s", turn.Type, f.describe())
			}
		}
		for _, d := range b.Decisions {
			if d.Kind == "deliver" {
				return true
			}
		}
		return false
	})
	f.checkLandedReport(board, "default", "Checked default.")
	ws, _ := subject(board, "workstream", "")
	data, err := flow.Workstream(ws)
	if err != nil || data.Review == nil || data.Review.Summary != "Verified default." || f.host.pull(1).Title != "Resume uploads" {
		t.Fatalf("recorded review: %+v, %v", data.Review, err)
	}
	for _, kind := range []string{"implement", review} {
		ran := f.agents.turnsOf(kind)
		if len(ran) != 1 || ran[0].Turn.Attempt != 1 {
			t.Fatalf("%d sessions for %s, want one on attempt one", len(ran), kind)
		}
		if _, err := os.Stat(ran[0].View); !os.IsNotExist(err) {
			t.Errorf("%s view survived: %v", kind, err)
		}
	}
	f.checkReportHistory(ws.ID, review, client)
}

func (f *factory) checkReportHistory(workstream, review, client string) {
	t := f.t
	var history server.History
	if err := json.Unmarshal(f.request(http.MethodGet, "/history/"+workstream, nil, http.StatusOK), &history); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, event := range history.Events {
		if !strings.HasPrefix(event.Kind, "turn") {
			continue
		}
		var facts map[string]any
		if err := json.Unmarshal(event.Body, &facts); err != nil {
			t.Fatal(err)
		}
		kind, _ := facts["type"].(string)
		if kind != "implement" && kind != review {
			continue
		}
		counts[kind]++
		if event.Kind != "turn" || facts["attempt"] != 1.0 || facts["profile"] != "default" || facts["client"] != client ||
			facts["cost_usd"] != 0.25 || facts["tokens_sessions"] != 1.0 || facts["turn_tokens_total"] != 25.0 {
			t.Errorf("%s: %s", event.Kind, event.Body)
		}
	}
	if counts["implement"] != 1 || counts[review] != 1 {
		t.Errorf("turn history counts: %v", counts)
	}
}

func (f *factory) checkLandedReport(b server.Board, content, report string) {
	f.t.Helper()
	s, _ := subject(b, "unit", "")
	var data feature.UnitData
	if err := s.Decode(&data); err != nil {
		f.t.Fatal(err)
	}
	got := git(f.t, "-C", f.upstream, "show", f.host.pull(1).Head+":resume")
	if got != content || data.Report != report || data.Candidate == "" || data.ReportCandidate != data.Candidate || data.Merged == "" {
		f.t.Fatalf("landed %q with unit record %s", got, s.Data)
	}
}

func TestFailedSessionCannotSupplyTheNextBuildersReport(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		remote       bool
	}{
		{"lost local view", "capture:", false},
		{"lost remote view", "return the view", true},
		{"missing upload", "did not return its writable view", true},
		{"crash", "session crashed", false},
	} {
		for _, fallback := range []string{"", "backup"} {
			t.Run(tc.name+"/fallback="+fallback, func(t *testing.T) {
				f := newFactory(t, func(c *config.Config) {
					c.Sandbox.Provider = config.SandboxNone
					if tc.remote {
						c.Capacity.LocalSlots = new(int)
					}
					c.Budget.Retries = 1
					c.Profiles["default"] = config.Profile{Agent: "claude", Fallback: fallback}
					c.Profiles["backup"] = config.Profile{Agent: "codex"}
				})
				f.builders("")
				f.agents.on("review-unit", approveDirect)
				f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
					if req.Turn.Attempt == 1 {
						putFile(t, filepath.Join(req.View, "resume"), "lost")
						call(t, req, "done", map[string]string{"summary": "Checked lost."})
						switch tc.name {
						case "crash":
							return "", fmt.Errorf("session crashed")
						case "missing upload":
							return "Done.", nil
						}
						if err := os.RemoveAll(req.View); err != nil {
							return "", err
						}
						return "", &turns.Limited{Profile: req.Role.Profile, Why: "quota"}
					}
					b := f.board()
					s, _ := subject(b, "unit", "")
					var data feature.UnitData
					if err := s.Decode(&data); err != nil || data.Report != "" || data.Candidate != "" || len(b.Turns) != 1 || b.Turns[0].Outcome != "" {
						t.Errorf("retry inherited the failed attempt: %s, %+v", s.Data, b.Turns)
					}
					putFile(t, filepath.Join(req.View, "resume"), "retry")
					call(t, req, "done", map[string]string{"summary": "Checked retry."})
					return "Done.", nil
				})
				if tc.remote {
					var client *http.Client
					if tc.name == "missing upload" {
						client = skipFirstUpload()
					}
					f.startWorker(1, "none", client)
				}
				ws := f.handInDirect("retry")
				f.eventually("a retry or a failed transfer", func(b server.Board) bool {
					return len(f.agents.turnsOf("implement")) > 1 || len(b.Decisions) > 0 || len(b.Turns) == 1 && !b.Turns[0].NotBefore.IsZero()
				})
				var history server.History
				if err := json.Unmarshal(f.request(http.MethodGet, "/history/"+ws+"?kind=turn-retry", nil, http.StatusOK), &history); err != nil {
					t.Fatal(err)
				}
				want := tc.reason
				if tc.name == "lost local view" && fallback != "" {
					want = "keep builder edits"
				}
				if len(history.Events) != 1 || !strings.Contains(history.Events[0].Summary, want) {
					t.Fatalf("want one failed attempt with %q in retry history: %+v", want, history)
				}
				var facts struct{ Outcome string }
				if err := json.Unmarshal(history.Events[0].Body, &facts); err != nil || facts.Outcome == "done" {
					t.Fatalf("failed attempt recorded as done: %s, %v", history.Events[0].Body, err)
				}
				f.card("deliver")
				ran := f.agents.turnsOf("implement")
				if len(ran) != 2 || ran[1].Role.Profile != "default" || ran[1].Turn.Attempt != 2 {
					t.Fatalf("want a retry without fallback, got %d sessions", len(ran))
				}
				f.checkLandedReport(f.board(), "retry", "Checked retry.")
			})
		}
	}
}

type pausedUpload struct {
	io.ReadCloser
	pause func()
}

func (u pausedUpload) Read(p []byte) (int, error) {
	u.pause()
	return u.ReadCloser.Read(p)
}

func TestAnExpiredUploadCannotOverwriteTheNextBuildersFiles(t *testing.T) {
	f := newFactory(t, func(c *config.Config) {
		c.Capacity.LocalSlots = new(1)
		c.Budget.Retries = 1
	})
	unit := unitPlan("resume", 1, "resume")
	unit["criteria"] = []int{1, 2}
	f.builders(plan(unit))
	_, ws := f.handIn("expired-upload")
	ratify := f.card("ratify")
	var local *fleet.Slot
	f.eventually("a free local slot", func(server.Board) bool {
		local = f.server.Fleet.Reserve(fleet.LocalClient, true)
		return local != nil
	})
	retryReported, uploaded := make(chan struct{}), make(chan struct{})
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		content := "remote"
		if req.Turn.Attempt == 2 {
			content = "retry"
		}
		putFile(t, filepath.Join(req.View, "resume"), content)
		reply := call(t, req, "done", map[string]string{"summary": "Checked " + content + "."})
		if strings.HasPrefix(reply, "Refused:") {
			t.Errorf("%s report: %s", content, reply)
		}
		if req.Turn.Attempt == 2 {
			close(retryReported)
			<-uploaded
		}
		return "Done.", nil
	})
	f.startWorker(1, "none", &http.Client{Transport: clientTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPut {
			return http.DefaultTransport.RoundTrip(r)
		}
		defer close(uploaded)
		defer r.Body.Close()
		r = r.Clone(r.Context())
		r.Body = pausedUpload{r.Body, sync.OnceFunc(func() {
			f.ahead.Add(int64(fleet.Lease))
			local.Release()
			select {
			case <-retryReported:
			case <-r.Context().Done():
			}
		})}
		response := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(response, r)
		return response.Result(), nil
	})})
	f.answer(ratify, "ratify", "")
	f.card("deliver")
	f.checkLandedReport(f.board(), "retry", "Checked retry.")
	var history server.History
	if err := json.Unmarshal(f.request(http.MethodGet, "/history/"+ws+"?kind=turn-retry", nil, http.StatusOK), &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Events) != 1 || !strings.Contains(history.Events[0].Summary, "stopped answering") {
		t.Fatalf("expected one expired attempt: %+v", history)
	}
}

func skipFirstUpload() *http.Client {
	var skipped atomic.Bool
	return &http.Client{Transport: clientTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut && !skipped.Swap(true) {
			defer r.Body.Close()
			_, err := io.Copy(io.Discard, r.Body)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, err
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}
