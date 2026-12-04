package thread

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/admission"
	a "github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/coreadapter/adaptertest"
	"github.com/kpenfound/osmia/internal/isolation"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestFinalIsolatedStartRefreshesEveryAttempt(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"resume", "rejected-resume", "retry", "fallback"} {
		t.Run(path, func(t *testing.T) {
			repo, _, _ := setup(t)
			state, current, preparations, invocations := admission.Actionable, false, 0, 0
			engine := &adaptertest.Engine{Resume: func(a.Profile, a.Profile, a.BackendSession) error { return nil }}
			engine.PrepareFor = func(agent.Grants) error {
				if current {
					preparations++
					if path == "resume" || preparations == 2 {
						state = admission.Unknown
					}
				}
				return nil
			}
			engine.OnRun = func() error {
				if !current {
					return nil
				}
				invocations++
				if path == "rejected-resume" {
					return a.ErrResumeUnavailable
				}
				return errors.New("temporary engine failure")
			}
			releases := 0
			workspace := adaptertest.Reply[a.WorkspaceLease]{Value: a.WorkspaceLease{Workspace: a.Workspace{Directory: t.TempDir(), Access: a.ReadOnly}, Lease: admissionLease{&releases}}}
			provider := &adaptertest.Workspaces{Script: *adaptertest.NewScript[a.WorkspaceRequest, a.WorkspaceLease](workspace, workspace, workspace)}
			boundary := &isolation.Turns{Workspaces: provider, Views: isolation.Views{Directory: t.TempDir()}, Engine: engine, Grants: map[string]a.Capabilities{"mason": {}},
				Select: func(context.Context, a.Scope) (isolation.Selection, error) {
					return isolation.Selection{Execution: a.ExecutionSettings{Mode: "container", Image: "fixture"}}, nil
				}}
			runner := Runner{Store: repo, Turns: boundary, Jev: unconfiguredJudge(), Now: func() time.Time { return timestamp.Add(time.Second) }, MaxRetries: 2,
				Assess: func(context.Context, trace.TurnRequest) admission.Assessment { return observedTask(state) }}
			if path == "resume" || path == "rejected-resume" {
				queueBackend(t, repo, "prior", "claude")
				if _, err := runner.RunNext(context.Background(), stream, "agent", a.PreparedTurn{SessionDirectory: t.TempDir()}); err != nil {
					t.Fatal(err)
				}
			}
			if path == "fallback" {
				runner.MaxRetries = 0
				runner.Fallbacks = map[string]a.Profile{"default": {Name: "backup", Backend: "claude", Model: "test"}}
			}
			task := admission.Task{Family: "transport-test", Key: "work", Target: admission.Target{Project: string(project), Workstream: string(stream), Kind: "unit", ID: "unit"}, Cause: "accepted-work", Decision: "implement", Evidence: observedTask(admission.Actionable).Evidence}
			req := trace.TurnRequest{Header: trace.Header{Schema: "osmia.trace.turn-request", Version: 1, Revision: 1, ID: "request-work", Project: project, Workstream: stream, At: timestamp, Actor: trace.Actor{Kind: "owner", ID: "local"}, Cause: task.Cause, Depth: 3},
				AgentID: "agent", ThreadID: "thread", TurnID: "work", Profile: a.Profile{Name: "default", Backend: "claude", Model: "test"}, SystemPrompt: "Role instructions", Prompt: "Work"}
			delivery, err := repo.ReserveTaskDelivery(context.Background(), task, observedTask(admission.Actionable), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.EnqueueTurn(context.Background(), delivery.Request); err != nil {
				t.Fatal(err)
			}
			current = true
			var refs []admission.Reference
			q, err := runner.RunNext(context.Background(), stream, "agent", a.PreparedTurn{SessionDirectory: t.TempDir(), BeforeStart: func(_ context.Context, ref admission.Reference) error { refs = append(refs, ref); return nil }})
			var blocked *admission.Blocked
			wantAttempts, wantInvocations := 2, 1
			if path == "resume" {
				wantAttempts, wantInvocations = 1, 0
			}
			if !errors.As(err, &blocked) || q.Response != nil || q.Admission == nil || len(q.Attempts) != wantAttempts || invocations != wantInvocations || !engine.Released() || q.Request.Task != delivery.Reference {
				t.Fatalf("final admission: %+v error %v, invocations %d, released %v", q, err, invocations, engine.Released())
			}
			for _, ref := range refs {
				if ref != delivery.Reference {
					t.Fatalf("attempt changed logical delivery: %+v", ref)
				}
			}
			last := q.Attempts[len(q.Attempts)-1]
			if last.Admission == nil || last.FailureClass != "" || last.Retry != nil {
				t.Fatalf("unstarted attempt consumed retries: %+v", last)
			}
			if path == "fallback" && last.Profile.Name != "backup" {
				t.Fatalf("fallback profile lost: %+v", last)
			}
			if path == "resume" && last.Path != "resume" {
				t.Fatalf("resume lost: %+v", last)
			}
			if path == "rejected-resume" && (!q.Attempts[0].ResumeRejected || last.Path != "replay") {
				t.Fatalf("rejected resume: %+v", q.Attempts)
			}
		})
	}
}
