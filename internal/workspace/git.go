// Package workspace manages each project's Git repository and its linked
// worktrees under the Osmia root. The service prepares separate views for agents.
package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kpenfound/agentcore/vcs"
	gitvcs "github.com/kpenfound/agentcore/vcs/git"
	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/redact"
)

// Git provides worktrees under Directory backed by the Git directory Repository.
type Git struct {
	// Unavailable is why the project's repository may not be used now. When it
	// is set, every command is refused with it before anything is created,
	// changed or fetched.
	Unavailable    error
	Repository     string
	Directory      string
	host           Host
	upstream, fork string
	ready          atomic.Bool
}

// Worktree is a linked worktree of the project's repository.
type Worktree struct {
	Path   string
	Branch string
	mounts []string
}

func (w Worktree) Directory() string { return w.Path }
func (w Worktree) VCS() *vcs.Access  { return &vcs.Access{Mounts: w.mounts} }

// Remote returns upstream or fork for the given repository path.
func (g *Git) Remote(ctx context.Context, repository string) (string, error) {
	start := time.Now()
	remote, err := g.remote(ctx, repository)
	ghlog.Log(ctx, start, ghlog.Entry{Action: "workspace.remote", Access: ghlog.Read, Repository: repository, Remote: remote, Err: err})
	return remote, err
}

func (g *Git) remote(ctx context.Context, repository string) (string, error) {
	out, err := g.run(ctx, "config", "--local", "--get-regexp", `^remote\.(upstream|fork)\.url$`)
	if err != nil && !exitCode(err, 1) {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		key, url, ok := strings.Cut(line, " ")
		if !ok || !names(url, g.host.BaseURL, repository) {
			continue
		}
		return strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".url"), nil
	}
	return "", fmt.Errorf("the repository has no remote whose URL names %s", repository)
}

func names(url, base, repository string) bool {
	url = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(url), "/"), ".git")
	if base != "" {
		return strings.EqualFold(url, base+"/"+repository)
	}
	if scheme, address, ok := strings.Cut(url, "://"); ok && scheme != "file" {
		_, path, _ := strings.Cut(address, "/")
		return strings.EqualFold(path, repository)
	}
	if server, path, ok := strings.Cut(url, ":"); ok && !strings.Contains(server, "/") && !strings.HasPrefix(path, "//") {
		return strings.EqualFold(strings.TrimPrefix(path, "/"), repository)
	}
	return strings.HasSuffix(strings.ToLower(url), strings.ToLower("/"+repository))
}

// Fetch updates the remote-tracking ref and returns the commit this fetch
// captured, independently of concurrent fetches. Network commands use the
// host credential for this command only and never prompt for one.
func (g *Git) Fetch(ctx context.Context, remote, branch string) (string, error) {
	if err := networkUnlocked(ctx, g.Repository); err != nil {
		return "", err
	}
	start := time.Now()
	commit, err := g.fetch(ctx, remote, branch)
	ghlog.Log(ctx, start, ghlog.Entry{Action: "workspace.fetch", Access: ghlog.Read, Remote: remote, Branch: branch, Commits: nonEmpty(commit), Err: err})
	return commit, err
}

