package isolation

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/kpenfound/osmia/internal/admission"
	a "github.com/kpenfound/osmia/internal/coreadapter"
)

type admissionWorkspace struct {
	a.Workspaces
	invalidate func()
}

func (p admissionWorkspace) Acquire(ctx context.Context, req a.WorkspaceRequest) (a.WorkspaceLease, error) {
	lease, err := p.Workspaces.Acquire(ctx, req)
	p.invalidate()
	return lease, err
}

type admissionClient struct {
	Client
	invalidate func()
}

func (c admissionClient) Files(ctx context.Context, turn ClientTurn) (Files, error) {
	files, err := c.Client.Files(ctx, turn)
	c.invalidate()
	return files, err
}

type admissionHost struct {
	a.MCPHosts
	invalidate func()
}

func (h admissionHost) Host(ctx context.Context, req a.HostRequest) (a.HostedMCP, error) {
	hosted, err := h.MCPHosts.Host(ctx, req)
	h.invalidate()
	return hosted, err
}

func TestFinalStartObservesIsolationPreparation(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"context", "selection", "client", "workspace", "view", "files", "tools", "hosting"} {
		for _, disposition := range []admission.Disposition{admission.Obsolete, admission.Unknown} {
			t.Run(stage+"/"+string(disposition), func(t *testing.T) {
				r, workspace, hosted, engine, input := fixture(t, "mason", "container")
				state, captures := admission.Actionable, 0
				input.Task = admission.Reference{Project: "project", Workstream: "stream", Delivery: "delivery"}
				input.BeforeStart = func(_ context.Context, ref admission.Reference) error {
					if ref != input.Task {
						t.Fatalf("changed reference: %+v", ref)
					}
					if workspace.acquired != 1 || len(hosted.requests) != 1 {
						t.Fatal("admission did not follow resource and tool preparation")
					}
					return &admission.Blocked{Assessment: admission.Assessment{Disposition: state, Complete: true, Explanation: "authority changed"}}
				}
				r.Capture = func(context.Context, a.Scope, *FileView, a.SessionResult) error { captures++; return nil }
				invalidate := func(at string) {
					if at == stage {
						state = disposition
					}
				}
				r.Workspaces = admissionWorkspace{r.Workspaces, func() { invalidate("workspace") }}
				r.Hosts = admissionHost{r.Hosts, func() { invalidate("hosting") }}
				r.Context = func(context.Context, a.Scope) (string, error) { invalidate("context"); return "", nil }
				selectView := r.Select
				r.Select = func(ctx context.Context, scope a.Scope) (Selection, error) {
					invalidate("selection")
					return selectView(ctx, scope)
				}
				r.Clients = func(context.Context, a.Scope, a.Profile) (Client, error) {
					invalidate("client")
					return admissionClient{Local(engine), func() { invalidate("files") }}, nil
				}
				r.Seed = func(context.Context, a.Scope, View) error { invalidate("view"); return nil }
				r.Scoped = func(context.Context, a.Scope) ([]a.Tool, error) { invalidate("tools"); return nil, nil }
				result, err := r.Run(context.Background(), input)
				var blocked *admission.Blocked
				if !errors.As(err, &blocked) || blocked.Assessment.Disposition != disposition || result.Session.ID != "" || len(engine.Requests) != 0 || captures != 0 || workspace.released != 1 || hosted.released != 1 || !engine.Released() {
					t.Fatalf("unstarted turn: %+v error %v, requests %d, captures %d, workspace releases %d, tool releases %d", result, err, len(engine.Requests), captures, workspace.released, hosted.released)
				}
				entries, err := os.ReadDir(r.Views.Directory)
				if err != nil || len(entries) != 0 {
					t.Fatalf("view cleanup: %v %v", entries, err)
				}
			})
		}
	}
}
