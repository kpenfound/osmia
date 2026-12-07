// Package workspace prepares independent local repositories for a continuing chef.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

// Clone retains the selected repository and its actual initial commit.
type Clone struct {
	Selection      state.ProjectSelection
	Directory      string
	StartingCommit string
	Branch         string
	Ready          bool
}

// Record keeps one neutral directory and lead name across preparation retries.
type Record struct {
	Order     state.OrderID
	Directory string
	Lead      string
	Clones    []Clone
	Ready     bool
}

// Manager keeps bookkeeping separate from the directories supplied to chefs.
type Manager struct {
	records     string
	directories string
	environment *home.Environment
}

// Open selects persistent local storage and the prepared ordinary tool environment.
func Open(records, directories string, environment *home.Environment) (*Manager, error) {
	if environment == nil {
		return nil, errors.New("prepare the kitchen home before repositories")
	}
	for _, p := range []string{records, directories} {
		if err := localstate.Direct(p); err != nil {
			return nil, err
		}
	}
	for _, pair := range [][2]string{{directories, records}, {directories, environment.Home}, {environment.Home, directories}, {environment.Home, records}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil || rel == "." || filepath.IsLocal(rel) {
			return nil, errors.New("workspace, bookkeeping and shared home must be separate")
		}
	}
	return &Manager{records: records, directories: filepath.Clean(directories), environment: environment}, nil
}

// Prepare preserves existing clones and never resets work in a prepared repository.
// Interrupted clones are inspected in place; an uninspectable partial clone holds preparation.
func (m *Manager) Prepare(ctx context.Context, order state.OrderID, projects []state.ProjectSelection) (Record, error) {
	if order == "" || len(projects) == 0 {
		return Record{}, errors.New("workspace requires an order and resolved repository selections")
	}
	seen := map[string]bool{}
	for _, p := range projects {
		if p.Project == "" || p.Repository == "" || strings.HasPrefix(p.Repository, "-") || seen[string(p.Project)] {
			return Record{}, errors.New("workspace requires unique projects and repository locations")
		}
		seen[string(p.Project)] = true
	}
	file, err := localstate.Open(m.records, string(order))
	if err != nil {
		return Record{}, err
	}
	defer file.Close()
	var r Record
	if err := file.Load(&r); err != nil {
		return r, err
	}
	if r.Order == "" {
		name, err := localstate.Name()
		if err != nil {
			return r, err
		}
		r = Record{Order: order, Lead: "session-" + name, Directory: filepath.Join(m.directories, "work-"+name)}
		for i, p := range projects {
			r.Clones = append(r.Clones, Clone{Selection: p, Directory: filepath.Join(r.Directory, fmt.Sprintf("project-%d", i+1)), Branch: "work-" + name})
		}
		if err := file.Save(r); err != nil {
			return r, err
		}
	} else {
		selections := make([]state.ProjectSelection, 0, len(r.Clones))
		for _, c := range r.Clones {
			selections = append(selections, c.Selection)
		}
		if r.Order != order || !reflect.DeepEqual(selections, projects) {
			return r, errors.New("workspace selection conflicts with its pinned repositories")
		}
	}
	if err := localstate.Direct(r.Directory); err != nil {
		return r, err
	}
	if r.Ready {
		for _, c := range r.Clones {
			if err := m.inspect(ctx, c.Directory, c.Selection.Repository); err != nil {
				return r, err
			}
		}
		return r, nil
	}
	if err := os.MkdirAll(r.Directory, 0700); err != nil {
		return r, err
	}
	for i := range r.Clones {
		c := &r.Clones[i]
		if c.Ready {
			if err := m.inspect(ctx, c.Directory, c.Selection.Repository); err != nil {
				return r, err
			}
			continue
		}
		partial := c.Directory + ".partial"
		if err := localstate.Direct(partial); err != nil {
			return r, err
		}
		if _, err := os.Stat(c.Directory); err == nil {
			if c.StartingCommit == "" {
				return r, errors.New("repository appeared without a recorded starting commit; inspect local state")
			}
			if err := m.inspect(ctx, c.Directory, c.Selection.Repository); err != nil {
				return r, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return r, err
		} else {
			if _, err := os.Stat(partial); errors.Is(err, os.ErrNotExist) {
				if _, err := m.git(ctx, r.Directory, "clone", "--no-local", "--", cloneSource(c.Selection.Repository), partial); err != nil {
					return r, errors.New("repository clone incomplete; inspect retained partial directory before retrying")
				}
			} else if err != nil {
				return r, err
			}
			if err := m.inspect(ctx, partial, c.Selection.Repository); err != nil {
				return r, err
			}
			commit, err := m.git(ctx, partial, "rev-parse", "--verify", "HEAD")
			if err != nil {
				return r, errors.New("starting commit unavailable; inspect repository before retrying")
			}
			if c.StartingCommit != "" && c.StartingCommit != commit {
				return r, errors.New("partial repository differs from its recorded starting commit")
			}
			c.StartingCommit = commit
			if err := file.Save(r); err != nil {
				return r, err
			}
			branch, err := m.git(ctx, partial, "branch", "--show-current")
			if err != nil {
				return r, err
			}
			if branch != c.Branch {
				if _, err := m.git(ctx, partial, "checkout", "-b", c.Branch); err != nil {
					return r, errors.New("cannot establish neutral work branch; inspect retained repository")
				}
			}
			if err := os.Rename(partial, c.Directory); err != nil {
				return r, err
			}
			dir, err := os.Open(r.Directory)
			if err != nil {
				return r, err
			}
			syncErr := dir.Sync()
			dir.Close()
			if syncErr != nil {
				return r, syncErr
			}
		}
		c.Ready = true
		if err := file.Save(r); err != nil {
			return r, err
		}
	}
	r.Ready = true
	return r, file.Save(r)
}

func (m *Manager) git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := m.environment.Command(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (m *Manager) inspect(ctx context.Context, dir, repository string) error {
	if err := localstate.Direct(dir); err != nil {
		return err
	}
	if err := localstate.Direct(filepath.Join(dir, ".git")); err != nil {
		return err
	}
	root, err := m.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || root != dir {
		return errors.New("local clone is unavailable or uninspectable; retain workspace for repair")
	}
	origin, err := m.git(ctx, dir, "config", "--get", "remote.origin.url")
	if err != nil || origin != cloneSource(repository) {
		return errors.New("local clone repository identity differs; inspect before reuse")
	}
	return nil
}

func cloneSource(repository string) string {
	if !filepath.IsAbs(repository) && !strings.Contains(repository, ":") {
		return "https://github.com/" + repository + ".git"
	}
	return repository
}
