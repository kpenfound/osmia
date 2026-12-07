package checks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/servicetest/daggerfixture"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
)

type stepClock struct {
	at    time.Time
	calls int
	hook  func()
}

func (c *stepClock) now() time.Time {
	c.calls++
	if c.hook != nil {
		c.hook()
	}
	c.at = c.at.Add(time.Second)
	return c.at
}

func TestALaunchIsReportedWhileTheFirstDaggerCheckRuns(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "launched")
	log := installLoggingDagger(t, `i=0
while [ ! -e '`+gate+`' ]; do
 i=$((i+1)); [ $i -gt 500 ] && exit 9
 sleep 0.02
done
printf 'CHECKS  ✔ 1 passed\n✔ dag://x 1s OK\n'
`)
	clock := &stepClock{at: fixturekit.DemoStart}
	clock.hook = func() {
		if err := os.WriteFile(gate, nil, 0600); err != nil {
			t.Error(err)
		}
	}
	ctx, executed := TimeExecution(t.Context(), clock.now)
	result, err := (DaggerChecks{}).Check(ctx, t.TempDir(), Identity{}, []string{fixturekit.SmartPackageA, daggerfixture.Version})
	must(t, err)
	if result.ExitCode != 0 || len(checkInvocations(t, log)) != 2 {
		t.Fatalf("exit %d after %q: the launch was not reported while the process ran", result.ExitCode, checkInvocations(t, log))
	}
	got := executed()
	if got == nil || clock.calls != 2 || !got.LaunchedAt.Equal(fixturekit.DemoStart.Add(time.Second)) || !got.EndedAt.Equal(fixturekit.DemoStart.Add(2*time.Second)) || got.Resumed {
		t.Fatalf("execution %+v after %d readings of the clock", got, clock.calls)
	}
}

func TestAFailureRerunDoesNotMoveTheLaunch(t *testing.T) {
	cli := daggerfixture.Install(t, daggerfixture.Config{Fail: daggerfixture.TestB})
	clock := &stepClock{at: fixturekit.DemoStart}
	ctx, executed := TimeExecution(t.Context(), clock.now)
	_, err := (DaggerChecks{}).Check(ctx, t.TempDir(), Identity{}, []string{fixturekit.SmartPackageA, daggerfixture.TestB})
	must(t, err)
	if got := executed(); len(cli.Events(t)) < 6 || got == nil || clock.calls != 2 || !got.LaunchedAt.Equal(fixturekit.DemoStart.Add(time.Second)) {
		t.Fatalf("execution %+v after %d events", got, len(cli.Events(t)))
	}
}

func TestListingAndPreparingAreNotLaunches(t *testing.T) {
	installLoggingDagger(t, `[ "$1" = list ] && { printf 'dag+check://release/version\n'; exit 0; }
exit 1
`)
	ctx, executed := TimeExecution(t.Context(), time.Now)
	links, err := (DaggerChecks{}).ListTopLevel(ctx, t.TempDir(), Identity{})
	must(t, err)
	if len(links) != 1 {
		t.Fatalf("links %q", links)
	}
	if _, err := (DaggerChecks{}).List(ctx, t.TempDir(), Identity{}); err == nil {
		t.Fatal("a failed listing returned no error")
	}
	if _, err := (DaggerChecks{Engine: "cloud"}).Check(ctx, t.TempDir(), Identity{}, nil); err == nil {
		t.Fatal("an export that could not be prepared returned no error")
	}
	if got := executed(); got != nil {
		t.Fatalf("execution %+v without a launch", got)
	}
}

func TestACheckProcessThatCannotStartIsNotALaunch(t *testing.T) {
	git, err := exec.LookPath("git")
	must(t, err)
	bin := t.TempDir()
	must(t, os.Symlink(git, filepath.Join(bin, "git")))
	t.Setenv("PATH", bin)
	ctx, executed := TimeExecution(t.Context(), time.Now)
	if result, err := (DaggerChecks{}).Check(ctx, t.TempDir(), Identity{}, nil); err == nil || len(result.Command) == 0 {
		t.Fatalf("a missing dagger returned %+v, %v", result, err)
	}
	if got := executed(); got != nil {
		t.Fatalf("execution %+v without a launch", got)
	}
}

func TestReportLaunchWithoutATimedExecutionDoesNothing(t *testing.T) {
	t.Parallel()
	ReportLaunch(context.Background())
}
