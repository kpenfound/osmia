package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kpenfound/agentcore/vcs"
	coregit "github.com/kpenfound/agentcore/vcs/git"
	"github.com/kpenfound/osmia/internal/workspace"
)

func hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func (m *manifest) write(dir, name string, data []byte) error {
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	m.Files[name] = hash(data)
	return nil
}

func (m *manifest) signing(ctx context.Context, common, dst string) error {
	refs, err := (repository{ctx: ctx, dir: common}).refs(coregit.RefPrefix)
	if err != nil {
		return err
	}
	maps.Copy(m.Refs, refs)
	entries, err := os.ReadDir(filepath.Join(common, coregit.StateDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return fmt.Errorf("unexpected signing record %s", e.Name())
		}
		name := filepath.Join(coregit.StateDir, e.Name())
		data, err := os.ReadFile(filepath.Join(common, name))
		if err != nil {
			return err
		}
		if err := m.write(dst, name, data); err != nil {
			return err
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		var signing struct {
			Request vcs.SignRequest
			Commits []string
		}
		if err := json.Unmarshal(data, &signing); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if signing.Request.ID+".json" != e.Name() || len(signing.Request.Commits) == 0 || len(signing.Commits) > len(signing.Request.Commits) {
			return fmt.Errorf("invalid signing record %s", name)
		}
		for i, id := range signing.Commits {
			ref := fmt.Sprintf("%s%s/%d", coregit.RefPrefix, signing.Request.ID, i)
			if m.Refs[ref] != id {
				return fmt.Errorf("missing signing ref %s at %s", ref, id)
			}
		}
		for _, spec := range signing.Request.Commits {
			if err := m.object(spec.Tree, "tree"); err != nil {
				return err
			}
			for _, id := range spec.Parents {
				if err := m.object(id, "commit"); err != nil {
					return err
				}
			}
		}
	}
	for ref := range refs {
		signing := strings.TrimPrefix(ref, coregit.RefPrefix)
		id, _, ok := strings.Cut(signing, "/")
		if !ok || m.Files[filepath.Join(coregit.StateDir, id+".json")] == "" {
			return fmt.Errorf("missing signing record for %s", ref)
		}
	}
	return nil
}

type link struct {
	Outgoing  *source
	Head      string
	Original  string
	Pick      string
	Conflicts []string
}

var errUnverifiedBranch = errors.New("cannot verify ownership of branch")

func (m *manifest) worktree(src repository, target string, g *workspace.Git, name string, t tree) error {
	path := filepath.Join(g.Directory, name)
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return fmt.Errorf("invalid workspace name %q", name)
	}
	info, err := os.Lstat(path)
	absent := errors.Is(err, os.ErrNotExist) && !t.required && t.prior.Head == ""
	if err != nil && !absent {
		return err
	}
	if absent && (t.branch == "" || !t.started) {
		return nil
	}
	if t.branch == "" {
		return errors.New("no recorded branch for this workspace")
	}
	wt := src
	linkPath := filepath.Join(path, ".git")
	var original string
	var outgoing *source
	if !absent {
		if !info.IsDir() {
			return fmt.Errorf("expected directory %s", path)
		}
		data, err := os.ReadFile(linkPath)
		if err != nil {
			return err
		}
		original = string(data)
		wt.dir = path
		admin, err := wt.git("rev-parse", "--absolute-git-dir")
		if err != nil {
			return err
		}
		outgoing, err = readSource(admin)
		if err != nil {
			return err
		}
		if t.prior.Head != "" && original == managedLink(target, name) {
			outgoing.Admin = filepath.Join(g.Repository+".previous", "worktrees", name)
			original = t.prior.Original
			if !samePath(admin, filepath.Join(target, "worktrees", name)) {
				return errors.New("workspace is not linked to the prepared repository")
			}
		} else if t.admin == "" || !samePath(admin, t.admin) {
			return errors.New("missing checkout worktree administration directory or backlink")
		}
		wt.dir = admin
		if t.recoverFrom != nil {
			if outgoing.Index != t.prior.Outgoing.Index {
				return errors.New("managed index changed while recovering the outgoing index")
			}
			wt.dir = t.recoverFrom.Admin
		}
	}
	ref := "refs/heads/" + t.branch
	oid, err := wt.git("rev-parse", "--verify", "--quiet", ref)
	var exit *exec.ExitError
	if absent && errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("missing branch %s: %w", ref, err)
	}
	if absent && !t.recordedTip(oid) {
		return fmt.Errorf("%w %s", errUnverifiedBranch, t.branch)
	}
	m.Refs[ref] = oid
	if absent {
		return nil
	}
	head, err := wt.git("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if t.prior.Head != "" && t.prior.Head != head {
		return fmt.Errorf("HEAD moved to %s, restore HEAD at %s", head, t.prior.Head)
	}
	if err := m.object(head, "commit"); err != nil {
		return err
	}
	m.Trees[name] = link{Head: head, Original: original, Outgoing: outgoing}
	prefix := filepath.Join("worktrees", name)
	if err := m.write(g.Repository, filepath.Join(prefix, "gitdir"), []byte(linkPath+"\n")); err != nil {
		return err
	}
	if err := m.write(g.Repository, filepath.Join(prefix, "commondir"), []byte("../..\n")); err != nil {
		return err
	}
	if err := m.copyState(wt, path, head, g.Repository, prefix, t); err != nil {
		return err
	}
	input := outgoing
	if t.recoverFrom != nil {
		input = t.recoverFrom
	}
	if input.Index != m.Files[filepath.Join(prefix, "index")] {
		return errIndexChanged
	}
	blobs := &manifest{Objects: map[string]string{}}
	for _, file := range []string{"index", workspace.MoveIndex} {
		if m.Files[filepath.Join(prefix, file)] == "" {
			continue
		}
		if err := blobs.indexObjects(wt, file); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	if err := blobs.checkObjects(wt, nil); err != nil {
		return err
	}
	for id := range blobs.Objects {
		if err := m.object(id, "blob"); err != nil {
			return err
		}
	}
	return nil
}

