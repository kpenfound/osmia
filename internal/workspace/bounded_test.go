package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/vcs"
)

func pollUntil(ok func() bool) bool {
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

func TestGitWorktreeMutationGivesUpOnAContendedCloneLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, unlock, err := lockClone(context.Background(), f.provider.Repository)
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
