package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Stray returns the paths in the directory dir that a snapshot of the worktree
// would leave out if dir held its files: those the repository's ignore rules
// match and the worktree's index does not track. dir is the worktree itself or
// a directory holding its files, such as a turn's view, and its own ignore
// files and the clone's exclude file apply. The owner's own excludes file does
// not. Paths are slash-separated and relative to dir, and each stands for
// everything below it. A directory whose only files are ignored and untracked
// is one of them. Version control metadata is not looked at, and nothing is
// changed.
func (g *Git) Stray(ctx context.Context, w Worktree, dir string) ([]string, error) {
	if w.Path == "" {
		return nil, errors.New("no workspace to compare")
	}
	out, err := g.runInRaw(ctx, w.Path, []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(w.Path)}, "ls-files", "--cached", "--full-name", "-z")
	if err != nil {
		return nil, strayError(w.Path, err)
	}
	return g.stray(ctx, dir, splitNull(out))
}

// Stray returns the paths in dir that Git's Stray returns, where the files the
// workspace tracks are those of its working-copy commit. Nothing is
// snapshotted.
func (j *Jujutsu) Stray(ctx context.Context, w Worktree, dir string) ([]string, error) {
	if w.Path == "" {
		return nil, errors.New("no workspace to compare")
	}
	out, _, err := j.runOutput(ctx, w.Path, nil, "--ignore-working-copy", "file", "list", "--revision", "@", "--template", `path ++ "\0"`)
	if err != nil {
		return nil, strayError(w.Path, err)
	}
	return j.git().stray(ctx, dir, splitNull(out))
}

func strayError(dir string, err error) error {
	return fmt.Errorf("determine which files of %s are ignored and untracked: %w", dir, err)
}

func (g *Git) stray(ctx context.Context, dir string, tracked []string) (_ []string, err error) {
	defer func() {
		if err != nil {
			err = strayError(dir, err)
		}
	}()
	files, parents := map[string]bool{}, map[string]bool{}
	for _, name := range tracked {
		files[name] = true
		for parent := path.Dir(name); parent != "." && !parents[parent]; parent = path.Dir(parent) {
			parents[parent] = true
		}
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	type entry struct {
		name string
		dir  bool
	}
	var stray, visited []string
	var common string
	holds, holdsStray := map[string]bool{}, map[string]bool{}
	for level := []string{"."}; len(level) != 0; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		visited = append(visited, level...)
		var next []string
		var untracked []entry
		for _, parent := range level {
			entries, err := readDirectory(root, parent)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				if strings.EqualFold(e.Name(), ".git") || strings.EqualFold(e.Name(), ".jj") {
					continue
				}
				name := path.Join(parent, e.Name())
				if e.Name() == ".gitignore" && e.Type().IsRegular() {
					if err := readable(root, name); err != nil {
						return nil, err
					}
				}
				switch {
				case e.IsDir() && (files[name] || parents[name]):
					next = append(next, name)
				case !e.IsDir() && files[name]:
					holds[parent] = true
				default:
					untracked = append(untracked, entry{name, e.IsDir()})
				}
			}
		}
		names := make([]string, len(untracked))
		for i, e := range untracked {
			names[i] = e.name
		}
		if common == "" && len(names) != 0 {
			if common, err = g.commonDirectory(ctx); err != nil {
				return nil, err
			}
		}
		ignored, err := g.ignored(ctx, common, dir, names)
		if err != nil {
			return nil, err
		}
		for _, e := range untracked {
			switch {
			case ignored[e.name]:
				stray = append(stray, e.name)
				holdsStray[path.Dir(e.name)] = true
			case e.dir:
				next = append(next, e.name)
			default:
				holds[path.Dir(e.name)] = true
			}
		}
		level = next
	}
	for i := len(visited) - 1; i > 0; i-- {
		name, parent := visited[i], path.Dir(visited[i])
		switch {
		case holds[name] || files[name]:
			holds[parent] = true
		case holdsStray[name]:
			stray = append(stray, name)
			holdsStray[parent] = true
		}
	}
	return stray, nil
}

func (g *Git) commonDirectory(ctx context.Context) (string, error) {
	common, err := g.run(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	exclude, err := os.Open(filepath.Join(common, "info", "exclude"))
	if errors.Is(err, fs.ErrNotExist) {
		return common, nil
	}
	if err != nil {
		return "", err
	}
	return common, exclude.Close()
}

func (g *Git) ignored(ctx context.Context, common, dir string, names []string) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	env := []string{"GIT_DIR=" + common, "GIT_WORK_TREE=" + dir, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.excludesFile", "GIT_CONFIG_VALUE_0=" + os.DevNull}
	var input strings.Builder
	for _, name := range names {
		input.WriteString("./" + name + "\x00")
	}
	out, err := g.runInput(ctx, dir, env, strings.NewReader(input.String()), "check-ignore", "--no-index", "-z", "--stdin")
	if err != nil && !exitCode(err, 1) {
		return nil, err
	}
	matched := map[string]bool{}
	for _, name := range splitNull(out) {
		matched[strings.TrimPrefix(name, "./")] = true
	}
	return matched, nil
}

func readDirectory(root *os.Root, name string) ([]fs.DirEntry, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	entries, err := dir.ReadDir(-1)
	return entries, errors.Join(err, dir.Close())
}

func readable(root *os.Root, name string) error {
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	return file.Close()
}
