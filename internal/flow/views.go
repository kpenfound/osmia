package flow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/workspace"
)

func (f *Factory) viewDir(turn store.Turn) string {
	return filepath.Join(f.Root, "views", turn.ID)
}

// ExportView makes a read-only view of a commit for a turn, with extra files
// written at its root. It returns the directory and a function that removes
// it.
func (f *Factory) ExportView(ctx context.Context, git *workspace.Git, turn store.Turn, commit string, extra map[string]string) (string, func(), error) {
	dir := f.viewDir(turn)
	release := func() { os.RemoveAll(dir) }
	release()
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return "", nil, err
	}
	if err := git.Export(ctx, commit, dir); err != nil {
		release()
		return "", nil, fmt.Errorf("export %s: %w", commit, err)
	}
	if err := writeFiles(dir, extra); err != nil {
		release()
		return "", nil, err
	}
	return dir, release, nil
}

// BaseView exports the project's upstream base for a read-only turn.
func (f *Factory) BaseView(ctx context.Context, turn store.Turn, project ProjectData) (string, func(), error) {
	git := f.Git(turn.Project, project)
	base, err := f.upstreamBase(ctx, git, project)
	if err != nil {
		return "", nil, err
	}
	return f.ExportView(ctx, git, turn, base, nil)
}

// projectsView makes a read-only view that holds every project's code at its
// upstream base commit, each in a directory named for the project. A project
// whose upstream cannot be fetched or exported is left out and returned with
// the reason, so that one unreachable repository does not hide the rest.
func (f *Factory) projectsView(ctx context.Context, turn store.Turn, ids map[string]string, projects map[string]ProjectData) (string, func(), map[string]string, error) {
	dir := f.viewDir(turn)
	release := func() { os.RemoveAll(dir) }
	release()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, nil, err
	}
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		unread = map[string]string{}
		slots  = make(chan struct{}, 4)
	)
	for name, data := range projects {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			git := f.Git(ids[name], data)
			base, err := f.upstreamBase(ctx, git, data)
			if err == nil {
				err = git.Export(ctx, base, filepath.Join(dir, name))
			}
			if err != nil {
				os.RemoveAll(filepath.Join(dir, name))
				mu.Lock()
				unread[name] = err.Error()
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		release()
		return "", nil, nil, err
	}
	return dir, release, unread, nil
}

// FilesView makes a view that holds only the given files.
func (f *Factory) FilesView(turn store.Turn, files map[string]string) (string, func(), error) {
	dir := f.viewDir(turn)
	release := func() { os.RemoveAll(dir) }
	release()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, err
	}
	if err := writeFiles(dir, files); err != nil {
		release()
		return "", nil, err
	}
	return dir, release, nil
}

func writeFiles(dir string, files map[string]string) error {
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			return err
		}
	}
	return nil
}

// WritableView copies a worktree's files, without its version control
// metadata, into a view a session may change. The returned capture makes the
// worktree's files those of the view.
func (f *Factory) WritableView(turn store.Turn, w workspace.Worktree) (dir string, capture func() error, release func(), err error) {
	dir = f.viewDir(turn)
	release = func() { os.RemoveAll(dir) }
	release()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, nil, err
	}
	if err := workspace.MirrorProject(w.Path, dir); err != nil {
		release()
		return "", nil, nil, err
	}
	return dir, func() error { return workspace.MirrorProject(dir, w.Path) }, release, nil
}

// WritableGitView gives a builder the worktree's files and a disposable
// repository at workspace.ViewBase. Capture copies only project files back.
func (f *Factory) WritableGitView(ctx context.Context, git *workspace.Git, turn store.Turn, w workspace.Worktree, base string) (string, func() error, func(), error) {
	dir, release, err := f.gitView(turn, func(dir string) error {
		if err := git.BuilderRepository(ctx, dir, w, base); err != nil {
			return err
		}
		return workspace.MirrorProject(w.Path, dir)
	})
	if err != nil {
		return "", nil, nil, err
	}
	return dir, func() error { return workspace.MirrorProject(dir, w.Path) }, release, nil
}

// ReviewGitView gives a reviewer a disposable checkout of workspace.ViewReviewed
// with workspace.ViewBase and, when provided, workspace.ViewPrevious.
func (f *Factory) ReviewGitView(ctx context.Context, git *workspace.Git, turn store.Turn, base, reviewed, previous string) (string, func(), error) {
	return f.gitView(turn, func(dir string) error {
		return git.ReviewRepository(ctx, dir, base, reviewed, previous)
	})
}

func (f *Factory) gitView(turn store.Turn, prepare func(string) error) (string, func(), error) {
	root := f.viewDir(turn)
	dir := filepath.Join(root, "repo")
	if err := os.RemoveAll(root); err != nil {
		return "", nil, err
	}
	release := func() { os.RemoveAll(root) }
	if err := prepare(dir); err != nil {
		release()
		return "", nil, err
	}
	refs := filepath.Join(dir, ReferencesDir)
	if err := os.Mkdir(refs, 0700); err != nil {
		release()
		return "", nil, fmt.Errorf("prepare reference directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(refs, ".gitignore"), []byte("*\n"), 0600); err != nil {
		release()
		return "", nil, err
	}
	return dir, release, nil
}

// ReferencesDir holds the reference projects outside the delivered files.
const ReferencesDir = workspace.ReferencesDir

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
