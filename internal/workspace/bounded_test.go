package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/vcs"
)

func hangingJJ(t *testing.T) (jj, ctl string) {
	t.Helper()
	real, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	ctl = t.TempDir()
	jj = filepath.Join(t.TempDir(), "jj")
	script := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
  if [ -e '%[1]s'/hang-"$a" ]; then
    echo $$ > '%[1]s'/pid-"$a"
    while [ ! -e '%[1]s'/release-"$a" ]; do sleep 0.05; done
    exit 1
  fi
done
exec '%[2]s' "$@"
`, ctl, real)
	if err := os.WriteFile(jj, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return jj, ctl
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func pollPID(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid, err == nil
}

func pollUntil(ok func() bool) bool {
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

func waitPID(t *testing.T, path string) int {
	t.Helper()
	var pid int
	if !pollUntil(func() bool { var ok bool; pid, ok = pollPID(path); return ok }) {
		t.Fatalf("no process reported itself at %s", path)
	}
	return pid
}

func cancelOncePIDReported(path string, cancel context.CancelFunc) {
	go func() {
		pollUntil(func() bool { _, ok := pollPID(path); return ok })
		cancel()
	}()
}

func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	if !pollUntil(ok) {
		t.Fatalf("timed out waiting until %s", what)
	}
}

func setDuration(t *testing.T, p *time.Duration, v time.Duration) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func TestGitWorktreeMutationGivesUpOnAContendedCloneLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, unlock, err := lockClone(context.Background(), f.clone)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	base := git(t, "-C", f.clone, "rev-parse", "HEAD")
	if _, err := f.provider.Acquire(ctx, vcs.Request{Name: "a", Branch: "a", Ref: base}); !IsContention(err) {
		t.Fatalf("Acquire returned %v", err)
	}
	if err := f.provider.Prune(ctx); !IsContention(err) {
		t.Fatalf("Prune returned %v", err)
	}
	if _, found, err := f.provider.Workspace(context.Background(), "a"); err != nil || found {
		t.Fatalf("the contended Acquire left a workspace: %t %v", found, err)
	}
}
