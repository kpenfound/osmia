package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func inspectWorkspaceProcesses(directory string, recorded []Process) error {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return errors.New("process inventory unavailable; defer cleanup")
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		path := filepath.Join("/proc", entry.Name())
		cwd, err := os.Readlink(filepath.Join(path, "cwd"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.New("process working directory inspection unavailable; defer cleanup")
		}
		uses := workspaceReference(directory, cwd)
		fds, err := os.ReadDir(filepath.Join(path, "fd"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.New("process file inspection unavailable; defer cleanup")
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(path, "fd", fd.Name()))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return errors.New("process file ownership is uninspectable; defer cleanup")
			}
			uses = uses || workspaceReference(directory, target)
		}
		if !uses {
			_, parent, err := identify(pid)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return errors.New("process ancestry inspection unavailable; defer cleanup")
			}
			for _, p := range recorded {
				if p.Identity.PID == parent && Inspect(p) == Owned {
					uses = true
				}
			}
		}
		if !uses {
			continue
		}
		known := false
		for _, p := range recorded {
			if p.Identity.PID == pid && Inspect(p) == Owned {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("unverified process uses order workspace; inspect process %d before cleanup", pid)
		}
	}
	return nil
}

func workspaceReference(directory, target string) bool {
	target = strings.TrimSuffix(target, " (deleted)")
	if !filepath.IsAbs(target) {
		return false
	}
	rel, err := filepath.Rel(directory, target)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}
