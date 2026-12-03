// Package isolation owns per-turn file views and execution policy for the service.
package isolation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/kpenfound/osmia/internal/coreadapter"
)

// Views must be rooted in service-owned storage outside the target repository.
// The source lease must exclude concurrent writers while a view is copied.
type Views struct{ Directory string }

// FileView exposes copied files, never a provider workspace or its VCS handle.
// File operations are serialized with release. OS isolation is the executor's job.
type FileView struct {
	mu        sync.Mutex
	root      *os.Root
	workspace coreadapter.Workspace
	closed    bool
}

func (v *FileView) Workspace() coreadapter.Workspace { return v.workspace }

// VCSMetadata reports whether a file name is version control metadata, which
// no view holds.
func VCSMetadata(name string) bool {
	switch strings.ToLower(name) {
	case ".git", ".jj", ".hg", ".svn":
		return true
	}
	return false
}

// EvidenceDirectory is the top-level directory of a view where the service
// places the retained files of verification runs. A view's files are captured
// back into a mason's workspace, and this directory never is.
const EvidenceDirectory = ".osmia-verify"

// ServiceEvidence reports whether a view path is the evidence directory or
// lies inside it.
func ServiceEvidence(name string) bool {
	name = strings.TrimPrefix(filepath.ToSlash(name), "./")
	return name == EvidenceDirectory || strings.HasPrefix(name, EvidenceDirectory+"/")
}

func validPath(name string) error {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") {
		return errors.New("file view requires a relative path without traversal")
	}
	for _, part := range strings.Split(name, "/") {
		if VCSMetadata(part) {
			return errors.New("VCS metadata is not exposed")
		}
	}
	return nil
}

// CheckPath refuses a path no view operation may name: an absolute path, one
// with a traversal segment, backslash, colon or NUL, and any that names version
// control metadata. A view on a client is held to the same rule as the
// service's own, before the client is asked to touch it.
func CheckPath(name string) error { return validPath(name) }

func checkPath(root *os.Root, name string, missing bool) error {
	if err := validPath(name); err != nil {
		return err
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		info, err := root.Lstat(strings.Join(parts[:i+1], "/"))
		if missing && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("symlinks and special files are not exposed")
		}
		if i < len(parts)-1 && !info.IsDir() {
			return errors.New("file view ancestor is not a directory")
		}
	}
	return nil
}

