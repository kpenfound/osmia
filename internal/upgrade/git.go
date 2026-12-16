package upgrade

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/workspace"
)

type repository struct {
	ctx        context.Context
	dir        string
	alternates string
}

func (r repository) git(args ...string) (string, error) { return r.run("", args...) }

func (r repository) run(input string, args ...string) (string, error) {
	return r.runEnv(input, nil, args...)
}

func (r repository) runEnv(input string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(r.ctx, "git", append([]string{"--no-optional-locks", "--no-replace-objects", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = []string{"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(r.dir)}
	for _, name := range []string{"PATH", "HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if r.alternates != "" {
		cmd.Env = append(cmd.Env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+r.alternates)
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSuffix(string(out), "\n"), err
}

func (r repository) config(key string) (string, bool, error) {
	value, err := r.git("config", "--get", key)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false, nil
	}
	return value, err == nil, err
}

func (r repository) signingSetting(key string) (string, bool, error) {
	value, set, err := r.config(key)
	if err != nil || set {
		return value, set, err
	}
	role, field, _ := strings.Cut(key, ".")
	if role == "author" || role == "committer" {
		return r.config("user." + field)
	}
	return "", false, nil
}

func (r repository) refs(prefix string) (map[string]string, error) {
	out, err := r.git("for-each-ref", "--format=%(refname) %(objectname)", prefix)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if ref, oid, ok := strings.Cut(line, " "); ok {
			refs[ref] = oid
		}
	}
	return refs, nil
}

type manifest struct {
	Refs     map[string]string
	Files    map[string]string
	Trees    map[string]link
	Settings map[string]string
	Objects  map[string]string
}

func (rec *record) prepare(ctx context.Context, target string, g *workspace.Git, n needs, p flow.ProjectData) (*manifest, error) {
	if rec.Checkout == "" {
		return nil, errors.New("missing checkout path")
	}
	src, dst := repository{ctx: ctx, dir: rec.Checkout}, repository{ctx: ctx, dir: g.Repository}
	common, err := src.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, fmt.Errorf("read checkout Git directory: %w", err)
	}
	var objects []string
	for _, dir := range append(copies(target, rec.Retained...), target, common) {
		path := filepath.Join(dir, "objects")
		if _, err := os.Stat(path); err == nil {
			objects = append(objects, strconv.Quote(path))
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	src.alternates = strings.Join(objects, string(os.PathListSeparator))
	m := &manifest{
		Refs: map[string]string{}, Files: map[string]string{}, Trees: map[string]link{},
		Settings: map[string]string{}, Objects: map[string]string{},
	}
	if err := m.identity(src, dst); err != nil {
		return nil, err
	}
	if err := m.tracking(src, p); err != nil {
		return nil, err
	}
	if err := m.signing(ctx, common, dst.dir); err != nil {
		return nil, err
	}
	if err := n.linkedWorktrees(common, g.Directory); err != nil {
		return nil, err
	}
	for name, t := range n.trees {
		t.started = t.started || rec.Interrupted[name] || slices.ContainsFunc(t.commits, func(id string) bool { return id != "" })
		if move := t.move; move != nil {
			_, running := rec.RunningOperations[move.Operation]
			move.Untouched = move.Untouched && !running
		}
		if rec.Prepared != nil {
			t.prior = rec.Prepared.Trees[name]
		}
		if err := m.worktree(src, target, g, name, t); err != nil {
			if move := t.move; move != nil {
				err = fmt.Errorf("interrupted move for operation %s from %s to %s: %w", move.Operation, cmp.Or(move.From, "unknown"), cmp.Or(move.To, "unknown"), err)
			}
			return nil, &workError{t.owner, fmt.Errorf("workspace %s: %w", name, err)}
		}
	}
	if rec.Prepared != nil {
		if err := rec.Prepared.checkRecords(m, n); err != nil {
			return nil, err
		}
	}
	for oid, ws := range n.commits {
		if err := m.object(oid, "commit"); err != nil {
			return nil, &workError{ws, err}
		}
		m.Refs["refs/osmia/keep/"+oid] = oid
	}
	for _, oid := range m.Refs {
		if err := m.object(oid, "commit"); err != nil {
			return nil, err
		}
	}
	if err := m.checkObjects(src, n.commits); err != nil {
		return nil, err
	}
	if len(m.Objects) > 0 {
		input := strings.Join(slices.Sorted(maps.Keys(m.Objects)), "\n") + "\n"
		if _, err := src.run(input, "pack-objects", "--revs", "--quiet", filepath.Join(dst.dir, "objects", "pack", "pack")); err != nil {
			return nil, fmt.Errorf("copy required Git objects: %w", err)
		}
	}
	var updates strings.Builder
	for ref, oid := range m.Refs {
		if strings.ContainsAny(ref, " \t\r\n") {
			return nil, fmt.Errorf("invalid ref %q", ref)
		}
		fmt.Fprintf(&updates, "create %s %s\n", ref, oid)
	}
	if _, err := dst.run(updates.String(), "update-ref", "--stdin"); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *manifest) checkRecords(restored *manifest, work needs) error {
	for path, digest := range m.Files {
		if restored.Files[path] == digest {
			continue
		}
		if rel, ok := strings.CutPrefix(path, "worktrees/"); ok {
			name, file, _ := strings.Cut(rel, "/")
			if t, live := work.trees[name]; live && !strings.HasPrefix(file, "sharedindex.") && (restored.Files[path] == "" || slices.Contains(records, file)) {
				return &workError{t.owner, fmt.Errorf("workspace %s: missing or conflicting %s", name, file)}
			}
			continue
		}
		return fmt.Errorf("restore the original signing record at %s", path)
	}
	return nil
}

func (m *manifest) identity(src, dst repository) error {
	format, _, err := src.config("gpg.format")
	if err != nil {
		return err
	}
	keys := []string{
		"user.name", "user.email", "author.name", "author.email", "committer.name", "committer.email",
		"user.signingkey", "gpg.format",
	}
	switch strings.ToLower(format) {
	case "", "openpgp":
		keys = append(keys, "gpg.program", "gpg.openpgp.program")
	case "ssh", "x509":
		keys = append(keys, "gpg."+strings.ToLower(format)+".program")
	}
	for _, key := range keys {
		value, set, err := src.signingSetting(key)
		if err != nil {
			return err
		}
		if !set {
			continue
		}
		m.Settings[key] = value
		existing, found, err := dst.signingSetting(key)
		if err != nil {
			return err
		}
		if found && value == existing {
			continue
		}
		if _, err := dst.git("config", "--local", key, value); err != nil {
			return err
		}
	}
	return nil
}

func (m *manifest) tracking(src repository, p flow.ProjectData) error {
	remotes, err := src.git("remote")
	if err != nil {
		return err
	}
	remote := "upstream"
	for _, name := range strings.Fields(remotes) {
		url, _, err := src.config("remote." + name + ".url")
		if err != nil {
			return err
		}
		url = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git"))
		repo := strings.ToLower(p.Upstream)
		if strings.HasSuffix(url, "/"+repo) || strings.HasSuffix(url, ":"+repo) {
			remote = name
			break
		}
	}
	ref := "refs/remotes/" + remote + "/" + p.BaseBranch
	oid, err := src.git("rev-parse", "--verify", "--quiet", ref)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return err
	}
	m.Refs["refs/remotes/upstream/"+p.BaseBranch] = oid
	return nil
}

func (m *manifest) object(id, kind string) error {
	if len(id) != 40 || strings.Trim(id, "0123456789abcdef") != "" {
		return fmt.Errorf("invalid %s object ID %q", kind, id)
	}
	if prior := m.Objects[id]; prior != "" && prior != kind {
		return fmt.Errorf("%s is recorded as both %s and %s", id, prior, kind)
	}
	m.Objects[id] = kind
	return nil
}

func (m *manifest) checkObjects(r repository, owners map[string]string) error {
	ids := slices.Sorted(maps.Keys(m.Objects))
	if len(ids) == 0 {
		return nil
	}
	out, err := r.run(strings.Join(ids, "\n")+"\n", "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return err
	}
	types := strings.Split(out, "\n")
	for i, id := range ids {
		if i >= len(types) || types[i] != m.Objects[id] {
			err := fmt.Errorf("missing required %s %s", m.Objects[id], id)
			if ws := owners[id]; ws != "" {
				return &workError{ws, err}
			}
			return err
		}
	}
	return nil
}

func (m *manifest) verify(ctx context.Context, dir string) error {
	dst := repository{ctx: ctx, dir: dir}
	if err := m.checkObjects(dst, nil); err != nil {
		return err
	}
	refs, err := dst.refs("refs/")
	if err != nil {
		return err
	}
	for ref, want := range m.Refs {
		if got := refs[ref]; got != want {
			return fmt.Errorf("expected %s at %s, found %q", ref, want, got)
		}
	}
	for ref := range refs {
		if _, ok := m.Refs[ref]; !ok {
			return fmt.Errorf("unexpected ref %s in the managed repository", ref)
		}
	}
	for key, want := range m.Settings {
		got, set, err := dst.signingSetting(key)
		if err != nil || !set || got != want {
			return fmt.Errorf("could not verify signing setting %s", key)
		}
	}
	for name, digest := range m.Files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if hash(data) != digest {
			if strings.HasPrefix(name, "worktrees/") && filepath.Base(name) == "index" {
				return errIndexChanged
			}
			return fmt.Errorf("copied Git metadata differs at %s", name)
		}
	}
	if _, err := dst.git("fsck", "--full", "--no-reflogs", "--no-dangling"); err != nil {
		return fmt.Errorf("verify Git object connectivity: %w", err)
	}
	return nil
}
