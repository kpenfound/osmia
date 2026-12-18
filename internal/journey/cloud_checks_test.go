package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/jev/systemone"
	daggerchecks "github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decide"
	"github.com/kpenfound/osmia/internal/kinds/hillclimb"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

type runnerJudge struct{}

func (runnerJudge) Evaluate(ctx context.Context, r systemone.Request) (systemone.Response, error) {
	if _, ok := r.Questions["cause"]; !ok {
		response, err := (selectTwoChecks{}).Evaluate(ctx, r)
		response.Answers["check-2"] = systemone.Answer{Kind: systemone.KindNoul, Noul: 1}
		response.Answers["check-3"] = systemone.Answer{Kind: systemone.KindNoul}
		return response, err
	}
	state := r.State.(map[string]any)
	answer := "other"
	switch state["output"] {
	case "missing /dev/fuse":
		answer = "capability"
	case "engine unavailable":
		answer = "engine"
	}
	p := map[string]float64{"other": 0, "engine": 0, "capacity": 0, "capability": 0}
	p[answer] = 1
	return systemone.Response{Answers: map[string]systemone.Answer{"cause": {Kind: systemone.KindChoice, Choice: answer, Probabilities: p, Confidence: 1}}}, nil
}

func TestCloudCheckRecovery(t *testing.T) {
	for _, tc := range []struct{ name, local, cloud, want string }{
		{"recovery", "missing /dev/fuse", "passed", "passed on Dagger Cloud"},
		{"blocked", "missing /dev/fuse", "engine unavailable", "could not be verified"},
		{"regression", "missing /dev/fuse", "offset mismatch", "also failed"},
		{"local flake", "offset mismatch", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"DAGGER_ENGINE", "DAGGER_CLOUD_ENGINE", "_EXPERIMENTAL_DAGGER_RUNNER_HOST", "DAGGER_SESSION_PORT", "DAGGER_CLOUD_TOKEN"} {
				t.Setenv(key, "")
			}
			t.Setenv("LOCAL_RESULT", tc.local)
			t.Setenv("CLOUD_RESULT", tc.cloud)
			dir := t.TempDir()
			bin := filepath.Join(dir, "dagger")
			script := `#!/bin/sh
set -eu
if [ "$1" = api ] && grep -q '__type' "$5"; then
    echo '{"artifact":{"fields":[{"name":"dimensionKeys","args":[]}]}}'
    exit 0
fi
case "$1" in
 api) echo '{"currentWorkspace":{"checks":{"selection":{"items":[{"path":["api"],"dimensionKeys":[]},{"path":["lint"],"dimensionKeys":[]},{"path":["uploads"],"dimensionKeys":[]},{"path":["web"],"dimensionKeys":[]}]}}}}'; exit 0 ;;
 list) exit 1 ;;
esac
log="$0.log"
echo "$*" >> "$log"
test "$(cat score.txt)" = 90
if [ "$1" = --engine=cloud ]; then
 test "$DAGGER_CLOUD_TOKEN" = fake-token
 echo "$CLOUD_RESULT"
 if [ "$CLOUD_RESULT" = passed ]; then
  echo 'https://dagger.cloud/lab/traces/0123456789abcdef0123456789abcdef'
  echo "$DAGGER_CLOUD_TOKEN"
 else
  exit 1
 fi
else
 test -z "$DAGGER_CLOUD_TOKEN"
 if [ "$3" = dag+check://lint ] && [ ! -f "$0.tried" ]; then
  touch "$0.tried"
  echo "$LOCAL_RESULT"
  exit 1
 fi
fi
`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			f := newFactory(t, nil)
			f.server.Flow.Checks[provider] = daggerchecks.Dagger{Bin: bin, CloudToken: "fake-token", Judge: decide.NewJudge(config.Jev{}, runnerJudge{})}
			ws := f.startClimb(guardrailSpec, func(t *testing.T, req turns.Request) (string, error) {
				if tc.name == "blocked" {
					f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
						for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
							call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "The engine is unavailable.", "recommendation": "Check the runner."}})
						}
						return "Handled.", nil
					})
				}
				return climbScore("90")(t, req)
			})
			if tc.name == "blocked" {
				f.card("work-stuck")
			} else {
				f.card("deliver")
			}
			f.stop()
			f.start(journeyConfig(nil))
			if tc.name != "blocked" {
				climb, _ := subject(f.board(), "climb", "climb")
				var data hillclimb.Data
				if err := climb.Decode(&data); err != nil || len(data.Attempts) != 1 || data.Attempts[0].Checks == nil {
					t.Fatalf("missing guardrail result: %s (%v)", climb.Data, err)
				}
				attempt := data.Attempts[0]
				want := "passed"
				if tc.name == "regression" {
					want = "failed"
				}
				if attempt.Checks.State != want || attempt.Kept != (want == "passed") || (len(attempt.Checks.Flaky) != 0) != (tc.name == "local flake") {
					t.Fatalf("unexpected guardrail result: %s", climb.Data)
				}
			}
			var c server.Conversation
			if err := json.Unmarshal(f.request(http.MethodGet, "/workgroups/"+ws.Workgroup+"/conversation", nil, http.StatusOK), &c); err != nil {
				t.Fatal(err)
			}
			var notices []string
			for _, m := range c.Messages {
				if m.From == "Osmia" {
					notices = append(notices, m.Text)
				}
			}
			log, err := os.ReadFile(bin + ".log")
			if err != nil {
				t.Fatal(err)
			}
			const api = "check --progress=report dag+check://api\n"
			const lint = "check --progress=report dag+check://lint\n"
			const uploads = "check --progress=report dag+check://uploads\n"
			flakes := f.flakes(f.project, time.Time{})
			if tc.cloud == "" {
				if len(notices) != 0 || len(flakes) != 0 || string(log) != api+lint+api+lint+uploads {
					t.Fatalf("local retry: %s %v %v", log, notices, flakes)
				}
				return
			}
			if len(notices) != 2 || !strings.Contains(notices[0], "climb: dagger check dag+check://lint failed locally") || !strings.Contains(notices[1], tc.want) || len(flakes) != 0 {
				t.Fatalf("notices %v, flakes %v", notices, flakes)
			}
			want := api + lint + "--engine=cloud " + lint
			switch tc.name {
			case "recovery":
				if !strings.Contains(notices[1], "[View trace](https://dagger.cloud/lab/traces/0123456789abcdef0123456789abcdef)") {
					t.Fatalf("no trace link: %s", notices[1])
				}
				want += uploads
			}
			if string(log) != want {
				t.Fatalf("wanted %q, ran %q", want, log)
			}
			var events []store.Event
			if err := f.server.Store.View(t.Context(), func(r *store.Reader) (err error) { events, err = r.HistoryOf(ws.ID, "check-notice", 0, 10); return }); err != nil || len(events) != 2 {
				t.Fatalf("evidence: %v %v", events, err)
			}
			evidence := tc.cloud
			if tc.name == "recovery" {
				evidence += "\nhttps://dagger.cloud/lab/traces/0123456789abcdef0123456789abcdef\n[redacted]"
			}
			for i, want := range []string{tc.local, evidence} {
				if got := string(f.request(http.MethodGet, "/blobs/"+events[i].Blob, nil, http.StatusOK)); strings.TrimSpace(got) != want {
					t.Fatalf("evidence %d: %q", i, got)
				}
			}
		})
	}
}
