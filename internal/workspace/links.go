package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// CheckViewLinks checks link targets relative to their containing directories.
// Links may dangle inside the view, but resolving a chain must not escape it.
func CheckViewLinks(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == ".git" && entry.IsDir() {
			return fs.SkipDir
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		path := filepath.FromSlash(name)
		link, err := root.Readlink(path)
		if err != nil {
			return err
		}
		if filepath.IsAbs(link) || !filepath.IsLocal(filepath.Join(filepath.Dir(path), link)) {
			return fmt.Errorf("symbolic link %q points outside the view", name)
		}
		if _, err := root.Stat(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("resolve symbolic link %q within the view: %w", name, err)
		}
		return nil
	})
}
