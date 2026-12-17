package flow

import (
	"context"
	"fmt"
	"io"
	"io/fs"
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
	if err := mirror(w.Path, dir); err != nil {
		release()
		return "", nil, nil, err
	}
	return dir, func() error { return mirror(dir, w.Path) }, release, nil
}

// ReferencesDir is the directory of a turn's view that holds the projects its
// work reads and does not change. It is never part of the project's branch.
const ReferencesDir = ".osmia-references"

func metadata(name string) bool { return name == ".git" || name == ReferencesDir }

func mirror(from, to string) error {
	kept := map[string]bool{}
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil || rel == "." {
			return err
		}
		if metadata(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		kept[rel] = true
		target := filepath.Join(to, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			if existing, err := os.Lstat(target); err == nil && existing.IsDir() {
				return nil
			}
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Mkdir(target, 0700)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFile(path, target, info.Mode().Perm())
		}
		return nil
	})
	if err != nil {
		return err
	}
	var stale []string
	err = filepath.WalkDir(to, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(to, path)
		if err != nil || rel == "." {
			return err
		}
		if metadata(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !kept[rel] {
			stale = append(stale, path)
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, path := range stale {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(from, to string, mode fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
