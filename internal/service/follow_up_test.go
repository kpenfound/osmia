package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kpenfound/osmia/internal/runtime"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type followUpKit struct {
	root    config.Root
	project config.Project
	repo    *trace.Repository
	stream  config.WorkstreamID
	at      time.Time
	turns   int
}

func newFollowUpKit(t *testing.T) *followUpKit {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	root, err := config.ResolveRoot(filepath.Join(base, "osmia"), "")
	fixturekit.Must(t, err)
	project := config.Project{ID: "p_00000000000000000000000000000031", Clone: filepath.Join(base, "clone")}
	fixturekit.DemoGit(t, base, "init", "-q", project.Clone)
	k := &followUpKit{root: root, project: project, stream: "w_00000000000000000000000000000031", at: time.Now().UTC().Truncate(time.Second)}
	k.repo, err = trace.Create(ctx, root, project, k.at, ownerActor)
	fixturekit.Must(t, err)
	t.Cleanup(func() { _ = k.repo.Close() })
	fixturekit.Must(t, k.repo.CreateWorkstream(ctx, k.stream, k.at, ownerActor))
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "building", Revision: 1, Project: project.ID, Workstream: k.stream, At: k.at, Actor: ownerActor, Cause: "ratification"}
	_, err = k.repo.Transact(ctx, trace.Transaction{Transition: trace.Transition{Header: h, Subject: trace.FeatureSubject, To: BuildingState, Reason: "Owner ratified intent"}})
	fixturekit.Must(t, err)
	return k
}

func (k *followUpKit) now() time.Time { return k.at }

func (k *followUpKit) unit(t *testing.T, unit, state string) {
	t.Helper()
	st, err := k.repo.Workflow(k.stream, trace.UnitSubject(unit))
	fixturekit.Must(t, err)
	h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: fmt.Sprintf("unit-%s-%s-%d", unit, state, st.Version), Revision: 1, Project: k.project.ID, Workstream: k.stream, Unit: unit, At: k.at, Actor: ownerActor, Cause: "test"}
	_, err = k.repo.Transact(context.Background(), trace.Transaction{ExpectedVersion: st.Version, Transition: trace.Transition{Header: h, Subject: trace.UnitSubject(unit), From: st.Value, To: state, Reason: "test"}})
	fixturekit.Must(t, err)
}

func (k *followUpKit) turn(t *testing.T, id, prompt string) coreadapter.Scope {
	t.Helper()
	k.turns++
	return intakefixture.ClaimManagerTurn(t, k.repo, k.project.ID, k.stream, k.now, intakefixture.ManagerTurnInput{
		Turn: id, Prompt: prompt, Actor: serviceActor, Cause: "test", Token: "token-" + id, Directory: id,
	})
}

func (k *followUpKit) finish(t *testing.T, id string) {
	t.Helper()
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	for _, q := range th.Turns {
		if q.Request.TurnID != id || q.Claim == nil {
			continue
		}
		h := q.Request.Header
		h.Schema, h.ID, h.At = "osmia.trace.turn-response", trace.EventID(q.Request.ID, "response"), k.at
		fixturekit.Must(t, k.repo.CaptureTurn(context.Background(), q.Claim.Token, trace.TurnResponse{Header: h, AgentID: trace.Manager, ThreadID: q.Request.ThreadID, TurnID: id, RequestID: q.Request.ID, RequestRevision: q.Request.Revision, Result: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: q.Request.Profile.Backend, ID: q.Claim.Token}, SessionDirectory: q.Claim.SessionDirectory, StartedAt: q.Claim.At, FinalResponse: "Done."}}))
		fixturekit.Must(t, k.repo.CompleteTurn(context.Background(), k.stream, trace.Manager, id, q.Claim.Token, k.at))
		return
	}
	t.Fatalf("no claimed manager turn %s", id)
}

