package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

const (
	// ViewBase names the recorded replay or comparison base in a session.
	ViewBase = "osmia-base"
	// ViewReviewed names the exact commit under review.
	ViewReviewed = "osmia-reviewed"
	// ViewPrevious names a previous candidate on the same base.
	ViewPrevious = "osmia-previous"
)

// BuilderRepository prepares a disposable repository indexed at the replay
// base. The caller supplies the worktree files, including unresolved edits.
func (g *Git) BuilderRepository(ctx context.Context, dir string, w Worktree, base string) error {
	head, err := g.worktreeHead(ctx, w)
	if err != nil {
		return err
	}
	if err := g.comparison(ctx, base, head); err != nil {
		return err
	}
	return g.viewRepository(ctx, dir, base, "", "")
}

// ReviewRepository checks the recorded comparisons and checks out the reviewed
// commit in a disposable repository. Previous is optional.
func (g *Git) ReviewRepository(ctx context.Context, dir, base, reviewed, previous string) error {
	if err := g.comparison(ctx, base, reviewed); err != nil {
		return err
	}
	if previous != "" {
		if err := g.comparison(ctx, base, previous); err != nil {
			return err
		}
		if err := g.comparison(ctx, previous, reviewed); err != nil {
			return err
		}
	}
	return g.viewRepository(ctx, dir, base, reviewed, previous)
}

func (g *Git) viewRepository(ctx context.Context, dir, base, reviewed, previous string) error {
	source, err := filepath.Abs(g.Repository)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
		return err
	}
	run := func(args ...string) error {
		_, err := g.runIn(ctx, dir, []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}, args...)
		return err
	}
	if err := run("init", "--quiet", "--template="); err != nil {
		return err
	}
	for key, value := range map[string]string{"user.name": "Osmia Session", "user.email": "session@localhost", "core.excludesFile": os.DevNull} {
		if err := run("config", "--local", key, value); err != nil {
			return err
		}
	}
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--depth=1", source, base + ":refs/tags/" + ViewBase}
	head := base
	if reviewed != "" {
		head = reviewed
		fetch = append(fetch, reviewed+":refs/tags/"+ViewReviewed)
	}
	if previous != "" {
		fetch = append(fetch, previous+":refs/tags/"+ViewPrevious)
	}
	if err := run(fetch...); err != nil {
		return fmt.Errorf("copy recorded commits into the session: %w", err)
	}
	if err := run("update-ref", "--no-deref", "HEAD", head); err != nil {
		return err
	}
	if err := run("read-tree", head); err != nil {
		return err
	}
	if reviewed != "" {
		if err := run("checkout-index", "--all"); err != nil {
			return err
		}
		return CheckViewLinks(dir)
	}
	return nil
}
