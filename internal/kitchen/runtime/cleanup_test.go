package runtime_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

func TestRuntimeCleanupPreservesHomeAndRejectsFurtherInvocation(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	ctx := context.Background()
	record, err := f.runtime.Read(f.order.ID)
	must(t, err)
	note := filepath.Join(f.env.Home, "retain-this")
	must(t, os.WriteFile(note, []byte("notes and sessions"), 0600))
	called := false
	must(t, f.runtime.Cleanup(ctx, f.order.ID, func(inspection workspace.Inspection, remove func(bool) error) error {
		called = true
		if inspection.Unpublished {
			t.Fatal("fixture should be published")
		}
		return remove(false)
	}))
	if !called {
		t.Fatal("cleanup skipped authorization")
	}
	if _, err := os.Stat(record.Workspace.Directory); !os.IsNotExist(err) {
		t.Fatal("workspace was not removed")
	}
	if _, err := os.Stat(note); err != nil {
		t.Fatal("shared home was removed")
	}
	reopened, err := kr.Open(f.options)
	must(t, err)
	after, err := reopened.Read(f.order.ID)
	must(t, err)
	if !after.Removed || after.Workspace.Lead != record.Workspace.Lead {
		t.Fatal("removal lost durable identity")
	}
	result, err := reopened.Start(ctx, f.order.ID, f.request, backend{})
	if err == nil || result.Acceptance != kr.NotStarted {
		t.Fatal("removed workspace launched another chef")
	}
}

func TestRuntimeCleanupDefersUntrackedWorkspaceProcessAndPreservesUnrelatedProcess(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	ctx := context.Background()
	record, err := f.runtime.Read(f.order.ID)
	must(t, err)
	app, _, err := kr.StartProcess(exec.Command("sleep", "300"), filepath.Join(f.base, "unrelated-output"))
	must(t, err)
	t.Cleanup(func() { kr.Interrupt(app.Process); app.Wait() })
	unknown := exec.Command("sleep", "300")
	unknown.Dir = record.Workspace.Directory
	must(t, unknown.Start())
	t.Cleanup(func() { unknown.Process.Kill(); unknown.Wait() })
	err = f.runtime.Cleanup(ctx, f.order.ID, func(workspace.Inspection, func(bool) error) error {
		t.Fatal("uncertain process reached removal authorization")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "unverified process") {
		t.Fatalf("uncertain process was ignored: %v", err)
	}
	if kr.Inspect(app.Process) != kr.Owned {
		t.Fatal("unrelated app was interrupted")
	}
	if err := unknown.Process.Signal(os.Interrupt); err != nil {
		t.Fatal("untracked process was killed during deferred cleanup")
	}
	unknown.Wait()
}
