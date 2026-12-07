package runtime_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
)

func cleanupChild(t *testing.T, child *kr.Child) {
	t.Helper()
	if child == nil {
		return
	}
	if kr.Inspect(child.Process) == kr.Owned {
		_, err := kr.Interrupt(child.Process)
		if err != nil {
			t.Error(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("fake process did not stop")
	}
}

func startFake(t *testing.T, dir string, args ...string) *kr.Child {
	t.Helper()
	executable, err := os.Executable()
	must(t, err)
	arguments := append([]string{"-test.run=^TestKitchenFakeProcess$", "--", "--runtime-process"}, args...)
	cmd := exec.Command(executable, arguments...)
	cmd.Dir = dir
	child, result, err := kr.StartProcess(cmd, filepath.Join(dir, "output"))
	must(t, err)
	t.Cleanup(func() { cleanupChild(t, child) })
	if result.Acceptance != kr.Unknown {
		t.Fatal("OS exec falsely proved CLI acceptance")
	}
	waitFile(t, filepath.Join(dir, "fixture-ready"))
	return child
}

func TestKitchenProcessOwnershipRejectsReuseAndUnrelatedApps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent := startFake(t, dir, "--spawn-app")
	group, err := syscall.Getpgid(parent.Process.Identity.PID)
	must(t, err)
	if group != parent.Process.Identity.PID {
		t.Fatal("chef shares the launcher's process group")
	}
	waitFile(t, filepath.Join(dir, "fixture-child.pid"))
	waitFile(t, filepath.Join(dir, "fixture-app-ready"))
	pid, err := strconv.Atoi(read(t, filepath.Join(dir, "fixture-child.pid")))
	must(t, err)
	app, err := kr.TrackChild(parent.Process, pid, "app")
	must(t, err)
	t.Cleanup(func() {
		if kr.Inspect(app) == kr.Owned {
			_, err := kr.Interrupt(app)
			if err != nil {
				t.Error(err)
			}
		}
	})
	unrelated := startFake(t, t.TempDir())
	if _, err := kr.TrackChild(parent.Process, unrelated.Process.Identity.PID, "helper"); err == nil {
		t.Fatal("unrelated app was adopted as an owned child")
	}
	reused := parent.Process
	reused.Identity.Started += "-different-incarnation"
	if kr.Inspect(reused) != kr.Reused {
		t.Fatal("PID reuse was not distinguished")
	}
	result, err := kr.Interrupt(reused)
	if err == nil || result.Stage != "uncertain" || kr.Inspect(parent.Process) != kr.Owned {
		t.Fatal("stale process identity permitted a signal")
	}
	unknown := parent.Process
	unknown.Identity.Boot = ""
	if kr.Inspect(unknown) != kr.Uninspectable {
		t.Fatal("incomplete ownership was claimed verified")
	}
	result, err = kr.Interrupt(parent.Process)
	must(t, err)
	if result.Stage != "requested" {
		t.Fatal("signal delivery was claimed stopped")
	}
	must(t, parent.Wait())
	if kr.Inspect(parent.Process) != kr.Gone || kr.Inspect(unrelated.Process) != kr.Owned || kr.Inspect(app) != kr.Owned {
		t.Fatal("lead interruption swept up unrelated or independently tracked apps")
	}
}

func TestKitchenProcessSurvivesLauncherExitWithRetainedOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.Command(executable, "-test.run=^TestKitchenDetachedLauncher$", "--", dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fake local launcher: %v: %s", err, out)
	}
	var process kr.Process
	must(t, json.Unmarshal([]byte(read(t, filepath.Join(dir, "owned.json"))), &process))
	t.Cleanup(func() {
		if kr.Inspect(process) == kr.Owned {
			_, err := kr.Interrupt(process)
			if err != nil {
				t.Error(err)
			}
		}
	})
	waitFile(t, filepath.Join(dir, "fixture-ready"))
	if kr.Inspect(process) != kr.Owned {
		t.Fatal("launcher exit killed or lost owned process identity")
	}
	if !strings.Contains(read(t, process.Stdout), "--runtime-process") {
		t.Fatal("direct child output did not survive launcher exit")
	}
	result, err := kr.Interrupt(process)
	must(t, err)
	if result.Stage != "requested" {
		t.Fatal("restart interruption claimed immediate success")
	}
	waitGone(t, process)
	if !strings.Contains(read(t, process.Stdout), "interrupted") {
		t.Fatal("output after launcher exit was not retained")
	}
}

func waitGone(t *testing.T, p kr.Process) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for kr.Inspect(p) != kr.Gone {
		select {
		case <-deadline.C:
			t.Fatal("owned fake process still present after interruption")
		case <-tick.C:
		}
	}
}

func TestKitchenDetachedLauncher(t *testing.T) {
	if len(os.Args) < 2 {
		return
	}
	dir := os.Args[len(os.Args)-1]
	if !filepath.IsAbs(dir) {
		return
	}
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.Command(executable, "-test.run=^TestKitchenFakeProcess$", "--", "--runtime-process")
	cmd.Dir = dir
	child, _, err := kr.StartProcess(cmd, filepath.Join(dir, "output"))
	must(t, err)
	b, err := json.Marshal(child.Process)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "owned.json"), b, 0600))
	os.Exit(0)
}

func TestKitchenProcessRejectedExecProvesNoStart(t *testing.T) {
	t.Parallel()
	child, result, err := kr.StartProcess(exec.Command("/missing/kitchen-test-executable"), t.TempDir())
	if err == nil || child != nil || result.Acceptance != kr.NotStarted {
		t.Fatal("OS exec rejection lost no-start certainty")
	}
}
