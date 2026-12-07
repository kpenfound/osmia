package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CloneInspection reports unpublished state after refreshing remote evidence.
type CloneInspection struct {
	Directory string `json:"directory"`
	Dirty     bool   `json:"dirty"`
	Unpushed  bool   `json:"unpushed"`
}

// Inspection identifies the exact local contents considered for discard permission.
type Inspection struct {
	Fingerprint string            `json:"fingerprint"`
	Unpublished bool              `json:"unpublished"`
	Clones      []CloneInspection `json:"clones"`
	Reason      string            `json:"reason,omitempty"`
}

func (m *Manager) validateRemoval(r Record) error {
	if !r.Ready || r.Order == "" || len(r.Clones) == 0 || filepath.Dir(r.Directory) != m.directories {
		return errors.New("workspace ownership or preparation is incomplete; inspect retained state")
	}
	for _, p := range []string{m.directories, r.Directory} {
		if err := localstate.Direct(p); err != nil {
			return err
		}
	}
	var stored Record
	f, err := localstate.Open(m.records, string(r.Order))
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Load(&stored); err != nil {
		return err
	}
	if stored.Directory != r.Directory || stored.Lead != r.Lead || len(stored.Clones) != len(r.Clones) {
		return errors.New("workspace ownership record differs")
	}
	for i, c := range r.Clones {
		if c != stored.Clones[i] || filepath.Dir(c.Directory) != r.Directory {
			return errors.New("clone ownership record differs")
		}
	}
	return nil
}

// InspectRemoval checks every recorded clone and all other workspace contents.
// Failed remote refresh, redirected repositories and unexpected clones defer removal.
func (m *Manager) InspectRemoval(ctx context.Context, r Record) (Inspection, error) {
	out := Inspection{Clones: []CloneInspection{}}
	if err := m.validateRemoval(r); err != nil {
		return out, err
	}
	hash := sha256.New()
	known := map[string]bool{}
	for _, c := range r.Clones {
		if err := m.inspect(ctx, c.Directory, c.Selection.Repository); err != nil {
			return out, err
		}
		known[c.Directory] = true

		if err := filepath.WalkDir(filepath.Join(c.Directory, ".git"), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return errors.New("repository metadata is redirected; inspect before cleanup")
			}
			return nil
		}); err != nil {
			return out, err
		}
		if _, err := m.git(ctx, c.Directory, "fetch", "--all", "--prune", "--no-tags"); err != nil {
			return out, errors.New("remote publication cannot be inspected; repair connectivity or repository access")
		}
		index, err := m.git(ctx, c.Directory, "ls-files", "-v", "-z")
		if err != nil {
			return out, err
		}
		for _, entry := range strings.Split(index, "\x00") {
			if entry != "" && (entry[0] == 'S' || entry[0] >= 'a' && entry[0] <= 'z') {
				return out, errors.New("repository index flags (assume-unchanged or skip-worktree) prevent reliable inspection; review tracked files and repair flags before cleanup")
			}
		}
		status, err := m.git(ctx, c.Directory, "status", "--porcelain=v1", "--untracked-files=all", "--ignored")
		if err != nil {
			return out, err
		}
		commits, err := m.git(ctx, c.Directory, "rev-list", "--all", "HEAD", "--not", "--remotes")
		if err != nil {
			return out, err
		}
		refs, err := m.git(ctx, c.Directory, "show-ref")
		if err != nil {
			return out, err
		}
		staged, err := m.git(ctx, c.Directory, "diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv")
		if err != nil {
			return out, err
		}
		fmt.Fprint(hash, c.Directory, status, commits, refs, staged)
		fact := CloneInspection{Directory: c.Directory, Dirty: status != "", Unpushed: commits != ""}
		out.Clones = append(out.Clones, fact)
		out.Unpublished = out.Unpublished || fact.Dirty || fact.Unpushed
	}
	err := filepath.WalkDir(r.Directory, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == r.Directory {
			return nil
		}
		if d.Name() == ".git" {
			if !known[filepath.Dir(path)] {
				return errors.New("unrecorded repository requires inspection")
			}
			if !d.IsDir() {
				return errors.New("repository metadata is redirected")
			}
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(r.Directory, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprint(hash, rel, info.Mode())
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprint(hash, target)
		} else if !d.IsDir() {
			if !info.Mode().IsRegular() {
				return errors.New("special workspace file requires inspection")
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(hash, f)
			closeErr := f.Close()
			if err := errors.Join(copyErr, closeErr); err != nil {
				return err
			}
		}
		inClone := false
		for root := range known {
			relative, err := filepath.Rel(root, path)
			if err == nil && (relative == "." || filepath.IsLocal(relative)) {
				inClone = true
			}
		}
		if !inClone {
			out.Unpublished = true
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	out.Fingerprint = hex.EncodeToString(hash.Sum(nil))
	return out, nil
}

// Remove deletes only the recorded order directory after an unchanged inspection.
// The caller must exclude launches and verify cessation of order processes.
func (m *Manager) Remove(ctx context.Context, r Record, inspection Inspection, allowUnpublished bool) error {
	current, err := m.InspectRemoval(ctx, r)
	if err != nil {
		return err
	}
	if current.Fingerprint != inspection.Fingerprint {
		return errors.New("workspace changed after inspection; inspect again")
	}
	if current.Unpublished && !allowUnpublished {
		return errors.New("owner permission is required before deleting unpublished work")
	}
	if !strings.HasPrefix(filepath.Base(r.Directory), "work-") {
		return errors.New("workspace directory identity is invalid")
	}
	return os.RemoveAll(r.Directory)
}