func (k *followUpKit) tools(scope coreadapter.Scope) (schedule, action coreadapter.Tool) {
	accepted := coreadapter.Tool{Name: moveUnitTool, Handle: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"recorded":true,"outcome":"moved"}`), nil
	}}
	tools := (&runtimeControls{}).reportQueued(nil, k.repo, scope, k.now, []coreadapter.Tool{newFollowUpTool(k.repo, scope, k.now), accepted})
	return tools[0], tools[1]
}

func (k *followUpKit) pass(t *testing.T) {
	t.Helper()
	f := followUps{now: k.now, profile: func() (coreadapter.Profile, error) {
		return coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, nil
	}}
	fixturekit.Must(t, f.pass(context.Background(), k.repo, []config.WorkstreamID{k.stream}))
}

func (k *followUpKit) pending(t *testing.T) []followUp {
	t.Helper()
	recs, err := readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	return recs.pending()
}

func (k *followUpKit) followUpTurns(t *testing.T) []trace.QueuedTurn {
	t.Helper()
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	var out []trace.QueuedTurn
	for _, q := range th.Turns {
		if q.Request.Actor == followUpActor {
			out = append(out, q)
		}
	}
	return out
}

type queuedResult struct {
	Recorded       bool         `json:"recorded"`
	Queued         []queuedItem `json:"queued"`
	NothingWillRun string       `json:"nothing_will_run"`
	Reassessment   string       `json:"reassessment"`
}

func decodeQueued(t *testing.T, raw string) queuedResult {
	t.Helper()
	var out queuedResult
	fixturekit.Must(t, json.Unmarshal([]byte(raw), &out))
	return out
}

func followUpProfile() (coreadapter.Profile, error) {
	return coreadapter.Profile{Name: "default", Backend: "claude", Model: "test"}, nil
}

func (k *followUpKit) watch(t *testing.T, tool coreadapter.Tool, c watchCondition, d watchDecision) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"condition": c, "decision": d})
	fixturekit.Must(t, err)
	out := intakefixture.Handle(t, tool, string(data))
	if !strings.Contains(out, `"recorded":true`) {
		t.Fatalf("watch refused: %s", out)
	}
}

func (k *followUpKit) blocker(t *testing.T, tool coreadapter.Tool) {
	t.Helper()
	k.watch(t, tool, watchCondition{Kind: "blocker_removed", Blocker: &watchBlocker{Kind: "unit", ID: "dependency"}}, watchDecision{Kind: "resolve_contested", ID: "upload"})
}

func (k *followUpKit) worker(t *testing.T) trace.TurnRequest {
	t.Helper()
	ctx := context.Background()
	h := trace.Header{Schema: "osmia.trace.agent", Version: trace.Version, Revision: 1, ID: "worker", Project: k.project.ID, Workstream: k.stream, Unit: "upload", At: k.at, Actor: serviceActor, Cause: "test"}
	fixturekit.Must(t, k.repo.CreateThread(ctx, trace.Agent{Header: h, Role: "mason", ThreadID: "worker"}))
	h.Schema, h.ID = "osmia.trace.turn-request", "worker-request"
	profile, _ := followUpProfile()
	req := trace.TurnRequest{Header: h, AgentID: "worker", ThreadID: "worker", TurnID: "implement", Profile: profile, Prompt: "Implement upload"}
	_, err := k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	return req
}

func (k *followUpKit) workerResult(t *testing.T, failed bool) {
	t.Helper()
	ctx := context.Background()
	q, err := k.repo.ClaimTurn(ctx, k.stream, "worker", "worker-token", filepath.Join(t.TempDir(), "session"), k.at)
	fixturekit.Must(t, err)
	h := q.Request.Header
	h.Schema, h.ID, h.At = "osmia.trace.turn-response", "worker-response", k.at
	failure := ""
	if failed {
		failure = "backend failed"
	}
	fixturekit.Must(t, k.repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: h, AgentID: "worker", ThreadID: "worker", TurnID: q.Request.TurnID, RequestID: q.Request.ID, RequestRevision: 1, Failure: failure, Result: coreadapter.SessionResult{StartedAt: k.at, SessionDirectory: q.Claim.SessionDirectory, Session: coreadapter.BackendSession{Backend: "claude", ID: "worker-session"}, IsError: failed}}))
	fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, "worker", q.Request.TurnID, q.Claim.Token, k.at))
}

func (k *followUpKit) runner(model *adaptertest.Turns) thread.Runner {
	f := followUps{now: k.now}
	return thread.Runner{Store: k.repo, Now: k.now, MaxRetries: TurnRetries, Turns: model, Assess: func(ctx context.Context, req trace.TurnRequest) admission.Assessment {
		if req.Task != (admission.Reference{}) {
			return f.port(k.repo, k.stream).Assess(ctx, req.Task)
		}
		return acceptedTurnAssessment(req)
	}}
}

func watchModel() *adaptertest.Turns {
	return &adaptertest.Turns{Script: *adaptertest.NewScript[coreadapter.PreparedTurn, coreadapter.SessionResult](adaptertest.Reply[coreadapter.SessionResult]{Value: coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "manager-watch-session"}, FinalResponse: "Investigated the decision."}})}
}

func TestStructuredWatchPersistsAndDeliversOneDecision(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitImplementing)
	scope := k.turn(t, "message_1", "Observe this decision")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "message_1")
	for i := 0; i < 5; i++ {
		k.at = k.at.Add(time.Hour)
		k.pass(t)
	}
	if len(k.followUpTurns(t)) != 0 || len(k.pending(t)) != 1 {
		t.Fatal("false condition queued a turn or lost its watch")
	}
	k.unit(t, "unrelated", UnitMerged)
	k.pass(t)
	if len(k.followUpTurns(t)) != 0 {
		t.Fatal("unrelated progress queued a turn")
	}
	fixturekit.Must(t, k.repo.Close())
	repo, err := trace.Open(k.root, k.project)
	fixturekit.Must(t, err)
	k.repo = repo
	t.Cleanup(func() { repo.Close() })
	text, err := renderFollowUps(repo, k.stream)
	fixturekit.Must(t, err)
	if !strings.Contains(text, "blocker_removed") || !strings.Contains(text, "resolve_contested") || !strings.Contains(text, "Next observation") {
		t.Fatalf("pending context: %s", text)
	}
	k.unit(t, "dependency", UnitMerged)
	k.at = k.at.Add(time.Minute)
	k.pass(t)
	k.pass(t)
	turns := k.followUpTurns(t)
	if len(turns) != 1 {
		t.Fatalf("got %d deliveries", len(turns))
	}
	q := turns[0]
	if q.Request.Task == (admission.Reference{}) || q.Request.Cause != "message_1" || !strings.Contains(q.Request.Prompt, "Required decision: resolve_contested upload") || !strings.Contains(q.Request.Prompt, "Live evidence") {
		t.Fatalf("missing live reason: %+v", q.Request)
	}
	model := watchModel()
	runner := k.runner(model)
	_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: q.Request.TurnID}})
	fixturekit.Must(t, err)
	for i := 0; i < 5; i++ {
		k.at = k.at.Add(time.Hour)
		k.pass(t)
	}
	if len(k.followUpTurns(t)) != 1 || len(model.Calls()) != 1 {
		t.Fatalf("turns=%d models=%d", len(k.followUpTurns(t)), len(model.Calls()))
	}
}

func TestStructuredWatchValidatesTargetsAndParameters(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitImplementing)
	scope := k.turn(t, "input", "Validate watches")
	tool, _ := k.tools(scope)
	for _, raw := range []string{
		`{"after":"5m","reason":"run a script"}`,
		`{"condition":{"kind":"script","source":"exit 0"},"decision":{"kind":"resolve_contested","id":"upload"}}`,
		`{"condition":{"kind":"blocker_removed","blocker":{"kind":"unit","id":"missing"}},"decision":{"kind":"resolve_contested","id":"upload"}}`,
		`{"condition":{"kind":"task_result","agent":"absent","turn":"absent"},"decision":{"kind":"resolve_contested","id":"upload"}}`,
		`{"condition":{"kind":"blocker_removed","blocker":{"kind":"unit","id":"dependency"}},"decision":{"kind":"arbitrary","id":"upload"}}`,
		`{"condition":{"kind":"outcome_missing","unit":"upload","expected":"merged","deadline":"tomorrow"},"decision":{"kind":"resolve_contested","id":"upload"}}`,
		`{"workstream":"w_00000000000000000000000000000099","action":"cancel"}`,
		`{"condition":{"kind":"task_result","agent":"worker","turn":"x","blocker":{"kind":"unit","id":"dependency"}},"decision":{"kind":"resolve_contested","id":"upload"}}`,
	} {
		got := intakefixture.Handle(t, tool, raw)
		if !strings.Contains(got, `"recorded":false`) || !strings.Contains(got, "Supported conditions") {
			t.Fatalf("invalid condition accepted or alternatives missing: %s", got)
		}
	}
	if len(k.pending(t)) != 0 {
		t.Fatal("refusals wrote watches")
	}
	k.blocker(t, tool)
	if len(k.pending(t)) != 1 {
		t.Fatal("valid condition refused")
	}
}

func TestWatchTaskResultLeavesAutomaticProgressQuiet(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprint("failed=", failed), func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.unit(t, "upload", UnitImplementing)
			k.worker(t)
			scope := k.turn(t, "input", "Watch the named task")
			tool, _ := k.tools(scope)
			k.watch(t, tool, watchCondition{Kind: "task_result", Agent: "worker", Turn: "implement"}, watchDecision{Kind: "resolve_contested", ID: "upload"})
			k.finish(t, "input")
			k.at = k.at.Add(time.Hour)
			k.pass(t)
			if len(k.followUpTurns(t)) != 0 {
				t.Fatal("running task woke manager")
			}
			k.workerResult(t, failed)
			k.at = k.at.Add(time.Minute)
			k.pass(t)
			if len(k.followUpTurns(t)) != 0 {
				t.Fatal("result with no outstanding manager decision woke manager")
			}
			if failed {
				k.unit(t, "upload", UnitContested)
				k.at = k.at.Add(time.Minute)
				k.pass(t)
				if len(k.followUpTurns(t)) != 1 {
					t.Fatal("relevant failure and outstanding contest did not wake manager")
				}
			} else if len(k.pending(t)) != 0 {
				t.Fatal("automatic result retained an irrelevant watch")
			}
		})
	}
}

func TestWatchDeadlineRequiresAnOutstandingDecision(t *testing.T) {
	for _, state := range []string{UnitImplementing, UnitWaiting, UnitReady, UnitChecking, UnitMerged, UnitContested} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.unit(t, "upload", UnitImplementing)
			scope := k.turn(t, "input", "Observe missing outcome")
			tool, _ := k.tools(scope)
			k.watch(t, tool, watchCondition{Kind: "outcome_missing", Unit: "upload", Expected: UnitMerged, Deadline: k.at.Add(time.Hour)}, watchDecision{Kind: "resolve_contested", ID: "upload"})
			k.finish(t, "input")
			k.at = k.at.Add(30 * time.Minute)
			k.pass(t)
			if len(k.followUpTurns(t)) != 0 {
				t.Fatal("watch delivered before deadline")
			}
			if state != UnitImplementing {
				k.unit(t, "upload", state)
			}
			k.at = k.at.Add(time.Hour)
			k.pass(t)
			k.pass(t)
			want := 0
			if state == UnitContested {
				want = 1
			}
			if len(k.followUpTurns(t)) != want {
				t.Fatalf("expired deadline with %s: got %d turns, want %d", state, len(k.followUpTurns(t)), want)
			}
		})
	}
}

func TestWatchReplacementCancellationAndResolvedQueueStayQuiet(t *testing.T) {
	for _, settlement := range []string{"replace", "cancel", "resolve"} {
		t.Run(settlement, func(t *testing.T) {
			t.Parallel()
			k := newFollowUpKit(t)
			k.unit(t, "upload", UnitContested)
			k.unit(t, "dependency", UnitMerged)
			scope := k.turn(t, "input", "Watch the decision")
			tool, _ := k.tools(scope)
			k.blocker(t, tool)
			k.at = k.at.Add(time.Minute)
			k.pass(t)
			turns := k.followUpTurns(t)
			if len(turns) != 1 {
				t.Fatalf("got %d turns", len(turns))
			}
			if settlement == "resolve" {
				k.unit(t, "upload", UnitImplementing)
			} else {
				if settlement == "cancel" {
					out := intakefixture.Handle(t, tool, `{"action":"cancel"}`)
					if !strings.Contains(out, `"recorded":true`) {
						t.Fatal(out)
					}
				} else {
					k.watch(t, tool, watchCondition{Kind: "outcome_missing", Unit: "upload", Expected: UnitMerged, Deadline: k.at.Add(time.Hour)}, watchDecision{Kind: "resolve_contested", ID: "upload"})
				}
			}
			k.finish(t, "input")
			model := watchModel()
			runner := k.runner(model)
			advice := 0
			runner.Advise = func(context.Context, trace.TurnRequest, coreadapter.Scope) string { advice++; return "" }
			q, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: turns[0].Request.TurnID}})
			var blocked *admission.Blocked
			if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || q.Response != nil || len(q.Attempts) != 0 || len(model.Calls()) != 0 || advice != 0 {
				t.Fatalf("stale queue executed: %+v %v, models=%d advice=%d", q, err, len(model.Calls()), advice)
			}
		})
	}
}

func TestUnknownWatchObservationRetriesWithoutExecution(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitImplementing)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	f := followUps{now: k.now, profile: followUpProfile, archived: func(string) (runtime.Archive, bool) { return runtime.Archive{}, false }}
	recs, err := readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	x := recs.pending()[0]
	x.Condition.Blocker.ID = "unavailable"
	fixturekit.Must(t, recordFollowUp(context.Background(), k.repo, k.stream, recs.revision[x.ID]+1, x, followUpActor, "test", k.at))
	fixturekit.Must(t, f.pass(context.Background(), k.repo, []config.WorkstreamID{k.stream}))
	pending := k.pending(t)
	if len(pending) != 1 || pending[0].Assessment.Disposition != admission.Unknown || !pending[0].Due.After(k.at) || len(k.followUpTurns(t)) != 0 {
		t.Fatalf("unknown condition: %+v", pending)
	}
	k.unit(t, "unavailable", UnitMerged)
	k.at = k.at.Add(time.Minute)
	fixturekit.Must(t, f.pass(context.Background(), k.repo, []config.WorkstreamID{k.stream}))
	if len(k.followUpTurns(t)) != 1 {
		t.Fatal("recovered authority did not deliver decision")
	}
}

func TestWatchWithoutLiveContextSettlesAcrossRestart(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitMerged)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	calls := 0
	f := followUps{now: k.now, profile: followUpProfile,
		system: func(context.Context, *trace.Repository, config.WorkstreamID) (string, string, error) {
			calls++
			if calls == 1 {
				return "", "", &trace.NoLiveWorkgroupContextError{Workgroup: "wg_retired"}
			}
			return "system", "context", nil
		}}
	recs, err := readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	other := recs.pending()[0]
	other.ID = followUpID("other", k.stream)
	fixturekit.Must(t, recordFollowUp(t.Context(), k.repo, k.stream, 1, other, followUpActor, "test", k.at))
	fixturekit.Must(t, f.pass(t.Context(), k.repo, []config.WorkstreamID{k.stream}))
	if len(k.followUpTurns(t)) != 1 || len(k.pending(t)) != 0 {
		t.Fatal("settled watch blocked another")
	}
	fixturekit.Must(t, k.repo.Close())
	repo, err := trace.Open(k.root, k.project)
	fixturekit.Must(t, err)
	k.repo = repo
	t.Cleanup(func() { repo.Close() })
	k.at = k.at.Add(time.Hour)
	fixturekit.Must(t, f.pass(t.Context(), k.repo, []config.WorkstreamID{k.stream}))
	recs, err = readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	settled := 0
	for _, x := range recs.latest {
		if x.State == followUpObsolete && strings.Contains(x.Explanation, "no live repo context") {
			settled++
		}
	}
	if calls != 2 || settled != 1 || len(k.followUpTurns(t)) != 1 {
		t.Fatalf("calls %d settled %d turns %d", calls, settled, len(k.followUpTurns(t)))
	}
}

func TestLegacyAndNoWorkReassessmentStartsNoTurns(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitMerged)
	scope := k.turn(t, "stall", "Stall notice. "+stallTurnRule)
	_, action := k.tools(scope)
	result := decodeQueued(t, intakefixture.Handle(t, action, `{"unit":"upload","to":"ready"}`))
	if len(result.Queued) != 0 || result.Reassessment == "" || result.NothingWillRun == "" {
		t.Fatalf("no-work result: %+v", result)
	}
	k.finish(t, "stall")
	legacy := followUp{ID: followUpID(scope.Thread, ""), Reason: "Check back in an hour", ScheduledAt: k.at, Due: k.at.Add(time.Hour), Turn: "stall", State: followUpPending, By: "service"}
	fixturekit.Must(t, recordFollowUp(context.Background(), k.repo, k.stream, 1, legacy, followUpActor, "stall", k.at))
	for i := 0; i < 5; i++ {
		k.at = k.at.Add(time.Hour)
		k.pass(t)
	}
	recs, err := readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	if got := recs.latest[legacy.ID]; got.State != followUpObsolete || !strings.Contains(got.Explanation, "legacy prose") {
		t.Fatalf("unsafe legacy record: %+v", got)
	}
	if len(k.pending(t)) != 0 || len(k.followUpTurns(t)) != 0 {
		t.Fatal("deterministic reassessment started a timer chain")
	}
}

func TestWatchConcurrentScanAndReservationRecovery(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitImplementing)
	k.unit(t, "dependency", UnitMerged)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	k.unit(t, "upload", UnitContested)
	f := followUps{now: k.now, profile: followUpProfile}
	recs, err := readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	x := recs.pending()[0]
	a := f.assess(context.Background(), k.repo, k.stream, &x)
	if a.Disposition != admission.Actionable {
		t.Fatalf("assessment %+v", a)
	}
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	profile, _ := followUpProfile()
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "reserved", Revision: 1, Project: k.repo.Project(), Workstream: k.stream, At: k.at, Actor: followUpActor, Cause: scope.Turn}, AgentID: trace.Manager, ThreadID: th.Identity.ThreadID, TurnID: "reserved", Profile: profile, Prompt: "A condition requires a decision"}
	delivery, err := f.port(k.repo, k.stream).Reserve(context.Background(), watchTask(k.repo, k.stream, x, a), req)
	fixturekit.Must(t, err)
	fixturekit.Must(t, k.repo.Close())
	reopened, err := trace.Open(k.root, k.project)
	fixturekit.Must(t, err)
	k.repo = reopened
	t.Cleanup(func() { reopened.Close() })
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { errs <- f.pass(context.Background(), k.repo, []config.WorkstreamID{k.stream}) }()
	}
	for i := 0; i < 4; i++ {
		fixturekit.Must(t, <-errs)
	}
	turns := k.followUpTurns(t)
	if len(turns) != 1 || turns[0].Request.Task != delivery.Reference {
		t.Fatalf("reservation recovery duplicated delivery: %+v", turns)
	}
	model := watchModel()
	runner := k.runner(model)
	_, err = runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	fixturekit.Must(t, err)
	k.at = k.at.Add(24 * time.Hour)
	k.pass(t)
	if len(k.followUpTurns(t)) != 1 || len(model.Calls()) != 1 {
		t.Fatal("completed delivery refired")
	}
}

func TestNamedWatchRetirementUsesSharedManagerAuthority(t *testing.T) {
	for _, cross := range []bool{false, true} {
		t.Run(fmt.Sprint("cross=", cross), func(t *testing.T) {
			t.Parallel()
			s, manager, g := workgroupFeedFixture(t, cross, 2)
			host, member := g.Members[0], g.Members[1]
			target, stream, why, err := manager.ManagerMember(host, member)
			fixturekit.Must(t, err)
			if why != "" {
				t.Fatal(why)
			}
			at := time.Now().UTC()
			k := &followUpKit{repo: target, project: config.Project{ID: target.Project()}, stream: stream, at: at}
			k.unit(t, "upload", UnitContested)
			k.unit(t, "dependency", UnitMerged)
			feature, err := target.Workflow(stream, trace.FeatureSubject)
			fixturekit.Must(t, err)
			if feature.Value == "" {
				h := trace.Header{Schema: "osmia.trace.transition", Version: trace.Version, ID: "watch-building", Revision: 1, Project: target.Project(), Workstream: stream, At: at, Actor: serviceActor, Cause: "test"}
				_, err := target.Transact(context.Background(), trace.Transaction{Transition: trace.Transition{Header: h, Subject: trace.FeatureSubject, To: BuildingState, Reason: "test"}})
				fixturekit.Must(t, err)
			}
			scope := intakefixture.ClaimManagerTurn(t, manager, manager.Project(), host, func() time.Time { return at }, intakefixture.ManagerTurnInput{Turn: "watch-input", Prompt: "Observe the member", Actor: ownerActor, Cause: "owner-message", Token: "watch-owner", Directory: "manager"})
			tool := newFollowUpTool(manager, scope, func() time.Time { return at })
			raw := fmt.Sprintf(`{"workstream":%q,"condition":{"kind":"blocker_removed","blocker":{"kind":"unit","id":"dependency"}},"decision":{"kind":"resolve_contested","id":"upload"}}`, member)
			out := intakefixture.Handle(t, tool, raw)
			if !strings.Contains(out, `"recorded":true`) {
				t.Fatal(out)
			}
			fixturekit.AnswerManager(t, manager, host, "watch-input", "Watching the decision")
			records, err := readFollowUps(manager, host)
			fixturekit.Must(t, err)
			if len(records.pending()) != 1 || records.pending()[0].Workstream != member {
				t.Fatalf("watch has no shared trace owner: %+v", records)
			}
			fixturekit.Must(t, s.store.SetArchived(runtime.Archive{Workgroup: g.ID, Project: target.Project(), Workstream: member, State: AbandonedState, Resolved: true, ArchivedAt: at, ResolutionEvidence: "cancelled"}))
			f := followUps{now: func() time.Time { return at }, profile: followUpProfile, archived: s.archivedWorkstream}
			fixturekit.Must(t, f.pass(context.Background(), manager, []config.WorkstreamID{host}))
			records, err = readFollowUps(manager, host)
			fixturekit.Must(t, err)
			if len(records.pending()) != 0 {
				t.Fatal("archived member retained pending watch")
			}
			th, err := manager.Thread(host, trace.Manager)
			fixturekit.Must(t, err)
			if len(th.Turns) != 1 {
				t.Fatalf("archived member started a conversion turn: %+v", th.Turns)
			}
		})
	}
}

func TestWatchDeliveryInfrastructureRetriesKeepOneIdentity(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitMerged)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	k.pass(t)
	model := &adaptertest.Turns{Script: *adaptertest.NewScript[coreadapter.PreparedTurn, coreadapter.SessionResult](
		adaptertest.Reply[coreadapter.SessionResult]{Value: coreadapter.SessionResult{ExitCode: 1, Session: coreadapter.BackendSession{Backend: "claude", ID: "failed-session"}}},
		adaptertest.Reply[coreadapter.SessionResult]{Value: coreadapter.SessionResult{ExitCode: 1, Session: coreadapter.BackendSession{Backend: "claude", ID: "failed-session"}}},
		adaptertest.Reply[coreadapter.SessionResult]{Value: coreadapter.SessionResult{ExitCode: 1, Session: coreadapter.BackendSession{Backend: "claude", ID: "failed-session"}}},
	)}
	runner := k.runner(model)
	q, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	fixturekit.Must(t, err)
	if len(model.Calls()) != 3 || len(q.Attempts) != 3 || q.Status() != "failed" {
		t.Fatalf("unbounded watch retry: calls=%d %+v", len(model.Calls()), q)
	}
	for i := 0; i < 5; i++ {
		k.at = k.at.Add(time.Hour)
		k.pass(t)
	}
	if len(k.followUpTurns(t)) != 1 || len(model.Calls()) != 3 {
		t.Fatal("failed delivery acquired a new timer identity")
	}
}

func TestQuestionResultWatchSettlesAfterAnswer(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitImplementing)
	k.worker(t)
	ctx := context.Background()
	worker, err := k.repo.ClaimTurn(ctx, k.stream, "worker", "worker-token", filepath.Join(t.TempDir(), "worker"), k.at)
	fixturekit.Must(t, err)
	question, err := k.repo.Ask(ctx, "worker", coreadapter.Scope{Project: string(k.project.ID), Workstream: string(k.stream), Unit: "upload", Role: "mason", Thread: "worker", Turn: "implement"}, "Which format?", k.at)
	fixturekit.Must(t, err)
	scope := k.turn(t, "input", "Observe the question result")
	tool, _ := k.tools(scope)
	k.watch(t, tool, watchCondition{Kind: "task_result", Agent: "worker", Turn: "implement"}, watchDecision{Kind: "answer_question", ID: question.ID})
	h := worker.Request.Header
	h.ID, h.Schema = "worker-question-result", "osmia.trace.turn-response"
	fixturekit.Must(t, k.repo.CaptureTurn(ctx, worker.Claim.Token, trace.TurnResponse{Header: h, AgentID: "worker", ThreadID: "worker", TurnID: "implement", RequestID: worker.Request.ID, RequestRevision: 1, Result: coreadapter.SessionResult{StartedAt: k.at, SessionDirectory: worker.Claim.SessionDirectory, Session: coreadapter.BackendSession{Backend: "claude", ID: "worker-session"}}}))
	fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, "worker", "implement", worker.Claim.Token, k.at))
	k.pass(t)
	if len(k.followUpTurns(t)) != 1 {
		t.Fatal("open question result did not deliver")
	}
	_, err = k.repo.AnswerQuestion(ctx, trace.Manager, scope, question.ID, "Use JSON", []string{"spec.md#1"}, k.at)
	fixturekit.Must(t, err)
	k.finish(t, "input")
	k.pass(t)
	model := watchModel()
	runner := k.runner(model)
	q, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: k.followUpTurns(t)[0].Request.TurnID}})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || q.Response != nil || len(model.Calls()) != 0 {
		t.Fatalf("answered question started a model: %+v %v", q, err)
	}
}

func TestInterruptedWatchRecoveryRetainsDeliveryAndBound(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitMerged)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	k.at = k.at.Add(time.Minute)
	k.pass(t)
	delivery := k.followUpTurns(t)[0].Request.Task
	replies := make([]adaptertest.Reply[coreadapter.SessionResult], 3)
	for i := range replies {
		replies[i].Value = coreadapter.SessionResult{Cancelled: true, Session: coreadapter.BackendSession{Backend: "claude", ID: "interrupted-session"}}
	}
	model := &adaptertest.Turns{Script: *adaptertest.NewScript[coreadapter.PreparedTurn, coreadapter.SessionResult](replies...)}
	s := &Service{}
	s.options.Reconciliation.Now = k.now
	runner := k.runner(model)
	for i := 0; i < 3; i++ {
		q, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), fmt.Sprint(i))})
		fixturekit.Must(t, err)
		if q.Status() != "interrupted" || q.Request.Task != delivery {
			t.Fatalf("interrupted delivery: %+v", q)
		}
		k.at = k.at.Add(time.Minute)
		turn, err := s.recoverContinuation(context.Background(), k.repo, k.stream, trace.Manager, q.Request.TurnID, q.Request.Profile)
		fixturekit.Must(t, err)
		if i < 2 && turn == "" || i == 2 && turn != "" {
			t.Fatalf("recovery bound at %d: %q", i, turn)
		}
	}
	k.at = k.at.Add(24 * time.Hour)
	k.pass(t)
	if len(k.followUpTurns(t)) != 1 || len(model.Calls()) != 3 {
		t.Fatalf("watch refired beyond recovery bound: watch turns=%d models=%d", len(k.followUpTurns(t)), len(model.Calls()))
	}
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	if len(th.Turns) != 4 {
		t.Fatalf("unexpected recovery turns: %+v", th.Turns)
	}
}

func TestWatchRelevantEvidenceSupersedesAQueuedDelivery(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitMerged)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	k.at = k.at.Add(time.Minute)
	k.pass(t)
	first := k.followUpTurns(t)[0]
	k.unit(t, "dependency", UnitImplementing)
	k.pass(t)
	k.unit(t, "dependency", UnitMerged)
	k.pass(t)
	k.pass(t)
	turns := k.followUpTurns(t)
	if len(turns) != 2 || turns[0].Request.Task == turns[1].Request.Task {
		t.Fatalf("changed evidence has no distinct delivery: %+v", turns)
	}
	model := watchModel()
	runner := k.runner(model)
	q, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: turns[1].Request.TurnID}})
	fixturekit.Must(t, err)
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	if q.Request.TurnID == first.Request.TurnID || len(model.Calls()) != 1 || th.Turns[1].Response != nil || th.Turns[1].Status() != admission.SuppressedOutcome {
		t.Fatalf("superseded delivery ran: %+v calls=%d", th, len(model.Calls()))
	}
}

func TestQuestionBlockerRemovalWakesForOutstandingContest(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitImplementing)
	k.unit(t, "review", UnitContested)
	k.worker(t)
	ctx := context.Background()
	worker, err := k.repo.ClaimTurn(ctx, k.stream, "worker", "worker-token", filepath.Join(t.TempDir(), "worker"), k.at)
	fixturekit.Must(t, err)
	question, err := k.repo.Ask(ctx, "worker", coreadapter.Scope{Project: string(k.project.ID), Workstream: string(k.stream), Unit: "upload", Role: "mason", Thread: "worker", Turn: "implement"}, "Which format?", k.at)
	fixturekit.Must(t, err)
	h := worker.Request.Header
	h.ID, h.Schema = "worker-question-result", "osmia.trace.turn-response"
	fixturekit.Must(t, k.repo.CaptureTurn(ctx, worker.Claim.Token, trace.TurnResponse{Header: h, AgentID: "worker", ThreadID: "worker", TurnID: "implement", RequestID: worker.Request.ID, RequestRevision: 1, Result: coreadapter.SessionResult{StartedAt: k.at, SessionDirectory: worker.Claim.SessionDirectory, Session: coreadapter.BackendSession{Backend: "claude", ID: "worker-session"}}}))
	fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, "worker", "implement", worker.Claim.Token, k.at))
	scope := k.turn(t, "input", "Observe the blocker")
	tool, _ := k.tools(scope)
	k.watch(t, tool, watchCondition{Kind: "blocker_removed", Blocker: &watchBlocker{Kind: "question", ID: question.ID}}, watchDecision{Kind: "resolve_contested", ID: "review"})
	k.pass(t)
	if len(k.followUpTurns(t)) != 0 {
		t.Fatal("unanswered blocker woke manager")
	}
	_, err = k.repo.AnswerQuestion(ctx, trace.Manager, scope, question.ID, "Use JSON", []string{"spec.md#1"}, k.at)
	fixturekit.Must(t, err)
	k.finish(t, "input")
	k.pass(t)
	if len(k.followUpTurns(t)) != 1 {
		t.Fatal("removed blocker with an outstanding contest did not deliver")
	}
	model := watchModel()
	runner := k.runner(model)
	_, err = runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager")})
	fixturekit.Must(t, err)
	if len(model.Calls()) != 1 {
		t.Fatalf("blocker removal invoked %d models", len(model.Calls()))
	}
}

func TestWatchReplacementCanDeliverButCannotResetExecutedDecision(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitMerged)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.pass(t)
	deadline := k.at.Add(time.Hour)
	k.watch(t, tool, watchCondition{Kind: "outcome_missing", Unit: "upload", Expected: UnitMerged, Deadline: deadline}, watchDecision{Kind: "resolve_contested", ID: "upload"})
	k.finish(t, "input")
	k.at = deadline
	k.pass(t)
	turns := k.followUpTurns(t)
	if len(turns) != 2 {
		t.Fatalf("replacement did not get its own unexecuted delivery: %+v", turns)
	}
	model := watchModel()
	runner := k.runner(model)
	_, err := runner.RunNext(context.Background(), k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: turns[1].Request.TurnID}})
	fixturekit.Must(t, err)
	scope = k.turn(t, "owner-input", "Observe same decision again")
	tool, _ = k.tools(scope)
	k.watch(t, tool, watchCondition{Kind: "outcome_missing", Unit: "upload", Expected: UnitMerged, Deadline: k.at.Add(time.Hour)}, watchDecision{Kind: "resolve_contested", ID: "upload"})
	k.finish(t, "owner-input")
	k.at = k.at.Add(time.Hour)
	k.pass(t)
	if len(k.followUpTurns(t)) != 2 || len(model.Calls()) != 1 {
		t.Fatal("registration reset an executed decision")
	}
}

func TestResolvedWatchDoesNotNeedItsBlockerObserver(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.unit(t, "upload", UnitContested)
	k.unit(t, "dependency", UnitImplementing)
	scope := k.turn(t, "input", "Observe")
	tool, _ := k.tools(scope)
	k.blocker(t, tool)
	k.finish(t, "input")
	recs, err := readFollowUps(k.repo, k.stream)
	fixturekit.Must(t, err)
	x := recs.pending()[0]
	x.Condition.Blocker.ID = "unavailable"
	fixturekit.Must(t, recordFollowUp(context.Background(), k.repo, k.stream, recs.revision[x.ID]+1, x, followUpActor, "test", k.at))
	k.unit(t, "upload", UnitMerged)
	k.pass(t)
	if len(k.pending(t)) != 0 || len(k.followUpTurns(t)) != 0 {
		t.Fatal("resolved decision waited for an irrelevant blocker observer")
	}
}

func TestLegacyWatchRecoveryCannotStartAnotherModel(t *testing.T) {
	t.Parallel()
	k := newFollowUpKit(t)
	k.turn(t, "input", "Historical manager context")
	k.finish(t, "input")
	ctx := context.Background()
	profile, _ := followUpProfile()
	req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: trace.Version, ID: "legacy-request", Revision: 1, Project: k.repo.Project(), Workstream: k.stream, At: k.at, Actor: followUpActor, Cause: "legacy-record"}, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: "legacy-turn", Profile: profile, Prompt: "Check back on progress"}
	_, err := k.repo.EnqueueTurn(ctx, req)
	fixturekit.Must(t, err)
	q, err := k.repo.ClaimTurn(ctx, k.stream, trace.Manager, "legacy-claim", filepath.Join(t.TempDir(), "legacy"), k.at)
	fixturekit.Must(t, err)
	h := req.Header
	h.Schema, h.ID = "osmia.trace.turn-response", "legacy-response"
	fixturekit.Must(t, k.repo.CaptureTurn(ctx, q.Claim.Token, trace.TurnResponse{Header: h, AgentID: trace.Manager, ThreadID: trace.Manager, TurnID: req.TurnID, RequestID: req.ID, RequestRevision: 1, Result: coreadapter.SessionResult{StartedAt: k.at, SessionDirectory: q.Claim.SessionDirectory, Session: coreadapter.BackendSession{Backend: "claude", ID: "legacy-session"}, Cancelled: true}}))
	fixturekit.Must(t, k.repo.CompleteTurn(ctx, k.stream, trace.Manager, req.TurnID, q.Claim.Token, k.at))
	s := &Service{}
	s.options.Reconciliation.Now = k.now
	turn, err := s.recoverContinuation(ctx, k.repo, k.stream, trace.Manager, req.TurnID, profile)
	fixturekit.Must(t, err)
	if turn == "" {
		t.Fatal("historical continuation was not established")
	}
	model := watchModel()
	runner := k.runner(model)
	runner.Assess = s.assessTurn(k.repo)
	settled, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), "manager"), Scope: coreadapter.Scope{Turn: turn}})
	var blocked *admission.Blocked
	if !errors.As(err, &blocked) || blocked.Assessment.Disposition != admission.Obsolete || settled.Response != nil || len(model.Calls()) != 0 {
		t.Fatalf("legacy recovery started a model: %+v %v models=%d", settled, err, len(model.Calls()))
	}
	th, err := k.repo.Thread(k.stream, trace.Manager)
	fixturekit.Must(t, err)
	if th.Turns[1].Response == nil || th.Turns[1].Response.ID != "legacy-response" {
		t.Fatal("legacy captured effects were discarded")
	}
}
