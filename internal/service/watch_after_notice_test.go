package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/thread"
	"github.com/kpenfound/osmia/internal/trace"
)

type watchingManager struct {
	k     *followUpKit
	mu    sync.Mutex
	calls []coreadapter.PreparedTurn
	watch map[string]string
}

func (m *watchingManager) Run(ctx context.Context, p coreadapter.PreparedTurn) (coreadapter.SessionResult, error) {
	m.mu.Lock()
	m.calls = append(m.calls, p)
	input := m.watch[p.Scope.Turn]
	m.mu.Unlock()
	if input != "" {
		out, err := newFollowUpTool(m.k.repo, p.Scope, m.k.now).Handle(ctx, json.RawMessage(input))
		if err != nil {
			return coreadapter.SessionResult{}, err
		}
		if !strings.Contains(string(out), `"recorded":true`) {
			return coreadapter.SessionResult{}, &watchRefused{string(out)}
		}
	}
	return coreadapter.SessionResult{Session: coreadapter.BackendSession{Backend: "claude", ID: "manager-" + p.Scope.Turn}, FinalResponse: "Decided what to observe."}, nil
}

func (m *watchingManager) turns() []coreadapter.PreparedTurn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]coreadapter.PreparedTurn(nil), m.calls...)
}

type watchRefused struct{ out string }

func (e *watchRefused) Error() string { return "watch refused: " + e.out }

func TestWatchRegisteredDuringADeliveredNoticeWakesOnceWhenItsBlockerClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newFollowUpKit(t)
	k.unit(t, "dependency", UnitImplementing)
	k.unit(t, "upload", UnitImplementing)
	s := notificationService(k)
	notificationTransition(t, k, trace.UnitSubject("upload"), UnitContested, trace.NoticeKind)
	d := notificationDeliverer(t, s, k.repo, k.repo)
	fixturekit.Must(t, d.Pass(ctx))
	manager, err := k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 1 {
		t.Fatalf("the contest notice queued %d manager turns, want 1", len(manager.Turns))
	}
	notice := manager.Turns[0].Request
	if !strings.Contains(notice.Prompt, "Required decision: resolve contested unit upload") {
		t.Fatalf("notice prompt: %s", notice.Prompt)
	}
	condition, err := json.Marshal(map[string]any{"condition": watchCondition{Kind: "blocker_removed", Blocker: &watchBlocker{Kind: "unit", ID: "dependency"}}, "decision": watchDecision{Kind: "resolve_contested", ID: "upload"}})
	fixturekit.Must(t, err)
	model := &watchingManager{k: k, watch: map[string]string{notice.TurnID: string(condition)}}
	run := func(dir string) error {
		runner := thread.Runner{Store: k.repo, Now: k.now, MaxRetries: TurnRetries, Turns: model, Assess: s.assessTurn(k.repo)}
		_, err := runner.RunNext(ctx, k.stream, trace.Manager, coreadapter.PreparedTurn{SessionDirectory: filepath.Join(t.TempDir(), dir)})
		return err
	}
	fixturekit.Must(t, run("notice"))
	if len(k.pending(t)) != 1 {
		t.Fatalf("the notice turn left no pending watch: %+v", k.pending(t))
	}

	for i := range 4 {
		k.at = k.at.Add(time.Hour)
		k.pass(t)
		fixturekit.Must(t, d.Pass(ctx))
		if i == 1 {
			k.reopen(t)
			s = notificationService(k)
			d = notificationDeliverer(t, s, k.repo, k.repo)
		}
	}
	if turns := k.followUpTurns(t); len(turns) != 0 || len(model.turns()) != 1 {
		t.Fatalf("a false blocker condition started work: watch turns=%d models=%d", len(turns), len(model.turns()))
	}

	k.unit(t, "dependency", UnitMerged)
	k.at = k.at.Add(time.Minute)
	k.pass(t)
	k.pass(t)
	turns := k.followUpTurns(t)
	if len(turns) != 1 {
		recs, _ := readFollowUps(k.repo, k.stream)
		t.Fatalf("the cleared blocker delivered %d watch turns, want 1; watches=%+v", len(turns), recs.latest)
	}
	wake := turns[0].Request
	if wake.Task == (admission.Reference{}) || wake.Cause != notice.TurnID || !strings.Contains(wake.Prompt, "blocker_removed") || !strings.Contains(wake.Prompt, "Required decision: resolve_contested upload") || !strings.Contains(wake.Prompt, "blocker unit dependency is merged") {
		t.Fatalf("the wake lacks its condition, evidence or decision: %+v", wake)
	}
	fixturekit.Must(t, run("wake"))
	for i := range 4 {
		k.at = k.at.Add(time.Hour)
		k.pass(t)
		fixturekit.Must(t, d.Pass(ctx))
		if i == 1 {
			k.reopen(t)
			s = notificationService(k)
			d = notificationDeliverer(t, s, k.repo, k.repo)
		}
	}
	if turns := k.followUpTurns(t); len(turns) != 1 || len(model.turns()) != 2 {
		t.Fatalf("an unchanged decision repeated: watch turns=%d models=%d", len(turns), len(model.turns()))
	}
	manager, err = k.repo.ManagerThread(k.stream)
	fixturekit.Must(t, err)
	if len(manager.Turns) != 2 {
		t.Fatalf("manager turns %d, want the notice and one wake", len(manager.Turns))
	}
}