func (m *manifest) indexObjects(wt repository, file string) error {
	index, err := wt.runEnv("", []string{"GIT_INDEX_FILE=" + filepath.Join(wt.dir, file)}, "ls-files", "--stage", "--resolve-undo", "-z")
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(index, "\x00") {
		if entry == "" {
			continue
		}
		header, _, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return fmt.Errorf("invalid index entry %q", header)
		}
		if fields[0] == "160000" {
			continue
		}
		if err := m.object(fields[1], "blob"); err != nil {
			return err
		}
	}
	return nil
}

func samePath(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

type replayState struct {
	detached bool
	pick     string
	osmia    workspace.ReplayRecord
	core     struct {
		Request                      vcs.ReplayRequest
		Commits, Replayed, Conflicts []string
		Tip, Restore                 string
	}
}

func (r *replayState) verify(wt repository, head, branchTip string, t tree) error {
	unmerged, err := workspace.UnmergedPaths(wt.git)
	if err != nil {
		return err
	}
	core, rec := r.core, r.osmia
	if r.detached {
		if rec.Head == "" {
			return errors.New("missing osmia-replay.json for detached HEAD")
		}
		if err := rec.CheckDetached(head, branchTip, core.Tip, wt.git); err != nil {
			return err
		}
	}
	if r.pick != "" && core.Tip == "" {
		return fmt.Errorf("missing %s for CHERRY_PICK_HEAD", coregit.StateFile)
	}
	if r.pick == "" && (len(unmerged) != 0 || len(core.Conflicts) > 0 && head == core.Tip) {
		return errors.New("missing CHERRY_PICK_HEAD for unresolved replay")
	}
	if core.Tip != "" {
		if rec.Head == "" {
			return errors.New("missing osmia-replay.json for active replay")
		}
		if rec.Attach != "" || rec.Head != core.Request.Head || rec.Onto != core.Request.Onto || rec.Base != "" && rec.Base != core.Request.OldBase {
			return errors.New("replay records disagree")
		}
		originals, err := wt.git("rev-list", "--reverse", "--topo-order", core.Request.OldBase+".."+core.Request.Head)
		if err != nil {
			return err
		}
		if originals != strings.Join(core.Commits, "\n") {
			return errors.New("core-replay.json does not list the commits to replay")
		}
		if r.pick != "" {
			if r.pick != core.Commits[len(core.Replayed)] || head != core.Tip {
				return errors.New("CHERRY_PICK_HEAD or HEAD disagrees with core-replay.json")
			}
			for _, path := range unmerged {
				if len(core.Conflicts) != 0 && !slices.Contains(core.Conflicts, path) {
					return fmt.Errorf("unmerged path %q disagrees with core-replay.json", path)
				}
			}
			if t.prior.Pick == r.pick {
				if rec.Pick != "" && rec.Pick != r.pick {
					return errors.New("osmia-replay.json disagrees with the prepared pick")
				}
				for _, paths := range [][]string{core.Conflicts, rec.Conflicts} {
					if len(paths) != 0 && !slices.Equal(slices.Sorted(slices.Values(paths)), t.prior.Conflicts) {
						return errors.New("conflict paths disagree with the prepared pick")
					}
				}
				core.Conflicts = t.prior.Conflicts
			}
			return r.osmia.RecordConflicts(r.pick, core.Conflicts, unmerged)
		}
		if head != core.Tip {
			parent, err := wt.git("rev-parse", "--verify", "HEAD^")
			if err != nil || parent != core.Tip {
				return errors.New("HEAD does not match replay progress in core-replay.json")
			}
		}
		return nil
	}
	if t.conflict != nil {
		if rec.Head == "" {
			rec.Head, rec.Onto = t.conflict.From, t.conflict.Onto
		}
		if rec.Head == "" || rec.Onto == "" || head == rec.Onto {
			return errors.New("missing replay records for unfinished resolution")
		}
	} else if rec.Head == "" || branchTip == rec.Head && rec.Attach == "" {
		return nil
	}
	if r.detached {
		return nil
	}
	return rec.CheckCandidate(head, wt.git)
}

func (m *manifest) copyState(wt repository, work, head, dst, prefix string, t tree) error {
	admin := wt.dir
	var replay replayState
	err := filepath.WalkDir(admin, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == admin {
			return nil
		}
		name, err := filepath.Rel(admin, path)
		if err != nil {
			return err
		}
		top, _, _ := strings.Cut(name, string(filepath.Separator))
		switch top {
		case "rebase-merge", "rebase-apply", "sequencer", "refs":
			if e.IsDir() {
				return nil
			}
		case "HEAD", "index", "ORIG_HEAD", "CHERRY_PICK_HEAD", "REBASE_HEAD", "AUTO_MERGE", "MERGE_HEAD", "MERGE_MSG", "MERGE_MODE", "MERGE_RR", "MERGE_AUTOSTASH", "REVERT_HEAD", "SQUASH_MSG", "osmia-replay.json", coregit.StateFile, workspace.CompletedMoveFile:
		default:
			if e.IsDir() {
				return fs.SkipDir
			}
			if !strings.HasPrefix(name, "sharedindex.") {
				return nil
			}
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("invalid Git metadata %s", name)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := m.stateObjects(name, data, t, &replay); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return m.write(dst, filepath.Join(prefix, name), data)
	})
	if err != nil {
		return err
	}
	for _, name := range []string{"HEAD", "index"} {
		if m.Files[filepath.Join(prefix, name)] == "" {
			return fmt.Errorf("missing %s", name)
		}
	}
	if err := replay.verify(wt, head, m.Refs["refs/heads/"+t.branch], t); err != nil {
		return err
	}
	if replay.pick != "" {
		name := filepath.Base(prefix)
		l := m.Trees[name]
		l.Pick, l.Conflicts = replay.pick, replay.osmia.Conflicts
		m.Trees[name] = l
		data, err := json.MarshalIndent(replay.osmia, "", "  ")
		if err != nil {
			return err
		}
		if err := m.write(dst, filepath.Join(prefix, "osmia-replay.json"), data); err != nil {
			return err
		}
	}
	if err := m.copyMove(wt, work, head, dst, prefix, t, replay); err != nil {
		return fmt.Errorf("%s: %w", workspace.MoveFile, err)
	}
	return nil
}

func (m *manifest) stateObjects(name string, data []byte, t tree, replay *replayState) error {
	value := strings.TrimSpace(string(data))
	var ids []string
	switch name {
	case "HEAD":
		if ref, ok := strings.CutPrefix(value, "ref: "); ok {
			if ref != "refs/heads/"+t.branch {
				return fmt.Errorf("expected branch %s, found %s", t.branch, ref)
			}
		} else {
			replay.detached = true
		}
	case "CHERRY_PICK_HEAD":
		if value == "" {
			return errors.New("empty cherry-pick commit")
		}
		replay.pick = value
		ids = []string{value}
	case "osmia-replay.json":
		rec := &replay.osmia
		if err := json.Unmarshal(data, rec); err != nil {
			return err
		}
		if rec.Branch != t.branch || rec.Head == "" || rec.Onto == "" {
			return errors.New("incomplete replay record")
		}
		ids = []string{rec.Head, rec.Base, rec.Onto, rec.Attach}
	case coregit.StateFile:
		rec := &replay.core
		if err := json.Unmarshal(data, rec); err != nil {
			return err
		}
		if rec.Tip == "" || rec.Restore == "" || rec.Request.Head == "" || rec.Request.OldBase == "" || rec.Request.Onto == "" || len(rec.Replayed) >= len(rec.Commits) {
			return errors.New("incomplete core replay record")
		}
		ids = append(rec.Commits, rec.Replayed...)
		ids = append(ids, rec.Tip, rec.Request.OldBase, rec.Request.Head, rec.Request.Onto)
		if !strings.HasPrefix(rec.Restore, "refs/") {
			ids = append(ids, rec.Restore)
		}
	case "AUTO_MERGE":
		return m.object(value, "tree")
	case "ORIG_HEAD", "REBASE_HEAD", "MERGE_HEAD", "MERGE_AUTOSTASH", "REVERT_HEAD",
		"sequencer/head", "sequencer/abort-safety", "rebase-merge/onto", "rebase-merge/orig-head", "rebase-merge/stopped-sha",
		"rebase-merge/autostash", "rebase-merge/rewritten-list", "rebase-merge/rewritten-pending",
		"rebase-apply/onto", "rebase-apply/orig-head", "rebase-apply/original-commit", "rebase-apply/autostash":
		ids = strings.Fields(value)
	default:
		if strings.HasPrefix(name, "refs/") {
			ids = []string{value}
		}
	}
	for _, id := range ids {
		if id != "" {
			if err := m.object(id, "commit"); err != nil {
				return err
			}
			m.Refs["refs/osmia/keep/"+id] = id
		}
	}
	return nil
}

func managedLink(target, name string) string {
	return "gitdir: " + filepath.Join(target, "worktrees", name) + "\n"
}

var errIndexChanged = errors.New("workspace index changed during upgrade")

func (l link) checkHead(wt repository) error {
	head, err := wt.git("rev-parse", "--verify", "HEAD")
	if err != nil || head != l.Head {
		return fmt.Errorf("expected HEAD at %s, got %s (%v)", l.Head, head, err)
	}
	return nil
}

func (l link) check(wt repository, want *source) error {
	if err := l.checkHead(wt); err != nil {
		return err
	}
	admin, err := wt.git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	got, err := readSource(admin)
	if err != nil {
		return err
	}
	return want.compare(got)
}

func (m *manifest) checkSources(ctx context.Context, dir string, work needs, installed bool) error {
	for name, l := range m.Trees {
		want := l.Outgoing
		wt := repository{ctx: ctx, dir: filepath.Join(dir, name)}
		if installed {
			data, err := os.ReadFile(filepath.Join(wt.dir, ".git"))
			if err != nil {
				return err
			}
			if string(data) != l.Original {
				want = m.preparedSource(name)
			} else if want == nil {
				return errors.New("missing original workspace metadata")
			}
		}
		if err := l.check(wt, want); err != nil {
			return &workError{work.trees[name].owner, fmt.Errorf("workspace %s: %w", name, err)}
		}
	}
	return nil
}

func (m *manifest) link(ctx context.Context, target, dir string, work needs) error {
	for name, l := range m.Trees {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := l.install(ctx, target, dir, name, m.preparedSource(name)); err != nil {
			return &workError{work.trees[name].owner, fmt.Errorf("workspace %s: %w", name, err)}
		}
	}
	return nil
}

func (l link) install(ctx context.Context, target, dir, name string, prepared *source) error {
	path := filepath.Join(dir, name)
	file := filepath.Join(path, ".git")
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	admin := filepath.Join(target, "worktrees", name)
	wt := repository{ctx: ctx, dir: path}
	want := []byte(managedLink(target, name))
	if !bytes.Equal(data, want) {
		if string(data) != l.Original || l.Outgoing == nil || l.Outgoing.Index != prepared.Index {
			return fmt.Errorf("workspace link changed at %s", file)
		}
		if err := l.check(wt, l.Outgoing); err != nil {
			return err
		}
		tmp := filepath.Join(admin, "osmia-link")
		if err := os.WriteFile(tmp, want, 0600); err != nil {
			return err
		}
		if err := os.Rename(tmp, file); err != nil {
			return err
		}
	}
	common, err := wt.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || !samePath(common, target) {
		return fmt.Errorf("verify link for %s: %s (%v)", name, common, err)
	}
	if l.Outgoing != nil {
		outgoing, err := l.checkOutgoing(ctx, target, dir, name, prepared)
		if err != nil {
			return err
		}
		if outgoing != nil {
			return errIndexChanged
		}
	}
	if err := l.check(wt, prepared); err != nil {
		return err
	}
	_, err = wt.git("ls-files", "--stage", "-z")
	return err
}