func (g *Git) fetch(ctx context.Context, remote, branch string) (commit string, result error) {
	env, err := g.networkEnvironment(ctx)
	if err != nil {
		return "", err
	}
	ref := "refs/remotes/" + remote + "/" + branch
	captured := "refs/osmia/fetch/" + rand.Text()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := g.run(cleanup, "update-ref", "-d", captured)
		if err != nil {
			commit = ""
			result = errors.Join(result, err)
		}
	}()
	for attempt := 0; ; attempt++ {
		_, err := g.runEnv(ctx, env, "fetch", "--quiet", "--no-tags", "--no-prune", "--no-write-fetch-head", "--no-recurse-submodules", "--refmap=", remote, "+refs/heads/"+branch+":"+ref, "+refs/heads/"+branch+":"+captured)
		if err == nil {
			break
		}
		if attempt >= 5 || !fetchRefCollision(err) {
			return "", err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	commit, err = g.run(ctx, "rev-parse", "--verify", captured+"^{commit}")
	if err != nil {
		return "", err
	}
	return commit, nil
}

func fetchRefCollision(err error) bool {
	text := err.Error()
	return strings.Contains(text, "cannot lock ref") &&
		(strings.Contains(text, "but expected") || strings.Contains(text, "File exists") || strings.Contains(text, "reference already exists"))
}

// RemoteBranch asks a remote which commit one of its branches points at, and
// whether the branch exists. Nothing is fetched and no ref of the repository moves.
func (g *Git) RemoteBranch(ctx context.Context, remote, branch string) (string, bool, error) {
	if err := networkUnlocked(ctx, g.Repository); err != nil {
		return "", false, err
	}
	start := time.Now()
	commit, exists, err := g.remoteBranch(ctx, remote, branch)
	outcome := ""
	if err == nil && !exists {
		outcome = "absent"
	}
	ghlog.Log(ctx, start, ghlog.Entry{Action: "workspace.remote_branch", Access: ghlog.Read, Remote: remote, Branch: branch, Commits: nonEmpty(commit), Outcome: outcome, Err: err})
	return commit, exists, err
}

func (g *Git) remoteBranch(ctx context.Context, remote, branch string) (string, bool, error) {
	env, err := g.networkEnvironment(ctx)
	if err != nil {
		return "", false, err
	}
	out, err := g.runEnv(ctx, env, "ls-remote", "--heads", remote, "refs/heads/"+branch)
	if err != nil {
		return "", false, err
	}
	for _, line := range strings.Split(out, "\n") {
		commit, ref, ok := strings.Cut(line, "\t")
		if ok && ref == "refs/heads/"+branch {
			return commit, true, nil
		}
	}
	return "", false, nil
}

// Push points a remote's branch at commit, only while the remote branch is at
// expected, or absent when expected is empty; otherwise the remote refuses
// and nothing moves.
func (g *Git) Push(ctx context.Context, remote, commit, branch, expected string) error {
	if err := networkUnlocked(ctx, g.Repository); err != nil {
		return err
	}
	start := time.Now()
	err := g.push(ctx, remote, commit, branch, expected)
	commits := nonEmpty(commit)
	if expected != "" {
		commits = append(commits, expected)
	}
	ghlog.Log(ctx, start, ghlog.Entry{Action: "workspace.push", Access: ghlog.Write, Remote: remote, Branch: branch, Commits: commits, Err: err})
	return err
}

func (g *Git) push(ctx context.Context, remote, commit, branch, expected string) error {
	env, err := g.networkEnvironment(ctx)
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	_, err = g.runEnv(ctx, env, "push", "--quiet", "--no-verify", "--force-with-lease="+ref+":"+expected, remote, commit+":"+ref)
	return err
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

// Branch returns the local branch tip and whether it exists, finishing any
// pending move in the branch's worktree first.
func (g *Git) Branch(ctx context.Context, name string) (string, bool, error) {
	out, err := g.run(ctx, "for-each-ref", "--format=%(objectname)%00%(worktreepath)", "refs/heads/"+name)
	if err != nil || out == "" {
		return "", false, err
	}
	tip, dir, _ := strings.Cut(out, "\x00")
	if dir == "" || g.Directory == "" || !g.containsWorktree(dir) {
		return tip, true, nil
	}
	tip, err = g.worktreeHead(ctx, Worktree{Path: dir, Branch: name})
	return tip, err == nil, err
}

// Ancestor reports whether commit is reachable from tip.
func (g *Git) Ancestor(ctx context.Context, commit, tip string) (bool, error) {
	_, err := g.run(ctx, "merge-base", "--is-ancestor", commit, tip)
	if exitCode(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// Known reports whether commit's object already exists in the repository, such
// as a remote branch tip the repository has fetched before through one of its
// own branches. Ancestor fails outright for a commit the repository has never
// fetched; Known answers false.
func (g *Git) Known(ctx context.Context, commit string) (bool, error) {
	_, err := g.run(ctx, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	if exitCode(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// MergeBase returns the best common ancestor of two commits.
func (g *Git) MergeBase(ctx context.Context, a, b string) (string, error) {
	return g.run(ctx, "merge-base", a, b)
}

// Integrated reports whether onto already holds the changes of head: their
// three-way merge from the merge base is clean and leaves onto's tree as it
// is. Squash and rebase merges count, since only content is compared, and
// nothing is committed and no ref moves.
func (g *Git) Integrated(ctx context.Context, head, onto string) (bool, error) {
	out, err := g.runInRaw(ctx, g.Repository, nil, "merge-tree", "--write-tree", "--no-messages", onto, head)
	if exitCode(err, 1) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	merged, _, _ := strings.Cut(out, "\n")
	tree, err := g.run(ctx, "rev-parse", "--verify", onto+"^{tree}")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(merged) == tree, nil
}

func (g *Git) comparison(ctx context.Context, base, candidate string) error {
	for _, revision := range []string{base, candidate} {
		if len(revision) != 40 {
			return fmt.Errorf("invalid recorded commit %q", revision)
		}
		for _, ch := range revision {
			if ch < '0' || ch > '9' && ch < 'a' || ch > 'f' {
				return fmt.Errorf("invalid recorded commit %q", revision)
			}
		}
		kind, err := g.run(ctx, "cat-file", "-t", revision)
		if err != nil {
			return fmt.Errorf("recorded commit %s is unavailable: %w", revision, err)
		}
		if kind != "commit" {
			return fmt.Errorf("recorded commit %s is a %s", revision, kind)
		}
	}
	ancestor, err := g.Ancestor(ctx, base, candidate)
	if err != nil {
		return err
	}
	if !ancestor {
		return fmt.Errorf("recorded candidate %s does not descend from base %s", candidate, base)
	}
	return nil
}

// Diff reads two recorded commits directly, independently of moving branches.
func (g *Git) Diff(ctx context.Context, base, candidate string) (string, error) {
	if err := g.comparison(ctx, base, candidate); err != nil {
		return "", err
	}
	return g.runInRaw(ctx, g.Repository, nil, "diff", "--no-ext-diff", "--binary", "--no-renames", base, candidate, "--")
}

// ChangedPaths lists the paths changed between the same recorded commits used
// for Diff, including both sides of a rename as separate changes.
func (g *Git) ChangedPaths(ctx context.Context, base, candidate string) ([]string, error) {
	if err := g.comparison(ctx, base, candidate); err != nil {
		return nil, err
	}
	out, err := g.runInRaw(ctx, g.Repository, nil, "diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", base, candidate, "--")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return []string{}, nil
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

var identity = []string{"GIT_AUTHOR_NAME=Osmia", "GIT_AUTHOR_EMAIL=osmia@localhost", "GIT_COMMITTER_NAME=Osmia", "GIT_COMMITTER_EMAIL=osmia@localhost"}

// Snapshot commits the worktree's full tree, untracked files included and
// files the repository ignores left out, on top of the commit the worktree is
// on, moves the worktree's branch to it and returns it. The owner's own
// excludes file does not apply, so what the snapshot holds depends on the
// repository alone. A worktree whose tree is the one of its commit is not
// committed again: its commit is the snapshot. The worktree must descend from
// base, which is checked before anything is committed.
func (g *Git) Snapshot(ctx context.Context, w Worktree, base string) (string, error) {
	if w.Path == "" {
		return "", errors.New("no workspace to snapshot")
	}
	head, err := g.worktreeHead(ctx, w)
	if err != nil {
		return "", err
	}
	descends, err := g.Ancestor(ctx, base, head)
	if err != nil {
		return "", err
	}
	if !descends {
		return "", fmt.Errorf("workspace %s is at %s, which does not descend from %s", w.Path, head, base)
	}
	if _, err := g.runIn(ctx, w.Path, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.excludesFile", "GIT_CONFIG_VALUE_0=" + os.DevNull}, "add", "--all"); err != nil {
		return "", err
	}
	tree, err := g.runIn(ctx, w.Path, nil, "write-tree")
	if err != nil {
		return "", err
	}
	current, err := g.runIn(ctx, w.Path, nil, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return "", err
	}
	if tree == current {
		return head, nil
	}
	commit, err := g.runIn(ctx, w.Path, identity, "commit-tree", "--no-gpg-sign", "-p", head, "-m", "Snapshot of "+w.Branch, tree)
	if err != nil {
		return "", err
	}
	if err := g.Keep(ctx, commit); err != nil {
		return "", err
	}
	if _, err := g.runIn(ctx, w.Path, identity, "update-ref", "-m", "osmia: snapshot", "HEAD", commit, head); err != nil {
		return "", err
	}
	return commit, nil
}

// Squash returns one commit holding the tree of candidate whose only parent is
// base, with message, authored and committed by Osmia at the given time.
// Candidate must descend from base. The same arguments make the same commit,
// and no branch moves.
func (g *Git) Squash(ctx context.Context, base, candidate, message string, at time.Time) (string, error) {
	descends, err := g.Ancestor(ctx, base, candidate)
	if err != nil {
		return "", err
	}
	if !descends {
		return "", fmt.Errorf("candidate %s does not descend from %s", candidate, base)
	}
	tree, err := g.run(ctx, "rev-parse", "--verify", candidate+"^{tree}")
	if err != nil {
		return "", err
	}
	date := fmt.Sprintf("@%d +0000", at.Unix())
	env := append(slices.Clone(identity), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	return g.runEnv(ctx, env, "commit-tree", "--no-gpg-sign", "-p", base, "-m", message, tree)
}

// Rebase returns one commit whose only parent is onto and whose tree is the
// three-way merge of onto and head from their merge base, with message,
// authored and committed by Osmia at the given time, and the paths the merge
// left conflicted, sorted. A conflicted path holds the merge's conflict
// markers, or the side that kept it when the other deleted it. The same
// arguments make the same commit, and no branch moves.
func (g *Git) Rebase(ctx context.Context, onto, head, message string, at time.Time) (string, []string, error) {
	return g.RebaseFrom(ctx, "", onto, head, message, at)
}

// RebaseFrom rebases head onto onto using base as the three-way merge base.
// An empty base uses Git's ordinary merge base. For an explicit base, a
// temporary commit with onto's tree and base as parent gives merge-tree the
// requested ancestry without moving a branch.
func (g *Git) RebaseFrom(ctx context.Context, base, onto, head, message string, at time.Time) (string, []string, error) {
	date := fmt.Sprintf("@%d +0000", at.Unix())
	env := append(slices.Clone(identity), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	mergeOnto := onto
	if base != "" {
		tree, err := g.run(ctx, "rev-parse", "--verify", onto+"^{tree}")
		if err != nil {
			return "", nil, err
		}
		mergeOnto, err = g.runEnv(ctx, env, "commit-tree", "--no-gpg-sign", "-p", base, "-m", "Temporary rebase base for "+onto, tree)
		if err != nil {
			return "", nil, err
		}
	}
	args := []string{"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", mergeOnto, head}
	out, err := g.runInRaw(ctx, g.Repository, nil, args...)
	if err != nil && !exitCode(err, 1) {
		return "", nil, err
	}
	fields := strings.Split(out, "\x00")
	tree := fields[0]
	if tree == "" {
		return "", nil, fmt.Errorf("git merge-tree of %s and %s wrote no tree", onto, head)
	}
	var conflicts []string
	for _, path := range fields[1:] {
		if path != "" && !slices.Contains(conflicts, path) {
			conflicts = append(conflicts, path)
		}
	}
	if err != nil && len(conflicts) == 0 {
		return "", nil, err
	}
	slices.Sort(conflicts)
	commit, err := g.runEnv(ctx, env, "commit-tree", "--no-gpg-sign", "-p", onto, "-m", message, tree)
	if err != nil {
		return "", nil, err
	}
	return commit, conflicts, nil
}

// Change returns the change ID the workspace was created with, which a
// backend with change IDs gives every commit Carry makes of its work. Git
// commits carry no change ID, so Git returns "".
func (g *Git) Change(context.Context, Worktree) (string, error) { return "", nil }

// Record keeps the worktree's files, untracked files included, in a revision
// that moves no branch, and returns it for Changed to compare the worktree
// with later. Git keeps no such revision: it records nothing and returns "".
func (g *Git) Record(context.Context, Worktree) (string, error) { return "", nil }

// Changed records the worktree's files as Record does and returns the paths,
// sorted, whose files differ between the revision since, one Record returned,
// and the worktree. Git's Record returns no revision, so Git returns no paths.
func (g *Git) Changed(context.Context, Worktree, string) ([]string, error) { return nil, nil }

// ChangeOf returns the change ID commit carries, or "" when it carries none,
// which no Git commit does.
func (g *Git) ChangeOf(context.Context, string) (string, error) { return "", nil }

// Carry returns a commit holding what commit holds that carries change ID
// change. Git has no change IDs and returns commit itself.
func (g *Git) Carry(_ context.Context, commit, _ string) (string, error) { return commit, nil }

// Checkpoint durably records the backend's state before one attempt of a
// multi-step operation, named by operation, changes anything, so that
// Recover can restore it should the attempt be cut short; Settle drops the
// record once the attempt is over. Branches are not part of that state: a
// branch the attempt moved stays where it is, for the retry to reconcile.
// Git keeps no state of its own beside the repository's and records nothing.
func (g *Git) Checkpoint(context.Context, string, time.Time) error { return nil }

// Settle drops what Checkpoint recorded for the operation. Git recorded
// nothing.
func (g *Git) Settle(context.Context, string) error { return nil }

// Recover restores the state every checkpoint still recorded names, drops
// those checkpoints and returns the operations they were taken for. Git
// records none and returns none.
func (g *Git) Recover(context.Context) ([]string, error) { return nil, nil }

// StoredConflicts returns the paths commit holds as stored conflicts, which
// no Git commit does: a path Git's merge left conflicted holds its conflict
// markers as file content, which Markers finds.
func (g *Git) StoredConflicts(context.Context, string) ([]string, error) { return nil, nil }

// Markers returns the paths, of those given, whose file in commit still
// holds a conflict marker line: one that starts with seven < or seven >
// followed by a space or the line's end. A path commit does not hold as a
// file has none.
func (g *Git) Markers(ctx context.Context, commit string, paths []string) ([]string, error) {
	out, err := g.runInRaw(ctx, g.Repository, nil, "ls-tree", "-r", "-z", commit+"^{tree}")
	if err != nil {
		return nil, err
	}
	blobs := map[string]string{}
	for _, entry := range strings.Split(out, "\x00") {
		info, path, ok := strings.Cut(entry, "\t")
		if fields := strings.Fields(info); ok && len(fields) == 3 && fields[1] == "blob" {
			blobs[path] = fields[2]
		}
	}
	var marked []string
	for _, path := range paths {
		blob, ok := blobs[path]
		if !ok {
			continue
		}
		content, err := g.runInRaw(ctx, g.Repository, nil, "cat-file", "blob", blob)
		if err != nil {
			return nil, err
		}
		if conflicted(content) {
			marked = append(marked, path)
		}
	}
	return marked, nil
}

func conflicted(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		for _, marker := range []string{"<<<<<<<", ">>>>>>>"} {
			if rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), marker); ok && (rest == "" || rest[0] == ' ') {
				return true
			}
		}
	}
	return false
}

// Advance fast-forwards the worktree's branch, with its index and files, from
// commit from to commit to, which must descend from it. A worktree already at
// to is left as it is; one at any other commit is refused.
func (g *Git) Advance(ctx context.Context, w Worktree, from, to string) error {
	head, err := g.worktreeHead(ctx, w)
	if err != nil {
		return err
	}
	if head == to {
		return nil
	}
	if head != from {
		return fmt.Errorf("workspace %s is at %s, not %s", w.Path, head, from)
	}
	if err := g.Keep(ctx, to); err != nil {
		return err
	}
	_, err = g.runIn(ctx, w.Path, identity, "merge", "--ff-only", "--quiet", to)
	return err
}

func (g *Git) replayer() gitvcs.Replayer { return gitvcs.Replayer{} }

// ReplayRecord identifies a persistent replay across worktree interruptions.
type ReplayRecord struct {
	Branch    string   `json:"branch"`
	Head      string   `json:"head"`
	Base      string   `json:"base,omitempty"`
	Onto      string   `json:"onto"`
	Attach    string   `json:"attach,omitempty"`
	Pick      string   `json:"pick,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
}

const replayRecordFile = "osmia-replay.json"

func (g *Git) replayRecordPath(ctx context.Context, dir string) (string, error) {
	return g.runIn(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--git-path", replayRecordFile)
}

func (g *Git) loadReplayRecord(ctx context.Context, w Worktree) (*ReplayRecord, error) {
	if err := g.reconcileMove(ctx, w); err != nil {
		return nil, err
	}
	path, err := g.replayRecordPath(ctx, w.Path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := &ReplayRecord{}
	if err := json.Unmarshal(data, rec); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rec, nil
}

func (g *Git) saveReplayRecord(ctx context.Context, w Worktree, rec ReplayRecord) error {
	path, err := g.replayRecordPath(ctx, w.Path)
	if err != nil {
		return err
	}
	return saveWorktreeRecord(path, rec)
}

func (g *Git) clearReplayRecord(ctx context.Context, w Worktree) error {
	path, err := g.replayRecordPath(ctx, w.Path)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (g *Git) attachedTo(ctx context.Context, dir, branch string) (bool, error) {
	ref, err := g.runIn(ctx, dir, nil, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		if exitCode(err, 1) {
			return false, nil
		}
		return false, err
	}
	return ref == "refs/heads/"+branch, nil
}

func (g *Git) reattach(ctx context.Context, w Worktree, rec ReplayRecord, inProgress bool) error {
	attached, err := g.attachedTo(ctx, w.Path, rec.Branch)
	if err != nil || attached {
		return err
	}
	git := func(args ...string) (string, error) { return g.runIn(ctx, w.Path, nil, args...) }
	head, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	ref := "refs/heads/" + rec.Branch
	tip, err := git("rev-parse", "--verify", ref)
	if err != nil {
		return err
	}
	if err := rec.CheckDetached(head, tip, inProgress, git); err != nil {
		return err
	}
	if tip != head {
		if !inProgress {
			if err := g.saveReplayRecord(ctx, w, rec); err != nil {
				return err
			}
		}
		if _, err := g.runIn(ctx, w.Path, identity, "update-ref", "-m", "osmia: replay", ref, head, rec.Head); err != nil {
			return err
		}
	}
	_, err = git("symbolic-ref", "HEAD", ref)
	return err
}

func (g *Git) replayFinishedButNotSettled(ctx context.Context, w Worktree, rec ReplayRecord) (bool, string, error) {
	attached, err := g.attachedTo(ctx, w.Path, rec.Branch)
	if err != nil {
		return false, "", err
	}
	git := func(args ...string) (string, error) { return g.runIn(ctx, w.Path, nil, args...) }
	head, err := git("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return false, "", err
	}
	if attached {
		if head == rec.Head && rec.Attach == "" {
			return false, head, nil
		}
		return true, head, rec.CheckCandidate(head, git)
	}
	tip, err := git("rev-parse", "--verify", "refs/heads/"+rec.Branch)
	if err != nil {
		return false, "", err
	}
	if tip == rec.Head && head == rec.Onto && rec.Attach == "" {
		return false, head, nil
	}
	return true, head, rec.CheckDetached(head, tip, false, git)
}

func (g *Git) settleReplay(ctx context.Context, w Worktree, rec ReplayRecord, r vcs.Replay) (string, []string, error) {
	if r.InProgress && len(r.Conflicts) == 0 {
		return "", nil, fmt.Errorf("workspace %s: replay stopped without conflict paths", w.Path)
	}
	if !r.InProgress {
		rec.Attach = r.Candidate
	}
	if err := g.reattach(ctx, w, rec, r.InProgress); err != nil {
		return "", nil, err
	}
	if r.InProgress || len(r.Conflicts) > 0 {
		return "", r.Conflicts, nil
	}
	if err := g.Keep(ctx, r.Candidate); err != nil {
		return "", nil, err
	}
	return r.Candidate, nil, g.clearReplayRecord(ctx, w)
}

func (g *Git) advanceReplay(ctx context.Context, w Worktree, rec ReplayRecord, resolve bool) (string, []string, error) {
	next, err := g.nextPick(ctx, w, &rec)
	if err != nil {
		return "", nil, err
	}
	if next != "" {
		if err := g.reattach(ctx, w, rec, true); err != nil {
			return "", nil, err
		}
		if !resolve && len(rec.Conflicts) != 0 {
			return "", rec.Conflicts, nil
		}
		marked, err := g.MarkedFiles(w, rec.Conflicts)
		if err != nil {
			return "", nil, err
		}
		if len(marked) > 0 {
			return "", marked, fmt.Errorf("%w: conflict markers in %s", vcs.ErrUnresolved, strings.Join(marked, ", "))
		}
		r, cErr := g.replayer().Continue(ctx, w)
		if cErr != nil && !errors.Is(cErr, vcs.ErrUnresolved) {
			return "", nil, cErr
		}
		commit, conflicts, err := g.settleReplay(ctx, w, rec, r)
		if err != nil {
			return commit, conflicts, err
		}
		return commit, conflicts, cErr
	}
	if done, head, err := g.replayFinishedButNotSettled(ctx, w, rec); err != nil {
		return "", nil, err
	} else if done {
		return g.settleReplay(ctx, w, rec, vcs.Replay{Candidate: head})
	}
	return g.startReplay(ctx, w, rec, false)
}

func (g *Git) startReplay(ctx context.Context, w Worktree, rec ReplayRecord, fresh bool) (string, []string, error) {
	git := func(args ...string) (string, error) { return g.runIn(ctx, w.Path, nil, args...) }
	boundary, err := rec.boundary(git)
	if err != nil {
		return "", nil, err
	}
	if err := CheckReplayStart(w.Path, git); err != nil {
		return "", nil, err
	}
	if fresh {
		if err := g.saveReplayRecord(ctx, w, rec); err != nil {
			return "", nil, err
		}
	}
	r, err := g.replayer().Replay(ctx, w, vcs.ReplayRequest{OldBase: boundary, Head: rec.Head, Onto: rec.Onto})
	if err != nil {
		return "", nil, err
	}
	return g.settleReplay(ctx, w, rec, r)
}

// Replay returns the commit that holds each commit head has and onto does
// not, applied on top of onto in order, with the paths that conflicted,
// sorted, when that cannot be done. A commit whose change onto already holds
// is dropped, and a head that already descends from onto is returned as it
// is. The replay runs in a temporary detached worktree under Directory, which
// it removes, so no branch moves; the same arguments make the same commit.
func (g *Git) Replay(ctx context.Context, head, onto string, at time.Time) (string, []string, error) {
	return g.ReplayFrom(ctx, "", head, onto, at)
}

// ReplayFrom replays only commits after base onto onto. An empty base uses
// the histories' merge base. This excludes an integrated dependency even
// when upstream used a squash merge. at is unused: the replayed commits
// keep their originals' author and committer, dates included.
func (g *Git) ReplayFrom(ctx context.Context, base, head, onto string, _ time.Time) (string, []string, error) {
	descends, err := g.Ancestor(ctx, onto, head)
	if err != nil || descends {
		return head, nil, err
	}
	operation, _ := ctx.Value(operationKey{}).(string)
	if operation == "" {
		operation = fmt.Sprintf("%x", randomReplayID())
	}
	dir := g.path(ReplayName(operation))
	if err := g.dropReplay(ctx, dir); err != nil {
		return "", nil, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupDeadline)
		defer cancel()
		_ = g.dropReplay(cleanup, dir)
	}()
	if err := os.MkdirAll(g.Directory, 0700); err != nil {
		return "", nil, err
	}
	if err := func() error {
		locked, unlock, err := lockClone(ctx, g.Repository)
		if err != nil {
			return err
		}
		defer unlock()
		_, err = g.run(locked, "worktree", "add", "--quiet", "--detach", dir, head)
		return err
	}(); err != nil {
		return "", nil, err
	}
	boundary := base
	if boundary == "" {
		if boundary, err = g.MergeBase(ctx, onto, head); err != nil {
			return "", nil, err
		}
	}
	r, err := g.replayer().Replay(ctx, Worktree{Path: dir}, vcs.ReplayRequest{OldBase: boundary, Head: head, Onto: onto})
	if err != nil {
		return "", nil, err
	}
	if r.InProgress {
		return "", r.Conflicts, nil
	}
	return r.Candidate, nil, nil
}

func randomReplayID() []byte {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		panic(err)
	}
	return id
}

// ReplayIn replays the worktree's branch onto onto in the worktree itself,
// as Replay does, and returns the commit its branch then points at. A
// replay that conflicts stops at the commit it cannot apply, with the
// conflicted paths, sorted, holding conflict markers in the worktree, and
// returns those paths; ContinueReplay goes on once they are resolved. A
// worktree that already descends from onto is left as it is.
func (g *Git) ReplayIn(ctx context.Context, w Worktree, onto string, at time.Time) (string, []string, error) {
	return g.ReplayInFrom(ctx, w, "", onto, at)
}

// ReplayInFrom continues to use the explicit dependency boundary when a
// replay needs conflict resolution in a persistent workspace. at is unused:
// the replayed commits keep their originals' author and committer. A
// worktree Osmia's own record shows already mid-replay, however the
// service last stopped around the call that started it, is resumed rather
// than started again from the request's base and head.
func (g *Git) ReplayInFrom(ctx context.Context, w Worktree, base, onto string, _ time.Time) (string, []string, error) {
	rec, err := g.loadReplayRecord(ctx, w)
	if err != nil {
		return "", nil, err
	}
	if rec == nil {
		head, err := g.runIn(ctx, w.Path, nil, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return "", nil, err
		}
		if descends, err := g.Ancestor(ctx, onto, head); err != nil || descends {
			return head, nil, err
		}
		fresh := ReplayRecord{Branch: w.Branch, Head: head, Base: base, Onto: onto}
		return g.startReplay(ctx, w, fresh, true)
	}
	return g.advanceReplay(ctx, w, *rec, true)
}

// ResumeUntilConflict advances a recorded replay up to its next conflict, leaving
// an existing conflict intact. It returns the replay's target, or an empty
// target when there is no replay to resume.
func (g *Git) ResumeUntilConflict(ctx context.Context, w Worktree) (string, []string, error) {
	rec, err := g.loadReplayRecord(ctx, w)
	if err != nil || rec == nil {
		return "", nil, err
	}
	_, conflicts, err := g.advanceReplay(ctx, w, *rec, false)
	return rec.Onto, conflicts, err
}

// ContinueReplay reattaches a detached worktree and checks the conflicted
// files for markers before staging. It returns the next conflict's paths
// or the final commit when the replay finishes.
func (g *Git) ContinueReplay(ctx context.Context, w Worktree, at time.Time) (string, []string, error) {
	rec, err := g.loadReplayRecord(ctx, w)
	if err != nil {
		return "", nil, err
	}
	if rec == nil {
		return "", nil, vcs.ErrNoReplay
	}
	return g.advanceReplay(ctx, w, *rec, true)
}

// AbortReplay drops the replay in progress in the worktree, whatever state
// it recorded on disk, and returns the worktree to where it was before the
// persistent ReplayIn or ReplayInFrom that started it. A worktree with no
// replay in progress returns vcs.ErrNoReplay.
func (g *Git) AbortReplay(ctx context.Context, w Worktree) error {
	rec, err := g.loadReplayRecord(ctx, w)
	if err != nil {
		return err
	}
	if err := g.replayer().Abort(ctx, w); err != nil {
		return err
	}
	if rec == nil {
		return nil
	}
	head, err := g.runIn(ctx, w.Path, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if head != rec.Head {
		if _, err := g.runIn(ctx, w.Path, identity, "update-ref", "-m", "osmia: abort replay", "HEAD", rec.Head, head); err != nil {
			return err
		}
		if _, err := g.runIn(ctx, w.Path, identity, "reset", "--hard", "--quiet", rec.Head); err != nil {
			return err
		}
	}
	return g.clearReplayRecord(ctx, w)
}

// Replaying returns the commit the replay in the worktree stopped at, with
// the recorded and unmerged paths, and whether a replay is in progress
// there. A replay in progress that stopped at no commit returns "". A
// worktree a core replay left detached is reattached: to the stop it is
// still mid-way through, or all the way to the candidate when core already
// finished every commit; a worktree a replay has made no progress in at
// all yet, recorded but not even started by core, is left as it is and
// reported in progress.
func (g *Git) Replaying(ctx context.Context, w Worktree) (string, []string, bool, error) {
	rec, err := g.loadReplayRecord(ctx, w)
	if err != nil || rec == nil {
		return "", nil, false, err
	}
	next, err := g.nextPick(ctx, w, rec)
	if err != nil {
		return "", nil, false, err
	}
	if next == "" {
		done, head, err := g.replayFinishedButNotSettled(ctx, w, *rec)
		if err != nil {
			return "", nil, false, err
		}
		if !done {
			return "", nil, true, nil
		}
		if _, _, err := g.settleReplay(ctx, w, *rec, vcs.Replay{Candidate: head}); err != nil {
			return "", nil, false, err
		}
		return "", nil, false, nil
	}
	if err := g.reattach(ctx, w, *rec, true); err != nil {
		return "", nil, false, err
	}
	return next, rec.Conflicts, true, nil
}

// MarkedFiles returns the paths, of those given, whose file in the worktree
// holds a conflict marker line, as Markers finds them in a commit. A path
// the worktree does not hold as a regular file has none.
func (g *Git) MarkedFiles(w Worktree, paths []string) ([]string, error) {
	return markedFiles(w.Path, paths)
}

func markedFiles(dir string, paths []string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var marked []string
	for _, path := range paths {
		info, err := root.Lstat(filepath.FromSlash(path))
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		}
		if err != nil {
			return nil, err
		}
		content, err := root.ReadFile(filepath.FromSlash(path))
		if err != nil {
			return nil, err
		}
		if conflicted(string(content)) {
			marked = append(marked, path)
		}
	}
	return marked, nil
}

func (g *Git) dropReplay(ctx context.Context, dir string) error {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	entries, err := g.list(ctx)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if g.own(entry, filepath.Base(dir)) {
			if err := g.forget(ctx, entry); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(dir)
}

// Export writes the commit's tracked files and in-tree symbolic links to dir,
// preserving executable bits and link targets. Submodules are not populated.
func (g *Git) Export(ctx context.Context, commit, dir string) error {
	return g.ExportValidated(ctx, commit, dir, nil)
}

// ExportValidated runs validate on the exported tree when supplied.
// The caller owns cleanup of dir, including on failure.
func (g *Git) ExportValidated(ctx context.Context, commit, dir string, validate func(string) error) error {
	index, err := os.CreateTemp("", "osmia-export-*.index")
	if err != nil {
		return err
	}
	name := index.Name()
	defer os.Remove(name)
	if err := errors.Join(index.Close(), os.Remove(name)); err != nil {
		return err
	}
	env := []string{"GIT_INDEX_FILE=" + name}
	if _, err := g.runEnv(ctx, env, "read-tree", commit+"^{tree}"); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	checkout := []string{"-c", "core.symlinks=true", "checkout-index", "--all", "--force"}
	if _, err := g.runEnv(ctx, append(env, "GIT_WORK_TREE="+dir), checkout...); err != nil {
		return err
	}
	if err := CheckViewLinks(dir); err != nil {
		return err
	}
	if validate != nil {
		return validate(dir)
	}
	return nil
}

// Commit is what a commit records.
type Commit struct {
	Tree    string
	Parents []string
	Message string
}

// Commit reads the tree, parents and message of a commit.
func (g *Git) Commit(ctx context.Context, revision string) (Commit, error) {
	out, err := g.runInRaw(ctx, g.Repository, nil, "show", "-s", "--format=%T%n%P%n%B", revision+"^{commit}", "--")
	if err != nil {
		return Commit{}, err
	}
	tree, rest, _ := strings.Cut(out, "\n")
	parents, message, _ := strings.Cut(rest, "\n")
	return Commit{Tree: tree, Parents: strings.Fields(parents), Message: strings.TrimRight(message, "\n")}, nil
}

type listed struct {
	path, branch string
	prunable     bool
}

func (g *Git) list(ctx context.Context) ([]listed, error) {
	out, err := g.run(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var entries []listed
	for _, block := range strings.Split(out, "\n\n") {
		var entry listed
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "worktree "):
				entry.path = strings.TrimPrefix(line, "worktree ")
			case strings.HasPrefix(line, "branch refs/heads/"):
				entry.branch = strings.TrimPrefix(line, "branch refs/heads/")
			case line == "prunable" || strings.HasPrefix(line, "prunable "):
				entry.prunable = true
			}
		}
		if entry.path != "" {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func (g *Git) containsWorktree(dir string) bool {
	under := func(root string) bool {
		rel, err := filepath.Rel(root, dir)
		return err == nil && rel != "." && filepath.IsLocal(rel)
	}
	if under(g.Directory) {
		return true
	}
	root, err := filepath.EvalSymlinks(g.Directory)
	return err == nil && under(root)
}

func (g *Git) own(entry listed, name string) bool {
	path := g.path(name)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolved = path
	}
	return entry.path == path || entry.path == resolved
}

// Workspace finishes any pending move and returns the worktree named name. One
// whose directory is gone, or whose addition was stopped before it reached
// its branch, is forgotten first, so it can be made again. A
// worktree a replay in progress holds detached is on the branch the replay
// returns to.
func (g *Git) Workspace(ctx context.Context, name string) (Worktree, bool, error) {
	entries, err := g.list(ctx)
	if err != nil {
		return Worktree{}, false, err
	}
	for _, entry := range entries {
		if !g.own(entry, name) {
			continue
		}
		if entry.prunable {
			if !holdsClone(ctx, cloneKey(g.Repository)) {
				local, unlock, err := lockClone(ctx, g.Repository)
				if err != nil {
					return Worktree{}, false, err
				}
				defer unlock()
				return g.Workspace(local, name)
			}
			return Worktree{}, false, g.forget(ctx, entry)
		}
		branch := entry.branch
		if branch == "" {
			if branch, err = g.detachedBranch(ctx, g.path(name)); err != nil {
				return Worktree{}, false, err
			}
			if branch == "" && unfinishedWorktree(entry.path) {
				if !holdsClone(ctx, cloneKey(g.Repository)) {
					local, unlock, err := lockClone(ctx, g.Repository)
					if err != nil {
						return Worktree{}, false, err
					}
					defer unlock()
					return g.Workspace(local, name)
				}
				return Worktree{}, false, g.discard(ctx, entry)
			}
		}
		w := Worktree{Path: g.path(name), Branch: branch, mounts: []string{g.Repository}}
		if err := g.reconcileMove(ctx, w); err != nil {
			return Worktree{}, false, err
		}
		return w, true, nil
	}
	return Worktree{}, false, nil
}

func (g *Git) detachedBranch(ctx context.Context, dir string) (string, error) {
	rec, err := g.loadReplayRecord(ctx, Worktree{Path: dir})
	if err != nil || rec == nil {
		return "", err
	}
	return rec.Branch, nil
}

func (g *Git) forget(ctx context.Context, entry listed) error {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(filepath.Join(entry.path, ".git")); errors.Is(err, os.ErrNotExist) {
		if err := os.RemoveAll(entry.path); err != nil {
			return err
		}
	}
	_, err = g.run(ctx, "worktree", "remove", "--force", entry.path)
	return err
}

func unfinishedWorktree(dir string) bool {
	link, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(link)), "gitdir: ")
	if !ok {
		return false
	}
	head, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	return strings.Trim(strings.TrimSpace(string(head)), "0") == ""
}

func (g *Git) discard(ctx context.Context, entry listed) error {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.RemoveAll(entry.path); err != nil {
		return err
	}
	_, err = g.run(ctx, "worktree", "remove", "--force", entry.path)
	return err
}

// Acquire returns the worktree named by the request on its branch, creating
// what is missing: the branch from the request's ref when the repository has no
// such branch, and the worktree on the branch when the repository has no such
// worktree. A worktree already there is returned as it is when it is on the
// branch, so a repeated request creates nothing twice. The request needs a
// branch; a directory in the way that is no worktree of the repository is left
// alone and reported.
func (g *Git) Acquire(ctx context.Context, req vcs.Request) (vcs.Workspace, error) {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if req.Name == "" || req.Branch == "" {
		return nil, errors.New("a workspace request needs a name and a branch")
	}
	existing, found, err := g.Workspace(ctx, req.Name)
	if err != nil {
		return nil, err
	}
	if found {
		if existing.Branch != req.Branch {
			return nil, fmt.Errorf("workspace %s is on branch %q, not %q", existing.Path, existing.Branch, req.Branch)
		}
		return existing, nil
	}
	path := g.path(req.Name)
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("%s exists and is no workspace of the repository; move it away", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	_, exists, err := g.Branch(ctx, req.Branch)
	if err != nil {
		return nil, err
	}
	args := []string{"worktree", "add", "--quiet"}
	if exists {
		args = append(args, path, req.Branch)
	} else {
		if req.Ref == "" {
			return nil, fmt.Errorf("branch %s does not exist and the request names no ref to create it from", req.Branch)
		}
		args = append(args, "-b", req.Branch, path, req.Ref)
	}
	if _, err := g.run(ctx, args...); err != nil {
		return nil, err
	}
	return Worktree{Path: path, Branch: req.Branch, mounts: []string{g.Repository}}, nil
}

// Release removes the worktree, whatever it holds; the branch stays.
func (g *Git) Release(ctx context.Context, w vcs.Workspace) error {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	if w == nil || w.Directory() == "" {
		return errors.New("no workspace to release")
	}
	_, err = g.run(ctx, "worktree", "remove", "--force", w.Directory())
	return err
}

// Prune forgets the provider's own worktrees, those under Directory, whose
// directories are gone. The owner's other worktrees are left alone.
func (g *Git) Prune(ctx context.Context) error {
	ctx, unlock, err := lockClone(ctx, g.Repository)
	if err != nil {
		return err
	}
	defer unlock()
	entries, err := g.list(ctx)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(g.Directory)
	if err != nil {
		resolved = g.Directory
	}
	for _, entry := range entries {
		if !entry.prunable {
			continue
		}
		if rel, err := filepath.Rel(resolved, entry.path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if err := g.forget(ctx, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *Git) path(name string) string { return filepath.Join(g.Directory, name) }

func (g *Git) sshEnvironment(ctx context.Context) ([]string, error) {
	if os.Getenv("GIT_SSH_COMMAND") != "" || os.Getenv("GIT_SSH") != "" {
		return nil, nil
	}
	out, err := g.run(ctx, "config", "--get", "core.sshCommand")
	if err != nil && !exitCode(err, 1) {
		return nil, err
	}
	if out != "" {
		return nil, nil
	}
	return []string{"GIT_SSH_COMMAND=ssh -o BatchMode=yes"}, nil
}

func (g *Git) run(ctx context.Context, args ...string) (string, error) {
	return g.runEnv(ctx, nil, args...)
}

func (g *Git) runEnv(ctx context.Context, extra []string, args ...string) (string, error) {
	return g.runIn(ctx, g.Repository, extra, args...)
}

func (g *Git) runIn(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	out, err := g.runInRaw(ctx, dir, extra, args...)
	return strings.TrimSpace(out), err
}

func (g *Git) runInRaw(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	return g.runInput(ctx, dir, extra, nil, args...)
}

func (g *Git) runInput(ctx context.Context, dir string, extra []string, input io.Reader, args ...string) (string, error) {
	if g.Unavailable != nil {
		return "", g.Unavailable
	}
	if g.upstream != "" && !g.ready.Load() {
		if err := g.Setup(ctx); err != nil {
			return "", err
		}
	}
	return g.execute(ctx, dir, extra, input, args...)
}

func (g *Git) execute(ctx context.Context, dir string, extra []string, input io.Reader, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Stdin = input
	cmd.Env = []string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	for _, name := range []string{"PATH", "HOME", "SSH_AUTH_SOCK", "GIT_SSH_COMMAND", "GIT_SSH", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, extra...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var lock *cloneLock
	if hold := holdFor(ctx, cloneKey(g.Repository)); hold != nil {
		lock = hold.lock
	}
	if err := runCommand(ctx, lock, cmd, "git "+args[0]); err != nil {
		if errors.Is(err, ErrProcessRunning) {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("git %s: %w", args[0], ctxErr)
		}
		return stdout.String(), &Error{Args: args, Err: err, Stderr: redact.Secrets(strings.TrimSpace(stderr.String()), g.host.Token, g.host.basicAuth())}
	}
	return stdout.String(), nil
}

// Error is a Git command that failed, with what it said.
type Error struct {
	Args   []string
	Err    error
	Stderr string
}

func (e *Error) Error() string {
	if e.Stderr == "" {
		return fmt.Sprintf("git %s: %v", e.Args[0], e.Err)
	}
	return fmt.Sprintf("git %s: %v: %s", e.Args[0], e.Err, e.Stderr)
}
func (e *Error) Unwrap() error { return e.Err }

func exitCode(err error, code int) bool {
	var e *Error
	var exit *exec.ExitError
	return errors.As(err, &e) && errors.As(e.Err, &exit) && exit.ExitCode() == code
}