// Create copies explicitly selected files or directories into a new private view.
// Selecting a directory excludes VCS entries, symlinks and special files at every
// depth; explicitly selecting metadata, a symlink or an unsupported file type
// fails the entire acquisition, as does a file whose path a view cannot expose,
// with an error that names the path. The excluded paths, and everything below
// them, are left out whatever their names are, selected or not.
func (v Views) Create(ctx context.Context, source coreadapter.Workspace, paths []string, excluded ...string) (_ *FileView, err error) {
	if source.Access != coreadapter.ReadOnly && source.Access != coreadapter.ReadWrite {
		return nil, errors.New("invalid view access")
	}
	base, err := filepath.EvalSymlinks(v.Directory)
	if err != nil {
		return nil, err
	}
	base, err = filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	srcPath, err := filepath.EvalSymlinks(source.Directory)
	if err != nil {
		return nil, err
	}
	srcPath, err = filepath.Abs(srcPath)
	if err != nil {
		return nil, err
	}
	if within(srcPath, base) || within(base, srcPath) {
		return nil, errors.New("view storage and provider workspace must be disjoint")
	}
	src, err := os.OpenRoot(srcPath)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	dir, err := os.MkdirTemp(base, "turn-")
	if err != nil {
		return nil, err
	}
	dst, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	view := &FileView{root: dst, workspace: coreadapter.Workspace{ID: filepath.Base(dir), Directory: dir, Revision: source.Revision, Access: source.Access}}
	defer func() {
		if err != nil {
			err = errors.Join(err, view.Release(context.WithoutCancel(ctx)))
		}
	}()
	leaveOut := make(map[string]bool, len(excluded))
	for _, name := range excluded {
		leaveOut[name] = true
	}
	for _, selected := range paths {
		if slices.ContainsFunc(ancestry(selected), func(name string) bool { return leaveOut[name] }) {
			continue
		}
		if err = checkPath(src, selected, false); err != nil {
			return nil, &fs.PathError{Op: "view", Path: selected, Err: err}
		}
		err = fs.WalkDir(src.FS(), selected, func(name string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if VCSMetadata(entry.Name()) || leaveOut[name] {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if name != selected && !entry.IsDir() && !entry.Type().IsRegular() {
				return nil
			}
			if err := checkPath(src, name, false); err != nil {
				return &fs.PathError{Op: "view", Path: name, Err: err}
			}
			if entry.IsDir() {
				return dst.MkdirAll(name, 0700)
			}
			data, err := src.ReadFile(name)
			if err != nil {
				return err
			}
			if err := dst.MkdirAll(filepath.Dir(name), 0700); err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return dst.WriteFile(name, data, 0600|(info.Mode().Perm()&0100))
		})
		if err != nil {
			return nil, err
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return view, nil
}

// CreateFor creates a view as Create does and, when the turn's execution
// settings carry Dagger, gives it an empty Git repository at its root. Dagger
// finds a project's dagger.toml at the enclosing Git root, and a view lies
// outside any repository. The repository exists before CreateFor returns, so
// before any sandbox or marker built on the view. A view for settings without
// Dagger has no repository.
//
// The repository is the one place a view holds VCS metadata. It is empty: it
// has no commit, remote, hook or file from the project's clone or the host's
// Git configuration. The file tools never expose it and no capture copies it,
// because VCSMetadata names are skipped everywhere a view is read back.
func (v Views) CreateFor(ctx context.Context, source coreadapter.Workspace, paths []string, execution coreadapter.ExecutionSettings, excluded ...string) (*FileView, error) {
	view, err := v.Create(ctx, source, paths, excluded...)
	if err != nil {
		return nil, err
	}
	if execution.RunsDagger() {
		if err := InitRepository(ctx, view.workspace.Directory); err != nil {
			return nil, errors.Join(err, view.Release(context.WithoutCancel(ctx)))
		}
	}
	return view, nil
}

// InitRepository runs `git init --quiet --template=` in dir on the host, with
// an environment that carries no inherited Git variables and no host Git
// configuration, so the repository holds only what git itself writes for an
// empty one.
func InitRepository(ctx context.Context, dir string) error {
	home, err := os.MkdirTemp("", "osmia-view-git-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	initialise := exec.CommandContext(ctx, "git", "init", "--quiet", "--template=")
	initialise.Dir = dir
	initialise.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"}
	if out, err := initialise.CombinedOutput(); err != nil {
		return fmt.Errorf("initialise view repository: %w: %s", err, out)
	}
	return nil
}

func ancestry(name string) []string {
	names := []string{name}
	for i := len(name) - 1; i > 0; i-- {
		if name[i] == '/' {
			names = append(names, name[:i])
		}
	}
	return names
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

// Read returns a file's contents. For a directory, including the view's root
// ".", it returns the entry names in order, one per line, with a trailing slash
// on each directory. A directory path may end in a slash.
func (v *FileView) Read(name string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, os.ErrClosed
	}
	name = strings.TrimSuffix(name, "/")
	if name != "." {
		if err := checkPath(v.root, name, false); err != nil {
			return nil, err
		}
	}
	info, err := v.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return v.root.ReadFile(name)
	}
	entries, err := fs.ReadDir(v.root.FS(), name)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		switch {
		case VCSMetadata(entry.Name()):
		case entry.IsDir():
			names = append(names, entry.Name()+"/")
		case entry.Type().IsRegular():
			names = append(names, entry.Name())
		}
	}
	return []byte(strings.Join(names, "\n")), nil
}

func (v *FileView) Write(name string, data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return os.ErrClosed
	}
	if v.workspace.Access != coreadapter.ReadWrite {
		return errors.New("role cannot write files")
	}
	if err := checkPath(v.root, name, true); err != nil {
		return err
	}
	if err := v.root.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	return v.root.WriteFile(name, data, 0600)
}

// Release closes the view and removes its directory. A close failure never
// leaves the copied files behind; the directory is removed regardless.
func (v *FileView) Release(context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	var closeErr error
	if !v.closed {
		v.closed = true
		if err := v.root.Close(); err != nil {
			closeErr = fmt.Errorf("close file view: %w", err)
		}
	}
	return errors.Join(closeErr, os.RemoveAll(v.workspace.Directory))
}
