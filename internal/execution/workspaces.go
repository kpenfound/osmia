package execution

import (
	"context"
	"slices"
	"time"

	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/workspace"
)

func checkpointed(ctx context.Context, operation string, at time.Time, providers []workspace.Provider, step func(context.Context) (coreadapter.OperationResult, error)) (result coreadapter.OperationResult, err error) {
	err = workspace.LocalStep(ctx, operation, at, providers, func(local context.Context) error {
		var stepErr error
		result, stepErr = step(local)
		return stepErr
	})
	return result, err
}

// SelectFiles returns the top-level paths of a workspace that a view of it
// selects, and the paths within it that the view excludes because they are
// ignored and untracked.
func SelectFiles(ctx context.Context, g workspace.Provider, w workspace.Worktree) (paths, excluded []string, err error) {
	if excluded, err = g.Stray(ctx, w, w.Path); err != nil {
		return nil, nil, err
	}
	if paths, err = ViewPaths(w.Path); err != nil {
		return nil, nil, err
	}
	return slices.DeleteFunc(paths, func(name string) bool { return slices.Contains(excluded, name) }), excluded, nil
}

func captureFiles(ctx context.Context, g workspace.Provider, source, path string) error {
	return workspace.LocalStep(ctx, "capture/"+source, time.Now().UTC(), []workspace.Provider{g}, func(local context.Context) error {
		w := workspace.Worktree{Path: path}
		stray, err := g.Stray(local, w, source)
		if err != nil {
			return err
		}
		if err := Mirror(source, path, stray...); err != nil {
			return err
		}
		_, err = g.Record(local, w)
		return err
	})
}
