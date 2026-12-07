// Package notes supplies ordinary editable local kitchen notes.
package notes

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ClosingInvitation is optional ordinary guidance, with no turn or cleanup requirement.
const ClosingInvitation = "Record useful startup or review lessons in the shared notes if warranted. Propose reusable guidance through an ordinary PR; leave merging to the owner."

// Initialize seeds a short index and general notes only when the notes directory is absent.
// Existing notes, including deletions and reorganizations, are retained without a remote.
func Initialize(home string) (string, error) {
	if !filepath.IsAbs(home) || home == "/" {
		return "", errors.New("choose the prepared absolute kitchen home")
	}
	for path := filepath.Clean(home); ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("prepare a direct kitchen home before initializing notes")
		}
		if path == filepath.Dir(path) {
			break
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", errors.New("cannot open kitchen notes home")
	}
	defer root.Close()
	if info, err := root.Lstat("notes"); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("notes destination is redirected or occupied; inspect it before initialization")
		}
		return filepath.Join(home, "notes"), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("cannot inspect kitchen notes")
	}
	if err := root.Mkdir("notes", 0700); err != nil {
		return "", errors.New("cannot create notes directory")
	}
	for name, content := range map[string]string{
		"index.md":   "# Kitchen notes\n\n[General notes](general.md)\n\nKeep this index short and link project notes when useful. Notes are fallible local knowledge; repository instructions retain authority. Edit, reorganize or delete these files directly.\n",
		"general.md": "# General notes\n\nRecord useful local lessons and the limits of what was observed.\n",
	} {
		f, err := root.OpenFile(filepath.Join("notes", name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return "", errors.New("cannot seed notes; inspect and edit the retained files directly")
		}
		_, writeErr := f.WriteString(content)
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			return "", errors.New("notes initialization interrupted; inspect and edit retained files directly")
		}
	}
	return filepath.Join(home, "notes"), nil
}

// ProjectPath suggests a neutral project file without creating or managing its contents.
func ProjectPath(home, project string) (string, error) {
	if project == "" || strings.TrimSpace(project) != project || strings.ContainsAny(project, "/\\\r\n") || project == "." || project == ".." {
		return "", errors.New("choose a plain project name for notes")
	}
	return filepath.Join(home, "notes", project+".md"), nil
}
