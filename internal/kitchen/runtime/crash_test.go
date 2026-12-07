package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/home"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type restartInput struct {
	Order  state.Order
	Intent skills.Intent
}

func TestKitchenRuntimeCrashRetainsAcceptedSideEffectsWithoutReplay(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	input, err := json.Marshal(restartInput{Order: f.order, Intent: f.request.Intent})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(f.base, "restart-input.json"), input, 0600))
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.Command(executable, "-test.run=^TestKitchenCrashLauncher$", "--", "--crash-dispatch", f.base, supplier(t))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("fixture launcher did not crash at dispatch boundary: %v: %s", err, out)
	}
	restarted, err := kr.Open(f.options)
	must(t, err)
	record, err := restarted.Read(f.order.ID)
	must(t, err)
	if len(record.Processes) != 1 {
		t.Fatal("crash lost the owned process")
	}
	process := record.Processes[0]
	t.Cleanup(func() {
		if kr.Inspect(process) == kr.Owned {
			_, err := kr.Interrupt(process)
			if err != nil {
				t.Error(err)
			}
			waitGone(t, process)
		}
	})
	if record.NativeSession != "surviving-native-session" || record.Attempt.Submission.Acceptance != kr.Unknown || kr.Inspect(process) != kr.Owned {
		t.Fatal("crash lost native state or claimed submission certainty")
	}
	initialCommit := record.Workspace.Clones[0].StartingCommit
	if git(t, record.Workspace.Clones[0].Directory, "rev-parse", "HEAD") == initialCommit {
		t.Fatal("fixture did not perform ordinary VCS work before losing acknowledgement")
	}
	calls := 0
	b := backend{start: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{}, nil
	}}
	_, err = restarted.Start(context.Background(), f.order.ID, f.request, b)
	if err == nil || calls != 0 || git(t, record.Workspace.Clones[0].Directory, "rev-list", "--count", "HEAD") != "2" {
		t.Fatal("lost acknowledgement repeated the chef or its side effect")
	}
	must(t, restarted.Flush(context.Background(), f.order.ID))
	inventory, err := f.journal.Executions(context.Background())
	must(t, err)
	if len(inventory) != 1 || inventory[0].Session != record.NativeSession || len(inventory[0].Directories) != 1 || inventory[0].Execution.Status != string(kr.Uncertain) {
		t.Fatal("local transport recovery lost directory or native session references")
	}
	must(t, restarted.Reconcile(f.order.ID, record.Attempt.ID, kr.Submission{Acceptance: kr.Accepted, Evidence: "fake CLI journal proves this native conversation accepted work", NativeSession: record.NativeSession, Process: &process}, kr.Running, time.Now().UTC()))
	b.stop = func(_ context.Context, s kr.StopRequest) (kr.StopResult, error) {
		if len(s.Processes) != 1 || s.NativeSession != record.NativeSession {
			t.Fatal("recovered stop lost ownership or native session")
		}
		return kr.Interrupt(s.Processes[0])
	}
	result, err := restarted.RequestStop(context.Background(), f.order.ID, "recovered-interrupt", b)
	must(t, err)
	if result.Stage != "requested" {
		t.Fatal("signal was claimed confirmed stopped")
	}
	waitGone(t, process)
	must(t, restarted.ConfirmStop(f.order.ID, "recovered-interrupt", kr.StopResult{Stage: "confirmed", Evidence: "fake CLI interruption observed; native state remains"}))
	stopped, err := restarted.Read(f.order.ID)
	must(t, err)
	if stopped.Phase != kr.Quiet || stopped.NativeSession != record.NativeSession || stopped.Workspace.Lead != record.Workspace.Lead {
		t.Fatal("recovered stop replaced the conversation")
	}
}

func TestKitchenCrashLauncher(t *testing.T) {
	i := slices.Index(os.Args, "--crash-dispatch")
	if i < 0 {
		return
	}
	base, supplierPath := os.Args[i+1], os.Args[i+2]
	var input restartInput
	must(t, json.Unmarshal([]byte(read(t, filepath.Join(base, "restart-input.json"))), &input))
	env, err := home.Prepare(home.Options{Home: filepath.Join(base, "home"), PersonalHome: filepath.Join(base, "personal"), Launcher: "/bin/true", Environ: []string{"PATH=" + filepath.Join(base, "bin") + ":/usr/local/go/bin:/usr/bin:/bin"}})
	must(t, err)
	w, err := workspace.Open(filepath.Join(base, "clone-records"), filepath.Join(base, "directories"), env)
	must(t, err)
	consumer, err := skills.Open(filepath.Join(base, "skills-state"), skills.ProcessAdapter{Executable: supplierPath, Arguments: []string{"complete"}}, approved{})
	must(t, err)
	journal, err := transport.OpenJournal(filepath.Join(base, "transport"))
	must(t, err)
	runtime, err := kr.Open(kr.Options{Directory: filepath.Join(base, "execution-records"), Workspaces: w, Environment: env, Skills: consumer, Journal: journal})
	must(t, err)
	b := backend{start: func(ctx context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		cmd, err := l.Environment.BackendCommand(ctx, "claude", l.Directory, []string{"--runtime-process"})
		must(t, err)
		cmd.Stdin = strings.NewReader(l.Task)
		child, _, err := kr.StartProcess(cmd, filepath.Join(base, "output"))
		must(t, err)
		observation := child.Started()
		observation.NativeSession = "surviving-native-session"
		must(t, o(observation))
		waitFile(t, filepath.Join(l.Directory, "fixture-ready"))
		os.Exit(23)
		return kr.Submission{}, nil
	}}
	_, err = runtime.Start(context.Background(), input.Order.ID, skills.Request{Intent: input.Intent, Home: env.Home, Environment: env, Targets: map[string]string{"claude": "fixture-claude", "codex": "fixture-codex"}}, b)
	t.Fatalf("crash boundary was not reached: %v", err)
}
