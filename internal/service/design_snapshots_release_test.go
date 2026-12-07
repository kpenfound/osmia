package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDesignSnapshotsReleaseDuringFetch(t *testing.T) {
	f := newSnapshotFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gate := t.TempDir()
	ready := filepath.Join(gate, "ready")
	resume := filepath.Join(gate, "resume")
	for _, path := range []string{ready, resume} {
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\n" + realGit + " \"$@\"\nstatus=$?\ncase \" $* \" in\n*' fetch '*)\n echo fetch >> '" + gate + "/calls'\n echo ready > '" + ready + "'\n read resume < '" + resume + "'\n;;\nesac\nexit $status\n"
	if err := os.WriteFile(filepath.Join(gate, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gate+string(os.PathListSeparator)+os.Getenv("PATH"))
	registry := designSnapshotRegistry{directory: t.TempDir()}
	owner, err := registry.acquire(snapshotScope())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := owner.Resolve(ctx, f.project); result <- err }()
	opened := make(chan error, 1)
	go func() {
		file, err := os.Open(ready)
		if err == nil {
			var buf [16]byte
			_, err = file.Read(buf[:])
			file.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("fetch did not reach capture boundary")
	}
	registry.release(snapshotScope())
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "released") {
			t.Fatalf("resolution after release: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("release did not cancel fetch")
	}
	if _, err := owner.Resolve(context.Background(), f.project); err == nil {
		t.Fatal("released handle resolved")
	}
	if _, err := registry.lookup(snapshotScope()); err == nil {
		t.Fatal("released turn found")
	}
	restarted := designSnapshotRegistry{directory: registry.directory}
	if _, err := restarted.restore(context.Background(), snapshotScope()); err == nil {
		t.Fatal("late fetch restored a retired turn")
	}
	if _, err := restarted.acquire(snapshotScope()); err == nil {
		t.Fatal("late fetch recreated a retired turn")
	}
	calls, err := os.ReadFile(filepath.Join(gate, "calls"))
	if err != nil || string(calls) != "fetch\n" {
		t.Fatalf("fetch calls %q: %v", calls, err)
	}
	refs := gitIn(t, f.home, f.project.Clone, "for-each-ref", "--format=%(refname)", "refs/osmia/fetch/")
	if refs != "" {
		t.Fatalf("temporary fetch refs retained: %s", refs)
	}
}
